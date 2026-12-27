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
	d := dashboard{selected: -1, send: func(cmd command) { actions = append(actions, cmd) }}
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
	populated := model{state: registration.Registered, hasOlder: true, snapshot: activity.Snapshot{
		Active: 1, Total: 80, Succeeded: 79, Calls: []activity.Call{{ID: 5, Method: "transfer_out", Result: "stall", Detail: "endpoint=1, bytes=3, actual=0"}},
	}}
	d.apply(populated, true)
	tt.Frame()
	for _, label := range []string{"已连接 · 1", "总计 80", "transfer_out", "stall"} {
		if !tt.HasText(label) {
			t.Fatalf("missing %q: %q", label, tt.Texts())
		}
	}
	click("transfer_out")
	if !tt.HasText("transfer_out · stall · endpoint=1, bytes=3, actual=0") {
		t.Fatalf("selected call detail missing: %q", tt.Texts())
	}
	click("清空记录")
	if !tt.HasText("清空调用记录？") {
		t.Fatal("confirmation missing")
	}
	click("保留记录")
	if len(actions) != 1 || !tt.HasText("总计 80") {
		t.Fatalf("cancel changed history: %v %v", actions, tt.Texts())
	}
	click("查看更早")
	lastIs(older)
	populated.before = 5
	d.apply(populated, true)
	tt.Frame()
	click("返回最新")
	lastIs(latest)
	d.apply(populated, true)
	tt.Frame()
	click("清空记录")
	click("确认清空")
	lastIs(clearHistory)
	d.apply(model{state: registration.Registered, snapshot: activity.Snapshot{Active: 1}}, true)
	tt.Frame()
	if !tt.HasText("还没有调用记录") || !tt.HasText("已连接 · 1") {
		t.Fatalf("unexpected cleared state: %q", tt.Texts())
	}
	click("取消注册")
	lastIs(unregister)
}

func TestUpdateCheckIsIndependentOfHistory(t *testing.T) {
	var actions []command
	checks := 0
	d := dashboard{
		selected:   -1,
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
		t.Fatalf("history refresh blocked by the update check: %v", actions)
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
	d := dashboard{selected: -1}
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
