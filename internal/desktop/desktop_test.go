package desktop

import (
	"testing"
	"time"

	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/activity"
	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/registration"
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
