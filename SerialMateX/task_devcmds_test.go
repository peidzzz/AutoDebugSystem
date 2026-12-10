package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeCmdSet 在 auto_cmds 目录里放一套命令集文件（路径格式与 exe 运行期一致）。
func writeCmdSet(t *testing.T, root, name, content string) {
	t.Helper()
	dir := filepath.Join(root, autoCmdSetsDirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".txt"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// 设备没选命令集时跟随 AUTO CMD 当前集合（空行会被丢掉）。
func TestDeviceTaskCmdsFollowsActiveSet(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SERIALMATEX_AUTOCMD_DIR", root)

	app := &App{}
	if err := app.SaveAutoCmds([]AutoCmd{
		{Type: "TX", Text: "AT+VER?", Enter: true},
		{Type: "TX", Text: "   ", Enter: true},
		{Type: "RX", Text: "READY", Number: 3},
	}); err != nil {
		t.Fatalf("save active: %v", err)
	}

	s, _ := newPipeSession(t, 0, "dev-1", "板卡A")
	got, err := app.deviceTaskCmds([]*deviceSession{s}, filterAutoCmds(app.GetAutoCmds()))
	if err != nil {
		t.Fatalf("deviceTaskCmds: %v", err)
	}
	list := got["dev-1"]
	if len(list) != 2 || list[0].Text != "AT+VER?" || list[1].Text != "READY" {
		t.Fatalf("跟随当前集合出错: %#v", list)
	}
}

// 设备配了命令集就读那套文件：每台设备可以不一样。
func TestDeviceTaskCmdsUsesPerDeviceSet(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SERIALMATEX_AUTOCMD_DIR", root)

	app := &App{}
	if err := app.SaveAutoCmds([]AutoCmd{{Type: "TX", Text: "COMMON", Enter: true}}); err != nil {
		t.Fatalf("save active: %v", err)
	}
	writeCmdSet(t, root, "power", "TX pwr 0\nRX pwr-ok 2\n")

	a, _ := newPipeSession(t, 0, "dev-1", "板卡A")
	a.cfg.CmdSet = "power"
	b, _ := newPipeSession(t, 1, "dev-2", "板卡B")

	got, err := app.deviceTaskCmds(
		[]*deviceSession{a, b}, filterAutoCmds(app.GetAutoCmds()))
	if err != nil {
		t.Fatalf("deviceTaskCmds: %v", err)
	}
	if list := got["dev-1"]; len(list) != 2 || list[0].Text != "pwr" || list[1].Text != "pwr-ok" {
		t.Fatalf("dev-1 命令集不对: %#v", list)
	}
	if list := got["dev-2"]; len(list) != 1 || list[0].Text != "COMMON" {
		t.Fatalf("dev-2 应跟随当前集合: %#v", list)
	}
}

// 设备选的命令集文件不存在时直接报错，错误里点名设备与集合。
func TestDeviceTaskCmdsMissingSetReportsError(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SERIALMATEX_AUTOCMD_DIR", root)

	app := &App{}
	s, _ := newPipeSession(t, 0, "dev-1", "板卡A")
	s.cfg.CmdSet = "nope"
	_, err := app.deviceTaskCmds([]*deviceSession{s}, nil)
	if err == nil || !strings.Contains(err.Error(), "板卡A") || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("错误应点名设备与命令集，实际 %v", err)
	}
}

// 所有设备都没命令时 hasDeviceCmds 为假（允许 PING-only 任务）。
func TestHasDeviceCmds(t *testing.T) {
	if hasDeviceCmds(nil) || hasDeviceCmds(map[string][]AutoCmd{"dev-1": nil}) {
		t.Fatal("空列表不该算有命令")
	}
	if !hasDeviceCmds(map[string][]AutoCmd{"dev-1": {}, "dev-2": {{Type: "TX", Text: "x"}}}) {
		t.Fatal("只要有一台有命令就算有")
	}
}
