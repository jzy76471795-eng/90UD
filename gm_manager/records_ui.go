//go:build windows

package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/lxn/walk"
	decl "github.com/lxn/walk/declarative"
)

const recordsPageSize = 50
const recordDetailPrompt = "选择一条记录查看完整内容。"

var recordKindLabels = []string{"全部类型", "邮件收发", "点券进出", "刷图记录", "聊天记录"}
var recordKindKeys = []string{"all", "mail", "cera", "scene", "chat"}

type gameRecord struct {
	when                                                              time.Time
	kind, account, character, direction, content, place, result, peer string
	clearMS                                                           int64
}

type recordsUI struct {
	kind, direction              *walk.ComboBox
	account, keyword, from, to   *walk.LineEdit
	count                        *walk.Label
	table                        *walk.TableView
	detail                       *walk.TextEdit
	model                        *textTableModel
	previous, next, exportButton *walk.PushButton
	syncingFilters               bool
	view                         []gameRecord
	pageNumber, total, sequence  int
}

func recordsPage() decl.TabPage {
	r := &recordsUI{model: &textTableModel{}}
	return decl.TabPage{
		Title: "记录查询", Layout: decl.VBox{Margins: decl.Margins{12, 12, 12, 12}, Spacing: 8},
		Children: []decl.Widget{
			decl.Composite{
				Layout: decl.HBox{MarginsZero: true, Spacing: 8},
				Children: []decl.Widget{
					decl.Label{Text: "记录类型："}, decl.ComboBox{AssignTo: &r.kind, Model: recordKindLabels, CurrentIndex: 0, MinSize: decl.Size{Width: 135}, MaxSize: decl.Size{Width: 155}, OnCurrentIndexChanged: r.selectKind},
					decl.Label{Text: "方向："}, decl.ComboBox{AssignTo: &r.direction, Model: []string{"全部方向", "收入", "支出", "发送", "接收"}, CurrentIndex: 0, MinSize: decl.Size{Width: 100}, MaxSize: decl.Size{Width: 110}, OnCurrentIndexChanged: r.queryFirst},
					decl.Label{Text: "账号 / 角色："}, decl.LineEdit{AssignTo: &r.account, StretchFactor: 1, CueBanner: "名称或 ID"},
					decl.PushButton{Text: "查询", OnClicked: r.queryAndLog}, decl.PushButton{Text: "重置", OnClicked: r.reset}, decl.PushButton{AssignTo: &r.exportButton, Text: "导出本页", Enabled: false, OnClicked: r.export},
				},
			},
			queryDateRow(&r.from, &r.to),
			decl.Composite{Layout: decl.HBox{MarginsZero: true, Spacing: 8}, Children: []decl.Widget{decl.Label{Text: "关键词："}, decl.LineEdit{AssignTo: &r.keyword, StretchFactor: 1, CueBanner: "邮件、聊天、地图、结果或对方角色"}}},
			decl.Composite{Layout: decl.HBox{MarginsZero: true, Spacing: 8}, Children: []decl.Widget{decl.Label{AssignTo: &r.count, Text: "尚未查询", EllipsisMode: decl.EllipsisEnd, StretchFactor: 1}, decl.PushButton{AssignTo: &r.previous, Text: "上一页", Enabled: false, OnClicked: func() {
				if r.pageNumber > 1 {
					r.pageNumber--
					r.query()
				}
			}}, decl.PushButton{AssignTo: &r.next, Text: "下一页", Enabled: false, OnClicked: func() {
				if r.pageNumber*recordsPageSize < r.total {
					r.pageNumber++
					r.query()
				}
			}}, decl.HSpacer{}}},
			decl.TableView{
				AssignTo: &r.table, Model: r.model, StretchFactor: 1, AlternatingRowBG: true, LastColumnStretched: true, NotSortableByHeaderClick: true, OnCurrentIndexChanged: r.showDetail,
				Columns: []decl.TableViewColumn{{Title: "时间", Width: 160}, {Title: "类型", Width: 100}, {Title: "账号", Width: 120}, {Title: "角色", Width: 110}, {Title: "方向", Width: 70}, {Title: "数量 / 内容", Width: 220}, {Title: "副本 / 来源", Width: 145}, {Title: "通关时间", Width: 110}, {Title: "结果", Width: 100}},
			},
			decl.GroupBox{Title: "记录详情", MinSize: decl.Size{Height: 120}, MaxSize: decl.Size{Height: 145}, Layout: decl.VBox{Margins: decl.Margins{8, 8, 8, 8}}, Children: []decl.Widget{decl.TextEdit{AssignTo: &r.detail, ReadOnly: true, VScroll: true, Text: recordDetailPrompt}}},
		},
	}
}

func formatClearTime(milliseconds int64) string {
	if milliseconds <= 0 {
		return "—"
	}
	return fmt.Sprintf("%02d:%02d:%02d.%03d", milliseconds/3600000, milliseconds/60000%60, milliseconds/1000%60, milliseconds%1000)
}

func (r *recordsUI) query() {
	if r.table == nil || r.count == nil || r.keyword == nil || r.from == nil || r.to == nil {
		return
	}
	r.queryRemote()
}

func (r *recordsUI) recordKind() string {
	index := r.kind.CurrentIndex()
	if index < 0 || index >= len(recordKindKeys) {
		return "all"
	}
	return recordKindKeys[index]
}

func (r *recordsUI) syncDirections() {
	kind := r.recordKind()
	directions := []string{"全部方向"}
	switch kind {
	case "all":
		directions = append(directions, "收入", "支出", "发送", "接收")
	case "mail":
		directions = append(directions, "发送", "接收")
	case "cera":
		directions = append(directions, "收入", "支出")
	}
	r.syncingFilters = true
	_ = r.direction.SetModel(directions)
	_ = r.direction.SetCurrentIndex(0)
	r.direction.SetEnabled(len(directions) > 1)
	r.syncingFilters = false
}

func (r *recordsUI) selectKind() {
	if r.direction == nil || r.syncingFilters {
		return
	}
	r.syncDirections()
	r.queryFirst()
}

func (r *recordsUI) queryAndLog() {
	r.pageNumber = 1
	r.query()
	logUIAction("记录查询", "查询记录", r.kind.Text(), r.count.Text())
}

func (r *recordsUI) reset() {
	r.pageNumber = 1
	r.account.SetText("")
	r.keyword.SetText("")
	r.from.SetText("")
	r.to.SetText("")
	r.syncingFilters = true
	r.kind.SetCurrentIndex(0)
	r.syncDirections()
	r.query()
}

func (r *recordsUI) showDetail() {
	if r.table == nil || r.detail == nil {
		return
	}
	index := r.table.CurrentIndex()
	if index < 0 || index >= len(r.view) {
		r.detail.SetText(recordDetailPrompt)
		return
	}
	e := r.view[index]
	lines := []string{"时间 " + e.when.Format("2006-01-02 15:04:05") + "    " + e.kind, "账号 " + e.account + "    角色 " + e.character}
	for _, item := range []struct{ label, value string }{
		{"方向", e.direction}, {"对方角色", e.peer}, {"副本 / 来源", e.place}, {"结果", e.result}, {"内容", e.content},
	} {
		if item.value != "" {
			lines = append(lines, item.label+" "+item.value)
		}
	}
	if e.clearMS > 0 {
		lines = append(lines, "进图到出图耗时 "+formatClearTime(e.clearMS))
	}
	r.detail.SetText(strings.Join(lines, "\r\n"))
}
