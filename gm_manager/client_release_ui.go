//go:build windows

package main

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/lxn/walk"
	decl "github.com/lxn/walk/declarative"
	"newadmin/internal/adminapi"
	"newadmin/internal/clientrelease"
)

const releaseRoute = "/manage/v1/client-releases"

type releaseSummary struct{ ID, Title, State, Created, Published string }

type clientReleaseUI struct {
	window        *walk.Composite
	direct        *walk.LineEdit
	save          *walk.PushButton
	more          *walk.GroupBox
	output        *walk.TextEdit
	history       *walk.ListBox
	historyStatus *walk.Label
	pause         *walk.PushButton
	items         []releaseSummary
	active        clientrelease.Record
	busy          bool
}

func (p *clientReleaseUI) page() decl.TabPage {
	return decl.TabPage{Title: "更新包直链", Layout: decl.VBox{}, Children: []decl.Widget{
		decl.Composite{AssignTo: &p.window, Layout: decl.VBox{}, Children: []decl.Widget{
			decl.Composite{Layout: decl.HBox{}, Children: []decl.Widget{
				decl.Label{Text: "更新包直链：", MinSize: decl.Size{Width: 96}},
				decl.LineEdit{AssignTo: &p.direct, CueBanner: "粘贴网盘 HTTPS 直链", StretchFactor: 1, OnTextChanged: p.refreshButtons},
				decl.PushButton{AssignTo: &p.save, Text: "保存", Enabled: false, OnClicked: p.saveRelease},
				decl.PushButton{Text: "查看历史版本", OnClicked: p.toggleHistory},
			}},
			decl.GroupBox{AssignTo: &p.more, Title: "历史版本", Visible: false, Layout: decl.VBox{}, Children: []decl.Widget{
				decl.Composite{Layout: decl.HBox{}, Children: []decl.Widget{
					decl.Label{AssignTo: &p.historyStatus, StretchFactor: 1},
					decl.PushButton{AssignTo: &p.pause, Text: "暂停所选发布", Enabled: false, OnClicked: p.pauseSelected},
				}},
				decl.ListBox{AssignTo: &p.history, MinSize: decl.Size{Height: 66}, MaxSize: decl.Size{Height: 112}, OnCurrentIndexChanged: p.showSelected},
			}},
			decl.GroupBox{Title: "发布状态与核验结果", StretchFactor: 1, Layout: decl.VBox{}, Children: []decl.Widget{
				decl.TextEdit{AssignTo: &p.output, ReadOnly: true, VScroll: true, StretchFactor: 1,
					Text: "填入签名 ZIP 的网盘直链，点击“保存”。后台校验通过后，当前渠道的玩家即可更新。"},
			}},
		}},
	}}
}

func (p *clientReleaseUI) toggleHistory() {
	open := !p.more.Visible()
	p.more.SetVisible(open)
	if open {
		p.loadHistory(p.active.ID)
	}
}

func (p *clientReleaseUI) refreshButtons() {
	if p.save != nil && p.direct != nil {
		p.save.SetEnabled(!p.busy && strings.TrimSpace(p.direct.Text()) != "")
	}
	if p.pause != nil && p.history != nil {
		i := p.history.CurrentIndex()
		p.pause.SetEnabled(!p.busy && i >= 0 && i < len(p.items) &&
			(p.items[i].State == "published" || p.items[i].State == "trial"))
	}
}

func (p *clientReleaseUI) saveRelease() {
	if p.busy {
		return
	}
	address := strings.TrimSpace(p.direct.Text())
	if _, err := updateDirectURL(address); err != nil {
		p.output.SetText(err.Error())
		return
	}
	p.busy = true
	p.refreshButtons()
	p.output.SetText("正在从网盘下载 ZIP 以核验直链，校验通过后自动保存。")
	var record clientrelease.Record
	managerJob("客户端发布", "保存更新包直链", func(c *adminapi.Client) error {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
		defer cancel()
		var available []releaseSummary
		if err := c.Do(ctx, "GET", releaseRoute, "", nil, &available); err != nil {
			return err
		}
		filename, err := downloadUpdateZIP(ctx, address)
		if err != nil {
			return err
		}
		defer os.Remove(filename)
		applicationWindow.Synchronize(func() {
			if currentManager() == c && p.busy {
				p.output.SetText("已读取 ZIP，正在核对签名和文件摘要。")
			}
		})
		declaration, _, err := clientrelease.ReadZIPDeclaration(filename)
		if err != nil {
			return err
		}
		declaration.URL = address
		if err = c.Do(ctx, "POST", releaseRoute+"/verify", adminapi.NewRequestID(), declaration, nil); err != nil {
			return err
		}
		pkg, _, err := clientrelease.ReadZIP(filename)
		if err != nil {
			return err
		}
		if pkg.SHA != declaration.SHA || pkg.Size != declaration.Size {
			return fmt.Errorf("校验期间 ZIP 内容发生变化")
		}
		pkg.URL = address
		return c.Do(ctx, "POST", releaseRoute+"/save", adminapi.NewRequestID(), pkg, &record)
	}, func(err error) {
		p.finishRelease(record, err)
	})
}

func (p *clientReleaseUI) finishRelease(record clientrelease.Record, err error) {
	p.busy = false
	defer p.refreshButtons()
	if err != nil {
		p.output.SetText(err.Error())
		return
	}
	p.active = record
	p.showRecord(record, nil)
	if p.more.Visible() {
		p.loadHistory(record.ID)
	}
}

func (p *clientReleaseUI) selected() string {
	i := p.history.CurrentIndex()
	if i < 0 || i >= len(p.items) {
		return ""
	}
	return p.items[i].ID
}

func (p *clientReleaseUI) loadHistory(selectID string) {
	p.historyStatus.SetText("正在读取历史版本…")
	var entries []releaseSummary
	managerJob("客户端发布", "读取发布历史", func(c *adminapi.Client) error {
		return c.Do(context.Background(), "GET", releaseRoute, "", nil, &entries)
	}, func(err error) {
		if err != nil {
			p.historyStatus.SetText(err.Error())
			return
		}
		if selectID == "" {
			selectID = p.selected()
		}
		sort.SliceStable(entries, func(i, j int) bool { return entries[i].Created > entries[j].Created })
		p.items = entries
		names := make([]string, 0, len(entries))
		selected := -1
		for i, item := range entries {
			names = append(names, fmt.Sprintf("%s    %s    %s", item.Created, releaseState(item.State), item.Title))
			if item.ID == selectID {
				selected = i
			}
		}
		p.history.SetModel(names)
		p.history.SetCurrentIndex(selected)
		if len(entries) == 0 {
			p.historyStatus.SetText("还没有发布记录。")
		} else {
			p.historyStatus.SetText(fmt.Sprintf("共 %d 条，选择一条可查看核验结果。", len(entries)))
		}
		p.refreshButtons()
	})
}

func releaseState(state string) string {
	labels := map[string]string{"imported": "已导入", "verified": "已验直链", "trial": "当前隔离渠道已生效", "published": "已生效", "paused": "已暂停"}
	return labels[state]
}

func (p *clientReleaseUI) showSelected() {
	p.refreshButtons()
	if p.busy {
		return
	}
	id := p.selected()
	if id == "" {
		return
	}
	var baselineID string
	for _, item := range p.items {
		if item.ID != id && item.Published != "" {
			baselineID = item.ID
			break
		}
	}
	var record, baseline clientrelease.Record
	managerJob("客户端发布", "读取清单", func(c *adminapi.Client) error {
		if err := c.Do(context.Background(), "GET", releaseRoute+"/"+id, "", nil, &record); err != nil {
			return err
		}
		if baselineID != "" {
			return c.Do(context.Background(), "GET", releaseRoute+"/"+baselineID, "", nil, &baseline)
		}
		return nil
	}, func(err error) {
		if p.selected() != id || p.busy || !p.more.Visible() {
			return
		}
		if err != nil {
			p.historyStatus.SetText(err.Error())
			return
		}
		p.showRecord(record, &baseline)
	})
}

func (p *clientReleaseUI) showRecord(record clientrelease.Record, baseline *clientrelease.Record) {
	result, err := describeClientRelease(record, baseline)
	if err != nil {
		p.output.SetText(err.Error())
		return
	}
	p.output.SetText(result)
}

func describeClientRelease(record clientrelease.Record, baseline *clientrelease.Record) (string, error) {
	target, _, err := clientrelease.ReadManifest(record.Package.Envelope)
	if err != nil {
		return "", err
	}
	prev := map[string]string{}
	var comparison string
	if baseline != nil && baseline.ID != "" {
		if original, _, err := clientrelease.ReadManifest(baseline.Package.Envelope); err == nil {
			comparison = baseline.Title
			for _, file := range original.Files {
				prev[file.Path] = file.SHA
			}
		}
	}
	verification := "待校验，尚未从直链下载并核对 ZIP"
	if record.Checked != "" {
		verification = "公网下载通过，ZIP 大小与 SHA-256 一致（" + record.Checked + "）"
	}
	lines := []string{
		"更新记录：" + record.Title,
		"当前状态：" + releaseState(record.State),
		"下一步：" + nextReleaseStep(record.State),
		"更新包直链：" + record.Package.URL,
		"公网直链校验：" + verification,
		fmt.Sprintf("ZIP 大小：%.2f MiB（%d 字节）  ·  ZIP 内文件：%d 项  ·  受管文件：%d 项",
			float64(record.Package.Size)/(1<<20), record.Package.Size, len(target.Members), len(target.Files)),
		"ZIP SHA-256：" + record.Package.SHA,
		"登记时间：" + record.Created,
	}
	if record.Trial != "" {
		lines = append(lines, "隔离生效时间："+record.Trial)
	}
	if record.Published != "" {
		lines = append(lines, "正式生效时间："+record.Published)
	}
	if record.Paused != "" {
		lines = append(lines, "暂停时间："+record.Paused)
	}

	members := make(map[string]bool, len(target.Members))
	for _, member := range target.Members {
		members[member] = true
	}
	if comparison != "" {
		lines = append(lines, "", "文件差异（对照："+comparison+"）")
	} else {
		lines = append(lines, "", "文件清单")
	}
	var unchanged int
	for _, file := range target.Files {
		if comparison == "" {
			label := "受管目标"
			if members[file.Path] {
				label = "ZIP 内"
			}
			lines = append(lines, label+"  "+file.Path)
			continue
		}
		before, existed := prev[file.Path]
		delete(prev, file.Path)
		switch {
		case !existed:
			lines = append(lines, "新增  "+file.Path)
		case before != file.SHA:
			lines = append(lines, "更新  "+file.Path)
		default:
			unchanged++
		}
	}
	if comparison != "" {
		missing := make([]string, 0, len(prev))
		for name := range prev {
			missing = append(missing, name)
		}
		sort.Strings(missing)
		for _, name := range missing {
			lines = append(lines, "当前清单未登记  "+name)
		}
		lines = append(lines, fmt.Sprintf("同摘要文件：%d 项", unchanged))
	}
	return strings.Join(lines, "\r\n"), nil
}

func nextReleaseStep(state string) string {
	switch state {
	case "imported":
		return "保存直链，后台会自动校验。"
	case "verified":
		return "保存后，玩家登录器即可检查该更新。"
	case "trial":
		return "隔离登录器可以检查并安装此更新。"
	case "published":
		return "玩家登录器会按发布顺序补齐更新。"
	case "paused":
		return "此记录已暂停推送，修正后保存新版 ZIP 的直链。"
	default:
		return "查看历史版本，核对发布记录。"
	}
}

func (p *clientReleaseUI) pauseSelected() {
	if p.busy {
		return
	}
	id := p.selected()
	if id == "" {
		p.historyStatus.SetText("请选择要暂停的历史版本。")
		return
	}
	if !walkConfirm(p.window.Form(), "暂停所选发布", "暂停后可以保存修正版的新直链。确认暂停？") {
		return
	}
	p.busy = true
	p.refreshButtons()
	var record clientrelease.Record
	managerJob("客户端发布", "暂停所选发布", func(c *adminapi.Client) error {
		body := map[string]any{"id": id, "action": "pause"}
		return c.Do(context.Background(), "POST", releaseRoute+"/action", adminapi.NewRequestID(), body, &record)
	}, func(err error) {
		p.finishRelease(record, err)
	})
}
