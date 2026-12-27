package desktop

import (
	"errors"
	"testing"
	"time"

	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/activity"
	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/appversion"
	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/registration"
	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/release"
	"github.com/egoist/mygo/ui"
)

func TestManagementControls(t *testing.T) {
	var actions []command
	d := dashboard{send: func(cmd command) { actions = append(actions, cmd) }}
	d.apply(model{state: registration.Missing}, true)
	tt := ui.NewTester(d.view, minWidth, minHeight)
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
		tt.Advance(300 * time.Millisecond)
	}
	lastIs := func(want command) {
		t.Helper()
		if len(actions) == 0 || actions[len(actions)-1] != want {
			t.Fatalf("actions %v, expected last %d", actions, want)
		}
	}
	click("注册到 Firefox")
	lastIs(register)
	d.apply(model{state: registration.Registered, snapshot: activity.Snapshot{Active: 1}}, true)
	tt.Frame()
	if !tt.HasText("已连接 · 1") {
		t.Fatalf("connected status missing: %q", tt.Texts())
	}
	click("取消注册")
	lastIs(unregister)
}

func TestUpdateCheckIsIndependentOfConnectionStatus(t *testing.T) {
	var actions []command
	checks := 0
	d := dashboard{
		send:       func(cmd command) { actions = append(actions, cmd) },
		startCheck: func() { checks++ },
	}
	d.apply(model{state: registration.Registered}, true)
	tt := ui.NewTester(d.view, minWidth, minHeight)
	if !tt.HasText("v"+appversion.Current) || checks != 0 {
		t.Fatalf("missing current version or started unrequested update check: %q", tt.Texts())
	}
	if err := tt.Click("检查更新"); err != nil {
		t.Fatal(err)
	}
	if !tt.HasText("正在检查宿主更新…") || checks != 1 {
		t.Fatalf("update check did not start: %q", tt.Texts())
	}
	if err := tt.Click("刷新状态"); err != nil {
		t.Fatal(err)
	}
	if len(actions) != 1 || actions[0] != refresh {
		t.Fatalf("connection status refresh blocked by the update check: %v", actions)
	}
	const url = "https://github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/releases/tag/v0.5.0"
	d.updates = releaseState{checked: true, result: release.Result{Version: "0.5.0", URL: url}}
	d.apply(model{state: registration.Registered}, true)
	tt.Frame()
	if !tt.HasText("发现新版本 v0.5.0") {
		t.Fatalf("refresh hid update result: %q", tt.Texts())
	}
	if err := tt.Click("查看发布"); err != nil {
		t.Fatal(err)
	}
	if opened := tt.OpenedURLs(); len(opened) != 1 || opened[0] != url {
		t.Fatalf("opened %v, want %s", opened, url)
	}
	for _, tc := range []struct {
		state releaseState
		want string
	}{
		{releaseState{checked: true}, "尚无正式版本发布。"},
		{releaseState{checked: true, result: release.Result{Version: appversion.Current}}, "当前宿主已是最新版本。"},
		{releaseState{checked: true, result: release.Result{Version: "0.3.0"}}, "没有更新，最新正式版为 v0.3.0"},
		{releaseState{checked: true, err: errors.New("offline")}, "检查失败，请稍后重试。"},
	} {
		d.updates = tc.state
		tt.Frame()
		if !tt.HasText(tc.want) || tt.HasText("查看发布") {
			t.Errorf("want %q without a release link, got %q", tc.want, tt.Texts())
		}
	}
}

func TestExtensionVersionTracksLiveAndLastReports(t *testing.T) {
	const last = "上次报告的扩展版本：0.3.0"
	var d dashboard
	d.apply(model{state: registration.Registered, snapshot: activity.Snapshot{LastExtensionVersion: "0.3.0"}}, true)
	tt := ui.NewTester(d.view, minWidth, minHeight)
	if !tt.HasText(last) {
		t.Fatalf("idle view is missing the last reported version: %q", tt.Texts())
	}
	next := d.model
	next.snapshot.Active = 3
	next.snapshot.UnknownExtensionVersion = true
	d.apply(next, false)
	tt.Frame()
	if !tt.HasText("当前连接未报告扩展版本") || tt.HasText(last) {
		t.Fatalf("last report leaked into live status: %q", tt.Texts())
	}
	next.snapshot.ExtensionVersions = []string{"0.4.0", "0.3.0"}
	if !next.changed(d.model) {
		t.Fatal("a version report with unchanged counts would not be published")
	}
	d.apply(next, false)
	tt.Frame()
	if !tt.HasText("当前扩展版本：0.4.0、0.3.0 · 部分连接未报告版本") || tt.HasText(last) {
		t.Fatalf("active reports not shown alongside unreported connections: %q", tt.Texts())
	}
}
