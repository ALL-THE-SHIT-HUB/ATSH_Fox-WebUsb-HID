// Package desktop is the interactive entry point for the native host.
package desktop

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/activity"
	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/registration"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	md3e "github.com/imicola/mygo-md3e"
	"github.com/imicola/mygo-md3e/tokens"
)

const (
	appName             = "ATSH_Fox-WebUsb-HID"
	pageSize            = 75
	minWidth, minHeight = 760, 640
)

type command uint8

const (
	refresh command = iota
	register
	unregister
	clearHistory
	older
	latest
)

type model struct {
	state                 registration.State
	regErr, dbErr, notice string
	failed                bool
	snapshot              activity.Snapshot
	before                int64
	hasOlder              bool
}

type dashboard struct {
	model
	dir           string
	busy, confirm bool
	selected      int
	selectedID    int64
	list          ui.ListState
	send          func(command)
}

func Run(exe string) error {
	dir := filepath.Dir(exe)
	mygo.App.SetName(appName)
	for _, name := range []mygo.PathName{mygo.PathUserData, mygo.PathCache, mygo.PathLogs, mygo.PathTemp} {
		mygo.App.SetPath(name, dir)
	}
	if info, err := os.Lstat(filepath.Join(dir, "crash.log")); err == nil && !info.Mode().IsRegular() {
		// MyGo opens crash.log itself. A path below an ordinary file makes
		// that optional log unavailable without following the existing link.
		mygo.App.SetPath(mygo.PathLogs, exe)
	}
	done := make(chan struct{})
	stop := sync.OnceFunc(func() { close(done) })
	var stopped chan struct{}
	mygo.App.WhenReady(func() {
		requests := make(chan command, 1)
		stopped = make(chan struct{})
		app := dashboard{dir: dir, busy: true, selected: -1, send: func(action command) { requests <- action }}
		win := mygo.NewWindow(mygo.WindowOptions{
			Title: appName, Width: 1000, Height: 748, MinWidth: minWidth, MinHeight: minHeight,
			Content: ui.View(app.view),
		})
		win.OnClosed(stop)
		go func() {
			defer close(stopped)
			monitor(dir, registration.New(exe), requests, done, func(next model, explicit bool) {
				win.Update(func() { app.apply(next, explicit) })
			})
		}()
	})
	err := mygo.App.Run()
	stop()
	if stopped != nil {
		<-stopped
	}
	return err
}

func monitor(dir string, reg registration.Registration, requests <-chan command, done <-chan struct{}, publish func(model, bool)) {
	var store *activity.Store
	defer func() {
		if store != nil {
			store.Close()
		}
	}()
	var current model
	update := func(action command, explicit bool) {
		previous := current
		if explicit {
			current.notice, current.failed = "", false
		}
		var actionErr error
		switch action {
		case register:
			actionErr = reg.Register()
			current.notice = "已为当前用户注册。"
		case unregister:
			actionErr = reg.Unregister()
			current.notice = "已取消注册。Firefox 原有连接会在浏览器断开时结束。"
		case older:
			if n := len(current.snapshot.Calls); n != 0 && current.hasOlder {
				current.before = current.snapshot.Calls[n-1].ID
			}
		case latest:
			current.before = 0
		}
		state, err := reg.Status()
		current.state, current.regErr = state, errorText(err)
		if store == nil {
			store, err = activity.Open(dir)
		} else {
			err = nil
		}
		if action == clearHistory {
			actionErr = err
			if store != nil {
				actionErr = store.Clear()
			}
			if actionErr == nil {
				current.before = 0
			}
			current.notice = "已清空调用次数和详情。"
		}
		if err == nil {
			var snapshot activity.Snapshot
			snapshot, err = store.Read(current.before, pageSize+1)
			if err == nil && current.before != 0 && len(snapshot.Calls) == 0 {
				// Another management window cleared history while this one was on an older page.
				current.before = 0
				snapshot, err = store.Read(0, pageSize+1)
			}
			if err == nil {
				current.hasOlder = len(snapshot.Calls) > pageSize
				snapshot.Calls = snapshot.Calls[:min(pageSize, len(snapshot.Calls))]
				current.snapshot = snapshot
			}
		}
		current.dbErr = errorText(err)
		if actionErr != nil {
			current.notice, current.failed = actionErr.Error(), true
		}
		if explicit || current.changed(previous) {
			publish(current, explicit)
		}
	}
	update(refresh, true)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			return
		case action := <-requests:
			update(action, true)
		case <-ticker.C:
			update(refresh, false)
		}
	}
}

func (m model) changed(other model) bool {
	return m.state != other.state || m.regErr != other.regErr || m.dbErr != other.dbErr ||
		m.before != other.before || m.hasOlder != other.hasOlder || m.snapshot.Total != other.snapshot.Total ||
		m.snapshot.Succeeded != other.snapshot.Succeeded || m.snapshot.Active != other.snapshot.Active ||
		!slices.Equal(m.snapshot.Calls, other.snapshot.Calls)
}

func errorText(err error) string {
	if err != nil {
		return err.Error()
	}
	return ""
}

func (d *dashboard) apply(next model, explicit bool) {
	if d.before != next.before {
		d.list.ScrollTo(0, ui.Start)
	}
	d.model = next
	d.selected = slices.IndexFunc(d.snapshot.Calls, func(c activity.Call) bool { return c.ID == d.selectedID })
	if d.selected < 0 {
		d.selectedID = 0
	}
	if explicit {
		d.busy = false
	}
}

func (d *dashboard) act(cmd command) {
	if !d.busy {
		d.busy = true
		d.send(cmd)
	}
}

func (d *dashboard) view(c *ui.Context) {
	theme := md3e.DefaultTheme(c)
	md3e.ThemeScope(c.Key("theme"), theme, func() {
		t := c.Theme()
		ui.Column(c).Fill().Background(theme.Colors.Surface).Padding(t.Space(5)).Gap(t.Space(3)).Children(func() {
			ui.Column(c).Gap(t.Space(1)).Children(func() {
				md3e.Text(c, "Firefox 设备桥接", tokens.HeadlineMedium, true)
				md3e.Text(c, "ATSH_Fox-WebUsb-HID  /  WebUSB 与 WebHID", tokens.BodyMedium)
			})
			d.connection(c)
			if d.notice != "" {
				tone := md3e.ToneSuccess
				if d.failed {
					tone = md3e.ToneError
				}
				md3e.Banner(c.Key("action-notice"), d.notice, md3e.BannerOptions{Tone: tone})
			}
			d.history(c)
			md3e.Text(c, d.dir, tokens.BodySmall).SingleLine().Tooltip(d.dir)
			md3e.ConfirmDialog(c.Key("clear-dialog"), &d.confirm, md3e.ConfirmDialogOptions{
				Headline: "清空调用记录？", SupportingText: "会删除全部调用次数与详情，不会关闭 Firefox 连接。此操作无法撤销。",
				ConfirmLabel: "确认清空", CancelLabel: "保留记录", Destructive: true, OnConfirm: func() { d.act(clearHistory) },
			})
		})
	}).Fill()
}

func (d *dashboard) connection(c *ui.Context) {
	t := c.Theme()
	md3e.FilledCard(c.Key("connection"), func() {
		ui.Column(c).FillWidth().Gap(t.Space(2)).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(t.Space(3)).Children(func() {
				md3e.Text(c, "Firefox 宿主", tokens.TitleMedium, true)
				label, tone := d.registrationLabel()
				md3e.StatusPill(c.Key("registration"), label, md3e.StatusPillOptions{Tone: tone})
				label, tone = d.connectionLabel()
				md3e.StatusPill(c.Key("live"), label, md3e.StatusPillOptions{Tone: tone})
			})
			if d.regErr != "" {
				md3e.Banner(c.Key("registration-error"), d.regErr, md3e.BannerOptions{Tone: md3e.ToneError})
			} else {
				md3e.Text(c, "在 Firefox 扩展中检查连接，或打开网页的设备选择窗口。", tokens.BodySmall)
			}
			ui.Row(c).Gap(t.Space(2)).Children(func() {
				if d.button(c.Key("register"), "注册到 Firefox", md3e.ButtonFilled, d.state != registration.Missing && d.state != registration.Broken) {
					d.act(register)
				}
				if d.button(c.Key("unregister"), "取消注册", md3e.ButtonOutlined, d.state != registration.Registered && d.state != registration.Broken) {
					d.act(unregister)
				}
				if d.button(c.Key("refresh"), "刷新状态", md3e.ButtonText, false) {
					d.act(refresh)
				}
			})
		})
	}).FillWidth().Shrink(0)
}

func (d *dashboard) registrationLabel() (string, md3e.SemanticTone) {
	switch d.state {
	case registration.Registered:
		return "已注册", md3e.ToneSuccess
	case registration.Missing:
		return "未注册", md3e.ToneNeutral
	case registration.Conflict:
		return "已有其他注册", md3e.ToneWarning
	case registration.Broken:
		return "注册异常", md3e.ToneError
	default:
		return "正在检查注册", md3e.ToneNeutral
	}
}

func (d *dashboard) connectionLabel() (string, md3e.SemanticTone) {
	if d.dbErr != "" {
		return "连接状态不可用", md3e.ToneError
	}
	if count := d.snapshot.Active; count > 0 {
		return fmt.Sprintf("已连接 · %d", count), md3e.ToneSuccess
	}
	if d.state == "" {
		return "等待检查连接", md3e.ToneNeutral
	}
	return "当前未连接", md3e.ToneNeutral
}

func (d *dashboard) history(c *ui.Context) {
	t := c.Theme()
	ui.Row(c).AlignItems(ui.Center).Gap(t.Space(2)).Children(func() {
		md3e.Text(c, "调用记录", tokens.TitleLarge, true)
		if d.dbErr == "" {
			md3e.StatusPill(c.Key("total"), fmt.Sprintf("总计 %d", d.snapshot.Total), md3e.StatusPillOptions{Tone: md3e.TonePrimary})
			md3e.StatusPill(c.Key("success"), fmt.Sprintf("成功 %d", d.snapshot.Succeeded), md3e.StatusPillOptions{Tone: md3e.ToneSuccess})
		}
		ui.Spacer(c)
		if d.button(c.Key("clear"), "清空记录", md3e.ButtonTonal, d.snapshot.Total == 0 || d.dbErr != "") {
			d.confirm = true
		}
	})
	if d.dbErr != "" {
		md3e.Banner(c.Key("storage-error"), d.dbErr, md3e.BannerOptions{Title: "无法读取本地记录", Tone: md3e.ToneError})
	}
	if len(d.snapshot.Calls) == 0 || d.dbErr != "" {
		md3e.OutlinedCard(c.Key("empty"), func() {
			ui.Column(c).Fill().Center().Gap(t.Space(2)).Children(func() {
				if d.dbErr != "" {
					md3e.Text(c, "请检查程序所在目录是否可写", tokens.TitleMedium)
				} else {
					md3e.Text(c, "还没有调用记录", tokens.TitleMedium)
					md3e.Text(c, "Firefox 与宿主通信后，记录会出现在这里。", tokens.BodySmall)
				}
			})
		}).Grow(1).FillWidth().MinHeight(0)
		return
	}
	// Fixed widths fit an untruncated timestamp, result and durations. The
	// operation column shares the remaining width with the detail column.
	columns := [...]md3e.DataTableColumn{
		{Title: "时间", Width: t.Rem(12)}, {Title: "操作"}, {Title: "结果", Width: t.Rem(8)},
		{Title: "耗时", Width: t.Rem(7), Numeric: true}, {Title: "详情"},
	}
	previousSelection := d.selected
	md3e.DataTable(c.Key("calls"), columns[:], len(d.snapshot.Calls), func(row, col int) {
		entry := d.snapshot.Calls[row]
		text := cellText(entry, col)
		md3e.DataTableCellText(c, text).Tooltip(text)
	}, md3e.DataTableOptions{State: &d.list, Selected: &d.selected, Hairline: true, Label: "调用记录表格",
		ItemKey:  func(row int) any { return d.snapshot.Calls[row].ID },
		RowLabel: func(row int) string { return d.snapshot.Calls[row].Method },
	}).FillWidth().Grow(1).MinHeight(0)
	if d.selected != previousSelection {
		d.selectedID = 0
		if d.selected >= 0 && d.selected < len(d.snapshot.Calls) {
			d.selectedID = d.snapshot.Calls[d.selected].ID
		}
	}
	if d.selected >= 0 && d.selected < len(d.snapshot.Calls) {
		entry := d.snapshot.Calls[d.selected]
		md3e.Text(c, fmt.Sprintf("%s · %s · %s", entry.Method, entry.Result, cmp.Or(entry.Detail, "无附加参数")), tokens.BodySmall).MaxLines(2)
	}
	ui.Row(c).Gap(t.Space(2)).Children(func() {
		if d.button(c.Key("latest"), "返回最新", md3e.ButtonText, d.before == 0) {
			d.act(latest)
		}
		if d.button(c.Key("older"), "查看更早", md3e.ButtonText, !d.hasOlder) {
			d.act(older)
		}
	})
}

func (d *dashboard) button(c *ui.Context, label string, variant md3e.ButtonVariant, disabled bool) bool {
	return md3e.Button(c, label, md3e.ButtonOptions{Variant: variant, Size: tokens.SizeS, Disabled: disabled || d.busy}).Clicked()
}

func cellText(entry activity.Call, col int) string {
	switch col {
	case 0:
		return entry.Started.Local().Format("01-02 15:04:05.000")
	case 1:
		return entry.Method
	case 2:
		return entry.Result
	case 3:
		return entry.Duration.Round(time.Microsecond).String()
	default:
		return cmp.Or(entry.Detail, "—")
	}
}
