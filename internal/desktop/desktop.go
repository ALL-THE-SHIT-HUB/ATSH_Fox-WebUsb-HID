// Package desktop is the interactive entry point for the native host.
package desktop

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/activity"
	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/appversion"
	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/registration"
	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/release"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	md3e "github.com/imicola/mygo-md3e"
	"github.com/imicola/mygo-md3e/symbols"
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

type releaseState struct {
	result            release.Result
	err               error
	checked, checking bool
	openFailed        bool
}

type dashboard struct {
	model
	dir           string
	busy, confirm bool
	selected      int
	selectedID    int64
	list          ui.ListState
	send          func(command)
	win           *mygo.Window
	updates       releaseState
	startCheck    func()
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
	ctx, cancel := context.WithCancel(context.Background())
	stop := sync.OnceFunc(func() {
		cancel()
		close(done)
	})
	var stopped chan struct{}
	mygo.App.WhenReady(func() {
		requests := make(chan command, 1)
		stopped = make(chan struct{})
		app := dashboard{dir: dir, busy: true, selected: -1, send: func(action command) { requests <- action }}
		win := mygo.NewWindow(mygo.WindowOptions{
			Title: appName, Width: 1000, Height: 748, MinWidth: minWidth, MinHeight: minHeight,
			TitleBarStyle: mygo.TitleBarHidden, HideWindowButtons: true,
			Content: ui.View(app.view),
		})
		app.win = win
		win.OnClosed(stop)
		win.OnMaximize(win.Invalidate)
		win.OnUnmaximize(win.Invalidate)
		app.startCheck = func() {
			go func() {
				result, err := release.Check(ctx)
				if ctx.Err() == nil {
					win.Update(func() { app.updates = releaseState{checked: true, result: result, err: err} })
				}
			}()
		}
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
		m.snapshot.UnknownExtensionVersion != other.snapshot.UnknownExtensionVersion ||
		m.snapshot.LastExtensionVersion != other.snapshot.LastExtensionVersion ||
		!slices.Equal(m.snapshot.ExtensionVersions, other.snapshot.ExtensionVersions) ||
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
		ui.Column(c).Fill().Background(theme.Colors.Surface).Children(func() {
			d.caption(c)
			md3e.TopAppBar(c.Key("appbar"), "Firefox 设备桥接", md3e.TopAppBarOptions{
				Subtitle: "WEBUSB / WEBHID   ·   本机宿主管理",
			}).FillWidth().Shrink(0)
			ui.Column(c).Grow(1).MinHeight(0).FillWidth().Padding(0, t.Space(4), t.Space(3), t.Space(4)).Gap(t.Space(3)).Children(func() {
				ui.Row(c).FillWidth().Shrink(0).AlignItems(ui.Stretch).Gap(t.Space(3)).Children(func() {
					d.connection(c)
					d.updateCard(c)
				})
				d.history(c)
				ui.Row(c).FillWidth().Shrink(0).Gap(t.Space(2)).AlignItems(ui.Center).Children(func() {
					md3e.Text(c, "数据目录", tokens.LabelMedium, true).Shrink(0)
					md3e.Text(c, d.dir, tokens.BodySmall).MinWidth(0).SingleLine().Tooltip(d.dir)
				})
			})
			md3e.ConfirmDialog(c.Key("clear-dialog"), &d.confirm, md3e.ConfirmDialogOptions{
				Headline: "清空调用记录？", SupportingText: "会删除全部调用次数与详情，不会关闭 Firefox 连接。此操作无法撤销。",
				ConfirmLabel: "确认清空", CancelLabel: "保留记录", Destructive: true, OnConfirm: func() { d.act(clearHistory) },
			})
		})
	}).Fill()
}

// Overlapping window outlines distinguish Restore from Maximize.
var restoreSymbol = symbols.CustomEvenOdd("M7 4H20V17H18V6H7ZM4 8H16V20H4ZM6 10V18H14V10Z")

func (d *dashboard) caption(c *ui.Context) {
	t := c.Theme()
	colors := md3e.CurrentTheme(c).Colors
	// The drag region is a sibling of the controls, so caption gestures never
	// cover their pointer targets. TitleBarHidden retains all native resize edges.
	ui.Row(c).FillWidth().Shrink(0).Background(colors.SurfaceContainerLow).AlignItems(ui.Center).Children(func() {
		ui.Row(c).Grow(1).Height(t.Space(11)).PaddingX(t.Space(4)).AlignItems(ui.Center).DragWindow().Children(func() {
			md3e.Text(c, "Fox WebUSB", tokens.LabelLarge, true)
		})
		opts := md3e.IconButtonOptions{Size: tokens.SizeXS, Width: md3e.IconButtonWidthWide}
		md3e.IconButton(c.Key("minimize"), "最小化", symbols.Minimize.Draw, opts).Tooltip("最小化").OnClick(func() {
			if d.win != nil {
				d.win.Minimize()
			}
		})
		label, icon := "最大化", symbols.Maximize
		if d.win != nil && d.win.IsMaximized() {
			label, icon = "还原", restoreSymbol
		}
		md3e.IconButton(c.Key("maximize"), label, icon.Draw, opts).Tooltip(label).MaximizeButton().OnClick(func() {
			if d.win != nil {
				d.win.ToggleMaximize()
			}
		})
		md3e.IconButton(c.Key("close"), "关闭", symbols.Close.Draw, opts).Tooltip("关闭").OnClick(func() {
			if d.win != nil {
				d.win.Close()
			}
		})
		ui.Box(c).Width(t.Space(1))
	})
}

func (s releaseState) status() string {
	switch {
	case s.checking:
		return "正在检查宿主更新…"
	case !s.checked:
		return "在 GitHub Releases 查找宿主更新。"
	case s.err != nil:
		return "检查失败，请稍后重试。"
	case s.result.Version == "":
		return "尚无正式版本发布。"
	case s.result.URL != "":
		if s.openFailed {
			return "无法打开发布页面，请重试。"
		}
		return "发现新版本 v" + s.result.Version
	case s.result.Version == appversion.Current:
		return "当前宿主已是最新版本。"
	default:
		return "没有更新，最新正式版为 v" + s.result.Version
	}
}

func (d *dashboard) updateCard(c *ui.Context) {
	t := c.Theme()
	colors := md3e.CurrentTheme(c).Colors
	md3e.FilledCard(c.Key("update"), func() {
		ui.Column(c).Grow(1).Gap(t.Space(2)).Children(func() {
			md3e.Text(c, "宿主版本", tokens.TitleMedium, true)
			md3e.Text(c, "v"+appversion.Current, tokens.HeadlineSmall, true)
			status := d.updates.status()
			message := md3e.Text(c, status, tokens.BodyMedium).MaxLines(2)
			if d.updates.err != nil && !d.updates.checking {
				message.Tooltip(d.updates.err.Error())
			}
			ui.Spacer(c)
			ui.Row(c).Gap(t.Space(1)).Children(func() {
				if url := d.updates.result.URL; url != "" && !d.updates.checking {
					if md3e.Button(c.Key("release-page"), "查看发布", md3e.ButtonOptions{
						Variant: md3e.ButtonFilled, Size: tokens.SizeXS, TrailingIcon: symbols.OpenInNew.Draw,
					}).Clicked() {
						c.OpenURLThen(url, func(err error) {
							if d.updates.result.URL == url {
								d.updates.openFailed = err != nil
							}
						})
					}
				}
				if md3e.Button(c.Key("check-update"), "检查更新", md3e.ButtonOptions{
					Variant: md3e.ButtonTonal, Size: tokens.SizeXS, Disabled: d.updates.checking,
				}).Clicked() && d.startCheck != nil {
					d.updates = releaseState{checking: true}
					d.startCheck()
				}
			})
		})
	}, md3e.CardOptions{ContainerColor: colors.SecondaryContainer, ContentColor: colors.OnSecondaryContainer}).Grow(1).Basis(0)
}

func (d *dashboard) extensionVersion() string {
	s := d.snapshot
	if d.dbErr != "" {
		return "扩展版本不可用"
	}
	if s.Active > 0 {
		if len(s.ExtensionVersions) == 0 {
			return "当前连接未报告扩展版本"
		}
		text := "当前扩展版本：" + strings.Join(s.ExtensionVersions, "、")
		if s.UnknownExtensionVersion {
			text += " · 部分连接未报告版本"
		}
		return text
	}
	if s.LastExtensionVersion != "" {
		return "上次报告的扩展版本：" + s.LastExtensionVersion
	}
	return "等待 Firefox 扩展报告版本"
}

func (d *dashboard) connection(c *ui.Context) {
	t := c.Theme()
	md3e.FilledCard(c.Key("connection"), func() {
		ui.Column(c).Grow(1).Gap(t.Space(2)).Children(func() {
			md3e.Text(c, "Firefox 宿主", tokens.TitleMedium, true)
			ui.Row(c).AlignItems(ui.Center).Gap(t.Space(2)).Children(func() {
				label, tone := d.registrationLabel()
				md3e.StatusPill(c.Key("registration"), label, md3e.StatusPillOptions{Tone: tone})
				label, tone = d.connectionLabel()
				md3e.StatusPill(c.Key("live"), label, md3e.StatusPillOptions{Tone: tone})
			})
			version := d.extensionVersion()
			md3e.Text(c, version, tokens.BodyMedium).MaxLines(2).Tooltip(version)
			if status := cmp.Or(d.regErr, d.notice); status != "" {
				colors := md3e.CurrentTheme(c).Colors
				color := colors.OnSurfaceVariant
				if d.regErr != "" || d.failed {
					color = colors.Error
				}
				md3e.Text(c, status, tokens.BodySmall).TextColor(color).SingleLine().Tooltip(status)
			}
			ui.Spacer(c)
			ui.Row(c).Gap(t.Space(1)).Children(func() {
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
	}, md3e.CardOptions{Hairline: true}).Grow(1.35).Basis(0)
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
	md3e.OutlinedCard(c.Key("history"), func() {
		ui.Column(c).Grow(1).MinHeight(0).Gap(t.Space(2)).Children(func() {
			ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(t.Space(2)).Children(func() {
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
			switch {
			case d.dbErr != "":
				md3e.EmptyState(c.Key("storage-error"), "无法读取本地记录", md3e.EmptyStateOptions{
					Icon: symbols.Warning.Draw, Description: "请检查程序所在目录是否可写。",
				}).Grow(1).MinHeight(0).Tooltip(d.dbErr)
			case len(d.snapshot.Calls) == 0:
				title, description := "还没有调用记录", "Firefox 与宿主通信后，记录会出现在这里。"
				if d.state == "" {
					title, description = "正在读取调用记录", "正在检查本机宿主状态。"
				}
				md3e.EmptyState(c.Key("empty"), title, md3e.EmptyStateOptions{
					Icon: symbols.History.Draw, Description: description,
				}).Grow(1).MinHeight(0)
			default:
				d.calls(c)
			}
		})
	}, md3e.CardOptions{ShapeScale: tokens.ShapeLargeIncreased}).Grow(1).MinHeight(0)
}

func (d *dashboard) calls(c *ui.Context) {
	t := c.Theme()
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
		detail := fmt.Sprintf("%s · %s · %s", entry.Method, entry.Result, cmp.Or(entry.Detail, "无附加参数"))
		md3e.Text(c, detail, tokens.BodyMedium).MaxLines(2).Shrink(0).Tooltip(detail)
	}
	ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(t.Space(2)).Children(func() {
		pageLabel := "最新记录"
		if d.before != 0 {
			pageLabel = "较早记录"
		}
		md3e.Text(c, fmt.Sprintf("%s · 本页 %d 条", pageLabel, len(d.snapshot.Calls)), tokens.LabelMedium)
		ui.Spacer(c)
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
