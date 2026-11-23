package main

import (
	"strings"
	"testing"
	"time"
)

// grep --color 会把目标词包在 ESC[01;31m ESC[K 与 ESC[m ESC[K 之间。
// 修复前：RX 匹配在带转义字节的原文上做子串，跨过着色边界就匹配不上。
const coloredWidth = "\x1b[01;31m\x1b[KWidth\x1b[m\x1b[K x2\r\n"

func startRxFixture(t *testing.T, cmds string) *App {
	t.Helper()
	writeTaskFixtures(t,
		"[Task]\nSaveLog=1\nAbnormalPause=0\nWaitSeconds=2\nDelaySeconds=0\nRunCount=1\n",
		cmds,
		"[Dev]\nName=Dev\nPort=COM9\nPWR-ON=0x01\nPWR-OFF=0x00\n")
	taskSendHook = func(string) string { return "Sent" }
	t.Cleanup(func() { taskSendHook = nil })

	app := &App{isConnected: true, connType: TypeSerial}
	if res := app.StartTask(TaskRunOptions{DeviceName: "Dev"}); res != "" {
		t.Fatalf("启动失败: %s", res)
	}
	return app
}

func TestTaskRxMatchIgnoresAnsiColors(t *testing.T) {
	app := startRxFixture(t, "RX Width x2 0\n")
	go func() {
		time.Sleep(300 * time.Millisecond)
		app.task.feed([]byte(coloredWidth))
	}()

	rt := waitTaskDone(t, app, 8*time.Second)
	if rt.NormalCount != 1 {
		t.Fatalf("带颜色的回包应该匹配成功: NormalCount=%d Message=%q", rt.NormalCount, rt.Message)
	}
	log := readTaskLog(t)
	if strings.ContainsRune(log, 0x1b) {
		t.Fatalf("日志里不该出现 ESC 字节:\n%s", log)
	}
	if !strings.Contains(log, "Width x2") {
		t.Fatalf("日志正文被吃掉:\n%s", log)
	}
}

func TestTaskLogHasNoEscapeBytes(t *testing.T) {
	app := startRxFixture(t, "TX AT 0\n")
	go func() {
		time.Sleep(300 * time.Millisecond)
		app.task.feed([]byte(coloredWidth))
	}()

	waitTaskDone(t, app, 8*time.Second)
	log := readTaskLog(t)
	for _, bad := range []string{"\x1b", "[K", "[0m", "[01;31m"} {
		if strings.Contains(log, bad) {
			t.Fatalf("日志残留控制序列 %q:\n%s", bad, log)
		}
	}
	if !strings.Contains(log, "Width x2") {
		t.Fatalf("日志缺正文:\n%s", log)
	}
}
