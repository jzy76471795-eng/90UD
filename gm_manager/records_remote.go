//go:build windows

package main

import (
	"context"
	"fmt"
	"net/url"
	"strconv"

	"newadmin/internal/adminapi"
)

func (r *recordsUI) queryRemote() {
	r.sequence++
	sequence := r.sequence
	if r.pageNumber < 1 {
		r.pageNumber = 1
	}
	query := url.Values{"kind": {r.recordKind()}, "account": {r.account.Text()}, "keyword": {r.keyword.Text()}, "from": {r.from.Text()}, "to": {r.to.Text()}, "page": {strconv.Itoa(r.pageNumber)}, "page_size": {strconv.Itoa(recordsPageSize)}}
	if r.direction.Enabled() && r.direction.CurrentIndex() > 0 {
		query.Set("direction", r.direction.Text())
	}
	r.count.SetText("正在查询游戏记录…")
	r.previous.SetEnabled(false)
	r.next.SetEnabled(false)
	r.exportButton.SetEnabled(false)
	var page adminapi.Page[adminapi.Record]
	managerJob("记录查询", "读取游戏记录", func(c *adminapi.Client) error {
		return c.Do(context.Background(), "GET", "/manage/v1/records?"+query.Encode(), "", nil, &page)
	}, func(err error) {
		if sequence != r.sequence {
			return
		}
		r.table.SetCurrentIndex(-1)
		r.view = nil
		r.model.rows = nil
		if err != nil {
			r.total = 0
			r.count.SetText(err.Error())
			r.model.PublishRowsReset()
			r.showDetail()
			return
		}
		for _, row := range page.Items {
			entry := gameRecord{
				when: row.At.In(chinaTime), kind: row.Kind, account: recordIdentity(row.Account, row.AccountID),
				character: recordIdentity(row.Character, row.CharacterID), direction: row.Direction,
				content: row.Content, place: row.Place, result: row.Result, peer: row.Peer, clearMS: row.ClearMS,
			}
			r.view = append(r.view, entry)
			r.model.rows = append(r.model.rows, []string{entry.when.Format("2006-01-02 15:04:05"), entry.kind, entry.account, entry.character, entry.direction, entry.content, entry.place, formatClearTime(entry.clearMS), entry.result})
		}
		r.total, r.pageNumber = page.Total, page.Page
		r.model.PublishRowsReset()
		pages := max(1, (r.total+recordsPageSize-1)/recordsPageSize)
		r.previous.SetEnabled(page.Page > 1)
		r.next.SetEnabled(page.Page < pages)
		r.exportButton.SetEnabled(len(page.Items) > 0)
		r.count.SetText(fmt.Sprintf("共 %d 条   第 %d / %d 页", page.Total, page.Page, pages))
		_ = r.count.SetToolTipText(page.Source)
		r.showDetail()
	})
}

func recordIdentity(name string, id int) string {
	if id > 0 {
		return playerReportRole(name, id)
	}
	return name
}
