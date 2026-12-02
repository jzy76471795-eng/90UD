//go:build windows

package main

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/lxn/walk"
	decl "github.com/lxn/walk/declarative"
	"newadmin/internal/adminapi"
)

const playerReportModule = "玩家举报"
const playerReportPath = "/manage/v1/player-reports"

type playerReportUI struct {
	status            *walk.ComboBox
	reward            *walk.LineEdit
	info              *walk.Label
	detail            *walk.TextEdit
	table             *walk.TableView
	refreshButton     *walk.PushButton
	previous, next    *walk.PushButton
	approve, reject   *walk.PushButton
	model             *textTableModel
	rows              []adminapi.PlayerReport
	pageNumber, pages int
	busy              bool
	reviewNotice      string
}

func (r *playerReportUI) page() decl.TabPage {
	r.model = &textTableModel{}
	return decl.TabPage{
		Title:  playerReportModule,
		Layout: decl.VBox{Margins: decl.Margins{12, 12, 12, 12}, Spacing: 8},
		Children: []decl.Widget{
			decl.Composite{Layout: decl.HBox{MarginsZero: true, Spacing: 8}, Children: []decl.Widget{
				decl.ComboBox{AssignTo: &r.status, Model: []string{"待复核", "全部", "已驳回", "已发奖"}, CurrentIndex: 0, MinSize: decl.Size{Width: 104}, MaxSize: decl.Size{Width: 118}, OnCurrentIndexChanged: r.refreshFirst},
				decl.PushButton{AssignTo: &r.refreshButton, Text: "刷新", OnClicked: r.refreshFirst},
				decl.Label{AssignTo: &r.info, Text: "连接管理服务后加载玩家举报", EllipsisMode: decl.EllipsisEnd, StretchFactor: 1},
				decl.PushButton{AssignTo: &r.previous, Text: "上一页", Enabled: false, OnClicked: func() { r.load(r.pageNumber - 1) }},
				decl.PushButton{AssignTo: &r.next, Text: "下一页", Enabled: false, OnClicked: func() { r.load(r.pageNumber + 1) }},
			}},
			decl.TableView{
				AssignTo: &r.table, Model: r.model, StretchFactor: 1, AlternatingRowBG: true,
				LastColumnStretched: true, NotSortableByHeaderClick: true, OnCurrentIndexChanged: r.showDetail,
				Columns: []decl.TableViewColumn{
					{Title: "举报编号", Width: 74}, {Title: "提交时间", Width: 143},
					{Title: "举报角色", Width: 140}, {Title: "被举报角色", Width: 148},
					{Title: "副本", Width: 126}, {Title: "耗时", Width: 96}, {Title: "状态", Width: 82},
				},
			},
			decl.GroupBox{Title: "举报详情", MinSize: decl.Size{Height: 146}, MaxSize: decl.Size{Height: 160},
				Layout:   decl.VBox{Margins: decl.Margins{8, 8, 8, 8}},
				Children: []decl.Widget{decl.TextEdit{AssignTo: &r.detail, ReadOnly: true, VScroll: true, Text: "选择一条举报查看副本记录。"}},
			},
			decl.Composite{Layout: decl.HBox{MarginsZero: true, Spacing: 8}, Children: []decl.Widget{
				decl.HSpacer{},
				decl.LineEdit{AssignTo: &r.reward, CueBanner: "奖励点券", MaxLength: 8, MinSize: decl.Size{Width: 142}, Enabled: false},
				decl.PushButton{AssignTo: &r.approve, Text: "核实并发奖", Enabled: false, OnClicked: func() { r.review(true) }},
				decl.PushButton{AssignTo: &r.reject, Text: "驳回举报", Enabled: false, OnClicked: func() { r.review(false) }},
			}},
		},
	}
}

func playerReportStatus(status string) string {
	switch status {
	case "pending":
		return "待复核"
	case "rejected":
		return "已驳回"
	case "rewarded":
		return "已发奖"
	default:
		return "—"
	}
}

func playerReportRole(name string, id int) string {
	if name == "" {
		return fmt.Sprintf("ID %d", id)
	}
	return fmt.Sprintf("%s / %d", name, id)
}

func (r *playerReportUI) selected() *adminapi.PlayerReport {
	if r.table == nil {
		return nil
	}
	index := r.table.CurrentIndex()
	if index < 0 || index >= len(r.rows) {
		return nil
	}
	return &r.rows[index]
}

func (r *playerReportUI) showDetail() {
	if r.detail == nil || r.approve == nil || r.reject == nil || r.reward == nil {
		return
	}
	row := r.selected()
	canReview := !r.busy && row != nil && row.Status == "pending"
	r.approve.SetEnabled(canReview)
	r.reject.SetEnabled(canReview)
	r.reward.SetEnabled(canReview)
	if row == nil {
		r.detail.SetText("选择一条举报查看副本记录。")
		return
	}

	difficulty := strconv.Itoa(row.Difficulty)
	if labels := []string{"普通", "冒险", "勇士", "王者", "地狱"}; row.Difficulty >= 0 && row.Difficulty < len(labels) {
		difficulty = labels[row.Difficulty]
	}
	clear := "未通关"
	if row.Cleared && row.ExitVerified {
		clear = "已通关"
	} else if row.Cleared {
		clear = "未核验"
	}
	reason := row.Reason
	if reason == "" {
		reason = "旧记录未填写"
	}
	lines := []string{
		fmt.Sprintf("举报 #%d    副本记录 #%d    %s", row.ID, row.RunID, playerReportStatus(row.Status)),
		"举报角色  " + playerReportRole(row.ReporterName, row.ReporterCharacterID),
		fmt.Sprintf("被举报角色  %s    账号 ID %d", playerReportRole(row.ReportedName, row.ReportedCharacterID), row.ReportedAccountID),
		"举报原因  " + reason,
		fmt.Sprintf("副本  %s / %s   地图 ID %d   %s   %d 个房间", row.DungeonName, difficulty, row.DungeonID, clear, row.Rooms),
		fmt.Sprintf("记录结束  %s   耗时 %s", row.EndedAt.In(chinaTime).Format("2006-01-02 15:04:05"), formatClearTime(row.DurationMS)),
		fmt.Sprintf("举报扣费  %d 金币", row.Fee),
	}
	if row.ReviewedAt != nil {
		review := fmt.Sprintf("复核  %s   %s", row.Reviewer, row.ReviewedAt.In(chinaTime).Format("2006-01-02 15:04:05"))
		switch {
		case row.RewardPoints > 0:
			review += fmt.Sprintf("   奖励 %d 点券，复核时已封禁账号", row.RewardPoints)
		case row.RewardGold > 0:
			review += fmt.Sprintf("   奖励 %d 金币", row.RewardGold)
		}
		lines = append(lines, review)
	}
	r.detail.SetText(strings.Join(lines, "\r\n"))
}

func (r *playerReportUI) setBusy(busy bool) {
	r.busy = busy
	r.status.SetEnabled(!busy)
	r.refreshButton.SetEnabled(!busy)
	r.previous.SetEnabled(!busy && r.pageNumber > 1)
	r.next.SetEnabled(!busy && r.pageNumber < r.pages)
	r.showDetail()
}

func (r *playerReportUI) refreshFirst() { r.load(1) }

func (r *playerReportUI) load(page int) {
	if r.info == nil || r.table == nil || r.next == nil || r.busy || page < 1 {
		return
	}
	statuses := []string{"pending", "all", "rejected", "rewarded"}
	index := r.status.CurrentIndex()
	if index < 0 || index >= len(statuses) {
		index = 0
	}
	query := url.Values{"status": {statuses[index]}, "page": {strconv.Itoa(page)}, "page_size": {"50"}}
	r.info.SetText("正在读取玩家举报…")
	r.setBusy(true)
	var list adminapi.Page[adminapi.PlayerReport]
	managerJob(playerReportModule, "读取举报", func(client *adminapi.Client) error {
		return client.Do(context.Background(), "GET", playerReportPath+"?"+query.Encode(), "", nil, &list)
	}, func(err error) {
		r.table.SetCurrentIndex(-1)
		r.rows, r.model.rows = nil, nil
		r.pageNumber, r.pages = 1, 1
		if err != nil {
			r.info.SetText(err.Error())
		} else {
			r.rows = list.Items
			for _, row := range r.rows {
				r.model.rows = append(r.model.rows, []string{
					strconv.FormatInt(row.ID, 10), row.SubmittedAt.In(chinaTime).Format("2006-01-02 15:04:05"),
					playerReportRole(row.ReporterName, row.ReporterCharacterID), playerReportRole(row.ReportedName, row.ReportedCharacterID),
					row.DungeonName, formatClearTime(row.DurationMS), playerReportStatus(row.Status),
				})
			}
			r.pageNumber = list.Page
			r.pages = max(1, (list.Total+list.PageSize-1)/max(1, list.PageSize))
			r.info.SetText(fmt.Sprintf("共 %d 条   第 %d / %d 页%s", list.Total, r.pageNumber, r.pages, r.reviewNotice))
			r.reviewNotice = ""
		}
		r.model.PublishRowsReset()
		r.setBusy(false)
	})
}

func (r *playerReportUI) review(approve bool) {
	row := r.selected()
	if row == nil || row.Status != "pending" || r.busy {
		return
	}
	body := adminapi.PlayerReportReview{Decision: "reject"}
	action := "驳回举报"
	question := fmt.Sprintf("确认驳回举报 #%d？", row.ID)
	if approve {
		points, err := strconv.ParseInt(strings.TrimSpace(r.reward.Text()), 10, 64)
		if err != nil || points < 1 || points > adminapi.MaxPlayerReportRewardPoints {
			r.info.SetText("请输入有效的奖励点券数量。")
			return
		}
		body.Decision, body.RewardPoints = "approve", points
		action = "核实并发奖"
		question = fmt.Sprintf("确认核实举报 #%d？\r\n向 %s 所属账号发放 %d 点券。\r\n永久封禁被举报账号 ID %d（%s）。", row.ID, playerReportRole(row.ReporterName, row.ReporterCharacterID), points, row.ReportedAccountID, row.ReportedName)
	}
	if walk.MsgBox(applicationWindow, action, question, walk.MsgBoxOKCancel|walk.MsgBoxIconQuestion) != walk.DlgCmdOK {
		return
	}
	path := fmt.Sprintf("%s/%d/review", playerReportPath, row.ID)
	id := adminapi.NewRequestID()
	var result adminapi.PlayerReportReviewResult
	r.info.SetText("正在提交举报复核…")
	r.setBusy(true)
	managerJob(playerReportModule, action, func(client *adminapi.Client) error {
		return client.Do(context.Background(), "POST", path, id, body, &result)
	}, func(err error) {
		r.setBusy(false)
		if err != nil {
			r.info.SetText(err.Error())
			return
		}
		_ = r.reward.SetText("")
		r.reviewNotice = fmt.Sprintf("   举报 #%d %s", result.ID, playerReportStatus(result.Status))
		if result.BannedAccountID > 0 {
			r.reviewNotice += fmt.Sprintf("，已封禁账号 %d", result.BannedAccountID)
		}
		r.load(r.pageNumber)
	})
}
