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
	minWidth, minHeight = 760, 300
)

type command uint8

const (
	refresh command = iota
	register
	unregister
)

type model struct {
	state                 registration.State
	regErr, dbErr, notice string
	failed                bool
	snapshot              activity.Snapshot
}

type releaseState struct {
	result            release.Result
	err               error
	checked, checking bool
	openFailed        bool
}

type dashboard struct {
	model
	dir        string
	busy       bool
	send       func(command)
	win        *mygo.Window
	updates    releaseState
	startCheck func()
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
		app := dashboard{dir: dir, busy: true, send: func(action command) { requests <- action }}
		win := mygo.NewWindow(mygo.WindowOptions{
			Title: appName, Width: 860, Height: 340, MinWidth: minWidth, MinHeight: minHeight,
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
		}
		state, err := reg.Status()
		current.state, current.regErr = state, errorText(err)
		if store == nil {
			store, err = activity.Open(dir)
		} else {
			err = nil
		}
		if err == nil {
			current.snapshot, err = store.Read()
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
		m.snapshot.Active != other.snapshot.Active ||
		m.snapshot.UnknownExtensionVersion != other.snapshot.UnknownExtensionVersion ||
		m.snapshot.LastExtensionVersion != other.snapshot.LastExtensionVersion ||
		!slices.Equal(m.snapshot.ExtensionVersions, other.snapshot.ExtensionVersions)
}

func errorText(err error) string {
	if err != nil {
		return err.Error()
	}
	return ""
}

func (d *dashboard) apply(next model, explicit bool) {
	d.model = next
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
			ui.Column(c).Grow(1).MinHeight(0).FillWidth().Padding(t.Space(3), t.Space(4)).Gap(t.Space(3)).Children(func() {
				ui.Row(c).FillWidth().Shrink(0).AlignItems(ui.Stretch).Gap(t.Space(3)).Children(func() {
					d.connection(c)
					d.updateCard(c)
				})
				ui.Row(c).FillWidth().Shrink(0).Gap(t.Space(2)).AlignItems(ui.Center).Children(func() {
					md3e.Text(c, "数据目录", tokens.LabelMedium, true).Shrink(0)
					md3e.Text(c, d.dir, tokens.BodySmall).MinWidth(0).SingleLine().Tooltip(d.dir)
				})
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
			md3e.Text(c, appName, tokens.LabelLarge, true)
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

func (d *dashboard) button(c *ui.Context, label string, variant md3e.ButtonVariant, disabled bool) bool {
	return md3e.Button(c, label, md3e.ButtonOptions{Variant: variant, Size: tokens.SizeS, Disabled: disabled || d.busy}).Clicked()
}
