package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// capture 收集写到“设备侧”的字节，供断言 TX 内容。
type capture struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (c *capture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.Write(p)
}

func (c *capture) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

// newPipeSession 造一台已连接的假设备：rwc 用 net.Pipe，另一端收到什么就写进 capture。
func newPipeSession(t *testing.T, idx int, id, name string) (*deviceSession, *capture) {
	t.Helper()
	client, server := net.Pipe()
	cap := &capture{}
	go func() { _, _ = io.Copy(cap, server) }()
	t.Cleanup(func() { _ = client.Close(); _ = server.Close() })

	s := &deviceSession{
		cfg:       DeviceConfig{ID: id, Name: name, Kind: DeviceSerial, Port: "COMX"},
		rwc:       client,
		connected: true,
		ring:      newRxRing(1024),
		rx:        &rxChan{},
		idx:       idx,
	}
	return s, cap
}

func TestRunCommandsOnWritesTxAndLogs(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "devA.log")

	app := &App{}
	app.task.setDeviceLogs(map[string]*deviceLogWriter{"dev-1": {path: logPath}})
	s, cap := newPipeSession(t, 0, "dev-1", "板卡A")

	cmds := []AutoCmd{{Type: "TX", Text: "AT+VER?", Enter: true}}
	complete, reason := app.runCommandsOn(s, cmds, time.Now().Add(2*time.Second), context.Background())
	if !complete {
		t.Fatalf("应当成功，实际 %q", reason)
	}
	if got := cap.String(); got != "AT+VER?\r" {
		t.Fatalf("设备侧收到 %q，期望 %q", got, "AT+VER?\r")
	}
	body, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("读日志: %v", err)
	}
	if !strings.Contains(string(body), "[TX ") || !strings.Contains(string(body), "AT+VER?") {
		t.Fatalf("日志里缺少 TX 行: %q", string(body))
	}
}

func TestRunCommandsEverywhereReportsDeviceName(t *testing.T) {
	app := &App{}
	app.task.setDeviceLogs(nil)

	s1, _ := newPipeSession(t, 0, "dev-1", "板卡A")
	s2, _ := newPipeSession(t, 1, "dev-2", "板卡B")

	// 只有板卡A 会收到 READY（RX 命令开始等待之后才喂，之前的数据会被清掉）
	go func() {
		time.Sleep(100 * time.Millisecond)
		s1.rx.feed([]byte("READY\n"))
	}()

	cmds := []AutoCmd{{Type: "RX", Text: "READY"}}
	complete, reason, failedID := app.runCommandsEverywhere(
		[]*deviceSession{s1, s2}, map[string][]AutoCmd{"dev-1": cmds, "dev-2": cmds}, time.Now().Add(400*time.Millisecond))
	if complete {
		t.Fatal("板卡B 没收到数据，整体不应通过")
	}
	if !strings.Contains(reason, "板卡B") {
		t.Fatalf("失败原因应带设备名，实际 %q", reason)
	}
	if failedID != "dev-2" {
		t.Fatalf("failedID = %q，期望 dev-2", failedID)
	}
}

func TestRunCommandsEverywhereCancelsOtherDevices(t *testing.T) {
	app := &App{}
	app.task.setDeviceLogs(nil)

	s1, _ := newPipeSession(t, 0, "dev-1", "板卡A")
	s2, _ := newPipeSession(t, 1, "dev-2", "板卡B")

	// 两台设备共用同一份命令：RX NEVER 都收不到，400ms 同时到点；
	// 谁先返回是随机的，所以只断言“主因是一台真实设备、不是被取消”，
	// 以及另一台被及时取消。
	cmds := []AutoCmd{
		{Type: "RX", Text: "NEVER"},
		{Type: "TX", Text: "LONG", Number: 10},
	}
	start := time.Now()
	complete, reason, failedID := app.runCommandsEverywhere(
		[]*deviceSession{s1, s2}, map[string][]AutoCmd{"dev-1": cmds, "dev-2": cmds}, time.Now().Add(400*time.Millisecond))
	elapsed := time.Since(start)

	if complete {
		t.Fatal("应当失败")
	}
	if !strings.Contains(reason, "板卡A") && !strings.Contains(reason, "板卡B") {
		t.Fatalf("失败原因应带设备名，实际 %q", reason)
	}
	if failedID != "dev-1" && failedID != "dev-2" {
		t.Fatalf("failedID = %q，期望 dev-1 或 dev-2", failedID)
	}
	if strings.Contains(reason, "已取消") {
		t.Fatalf("主因不应是“被取消”，实际 %q", reason)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("另一台设备没有被及时取消，耗时 %v", elapsed)
	}
}

func TestFeedDeviceWritesPerDeviceLog(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "devA.log")

	eng := &taskEngine{}
	eng.rt.Running = true
	eng.setDeviceLogs(map[string]*deviceLogWriter{"dev-1": {path: path}})

	eng.feedDevice("dev-1", "boot ok\r\n")
	eng.feedDevice("dev-2", "should be ignored")
	w := eng.deviceLog("dev-1")
	w.seal("\n[任务总结] done\n")
	w.appendRaw("tail after seal")

	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读日志: %v", err)
	}
	got := string(body)
	if !strings.Contains(got, "boot ok") {
		t.Fatalf("日志缺少设备数据: %q", got)
	}
	if strings.Contains(got, "ignored") {
		t.Fatalf("未参与任务的设备不该写进来: %q", got)
	}
	if strings.Contains(got, "tail after seal") {
		t.Fatalf("封口之后的写入不该落盘: %q", got)
	}
	if !strings.HasSuffix(got, "[任务总结] done\n") {
		t.Fatalf("总结应在最后: %q", got)
	}
}

func TestSanitizeLogName(t *testing.T) {
	cases := map[string]string{
		"板卡 A":                "板卡_A",
		`a/b\c:d*e?f"g<h>i|j`: "a_b_c_d_e_f_g_h_i_j",
		"":                    "device",
		"  ..  ":              "device",
	}
	for in, want := range cases {
		if got := sanitizeLogName(in); got != want {
			t.Fatalf("sanitizeLogName(%q) = %q，期望 %q", in, got, want)
		}
	}
}
