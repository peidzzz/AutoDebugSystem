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

// instantReply 是一台“零延时立刻应答”的假设备：Write 收到 TX 的同时就把应答
// 喂进判定上下文——应答严格先于 RX 步骤开始到达，正是线上丢判定的时序。
type instantReply struct{ s *deviceSession }

func (w instantReply) Write(p []byte) (int, error) {
	w.s.rx.feed([]byte("OK\r\n"))
	return len(p), nil
}
func (w instantReply) Read(p []byte) (int, error) { return 0, io.EOF }
func (w instantReply) Close() error               { return nil }

// 回归：TX 无延时、设备立刻回复时，RX 必须命中。
// 旧实现在 RX 步骤开始处 clear()，会把先于 RX 到达的应答清掉，
// 表现为 RX MONITOR 看得到数据、判定却超时。
func TestRunCommandsRxKeepsImmediateResponse(t *testing.T) {
	app := &App{}
	app.task.setDeviceLogs(nil)

	s := &deviceSession{
		cfg:       DeviceConfig{ID: "dev-1", Name: "快应答", Kind: DeviceSerial, Port: "COMX"},
		connected: true,
		ring:      newRxRing(1024),
		rx:        &rxChan{},
	}
	s.rwc = instantReply{s: s}

	cmds := []AutoCmd{
		{Type: "TX", Text: "AT", Enter: true}, // Number=0：无延时
		{Type: "RX", Text: "OK"},
	}
	complete, reason := app.runCommandsOn(s, cmds, time.Now().Add(2*time.Second), context.Background())
	if !complete {
		t.Fatalf("零延时快应答应命中，实际 %q", reason)
	}
}

// 回归：TX 带延时、应答在延时期间到达（一次性输出，不会重复），RX 也必须命中。
func TestRunCommandsRxKeepsResponseArrivedDuringDelay(t *testing.T) {
	app := &App{}
	app.task.setDeviceLogs(nil)
	s, _ := newPipeSession(t, 0, "dev-1", "板卡A")

	go func() {
		time.Sleep(200 * time.Millisecond) // 落在 TX 的 1s 延时里
		s.rx.feed([]byte("BOOT DONE\n"))
	}()

	cmds := []AutoCmd{
		{Type: "TX", Text: "reboot", Enter: true, Number: 1},
		{Type: "RX", Text: "BOOT DONE"},
	}
	complete, reason := app.runCommandsOn(s, cmds, time.Now().Add(4*time.Second), context.Background())
	if !complete {
		t.Fatalf("延时期间到达的一次性应答应命中，实际 %q", reason)
	}
}

// 语义保持：没有前置 TX 的 RX 仍只认“开始等待之后”的数据，旧数据不会立刻命中。
func TestRunCommandsRxWithoutTxStillClearsStale(t *testing.T) {
	app := &App{}
	app.task.setDeviceLogs(nil)
	s, _ := newPipeSession(t, 0, "dev-1", "板卡A")

	s.rx.feed([]byte("STALE\n")) // 上一轮留下的旧数据
	cmds := []AutoCmd{{Type: "RX", Text: "STALE"}}
	complete, _ := app.runCommandsOn(s, cmds, time.Now().Add(300*time.Millisecond), context.Background())
	if complete {
		t.Fatal("无前置 TX 时，旧数据不应让 RX 立刻命中")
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

// 多设备并行时，每台设备各记自己的命令进度：慢卡卡在第 1 条的等待里，
// 快卡已经往后跑。旧实现只有一个全局 CmdIndex，最后写入的设备会把别人的进度盖掉。
func TestRunCommandsEverywhereKeepsPerDeviceProgress(t *testing.T) {
	app := &App{}
	app.task.setDeviceLogs(nil)
	app.task.reset(TaskConfig{RunCount: 1})

	slow, _ := newPipeSession(t, 0, "dev-slow", "慢卡")
	fast, _ := newPipeSession(t, 1, "dev-fast", "快卡")

	// 慢卡：第 1 条 TX 之后停 5 秒，期间一直停在命令 1
	cmdsSlow := []AutoCmd{{Type: "TX", Text: "A1", Enter: true, Number: 5}}
	// 快卡：6 条各停 1 秒，进度会一路往后走
	cmdsFast := []AutoCmd{
		{Type: "TX", Text: "B1", Enter: true, Number: 1},
		{Type: "TX", Text: "B2", Enter: true, Number: 1},
		{Type: "TX", Text: "B3", Enter: true, Number: 1},
		{Type: "TX", Text: "B4", Enter: true, Number: 1},
		{Type: "TX", Text: "B5", Enter: true, Number: 1},
		{Type: "TX", Text: "B6", Enter: true, Number: 1},
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		app.runCommandsEverywhere(
			[]*deviceSession{slow, fast},
			map[string][]AutoCmd{"dev-slow": cmdsSlow, "dev-fast": cmdsFast},
			time.Now().Add(12*time.Second),
		)
	}()

	deadline := time.Now().Add(3 * time.Second)
	for {
		rt := app.GetTaskRuntime()
		slowP, okSlow := rt.DeviceProgress["dev-slow"]
		fastP, okFast := rt.DeviceProgress["dev-fast"]
		if okSlow && okFast && slowP.CmdIndex == 0 && fastP.CmdIndex >= 2 && fastP.CmdIndex != slowP.CmdIndex {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("没看到两台设备各自的进度: %+v", rt.DeviceProgress)
		}
		time.Sleep(20 * time.Millisecond)
	}
	<-done
}

// 快照里的 DeviceProgress 必须是副本：任务继续写，不会影响已经拿到的快照。
func TestGetTaskRuntimeCopiesDeviceProgress(t *testing.T) {
	app := &App{}
	app.task.reset(TaskConfig{RunCount: 1})
	app.task.setCmd("dev-1", func(p *DeviceProgress) { p.CmdIndex = 3; p.CmdPhase = "exec" })

	rt := app.GetTaskRuntime()
	app.task.setCmd("dev-1", func(p *DeviceProgress) { p.CmdIndex = 5 })

	if got := rt.DeviceProgress["dev-1"].CmdIndex; got != 3 {
		t.Fatalf("快照被后续写入改动：期望 3，实际 %d", got)
	}
}

// replyWriter 在收到 TX 的同一刻把固定应答喂进判定缓冲（零延时立刻回复）。
type replyWriter struct {
	s    *deviceSession
	text string
}

func (w replyWriter) Write(p []byte) (int, error) {
	if w.text != "" {
		w.s.rx.feed([]byte(w.text))
	}
	return len(p), nil
}
func (w replyWriter) Read(p []byte) (int, error) { return 0, io.EOF }
func (w replyWriter) Close() error               { return nil }

// RX 超时的失败原因要能区分「这段时间根本没收到数据」和「收到了数据但不是期望的内容」，
// 并在日志里留下实际收到的内容——否则 RX MONITOR 里明明有输出会让人以为又丢了判定。
func TestRunCommandsRxMissDiagnostics(t *testing.T) {
	const reply = "Command List:\r\nled     CMD   --------  set LED blink frequency\r\nbootinfo CMD --------\r\nletter:/$ "
	cases := []struct {
		name     string
		reply    string
		wantHint string
		notWant  string
	}{
		{name: "有数据但不含期望文本", reply: "Command List:\r\nbootinfo CMD --------\r\nletter:/$ ",
			wantHint: "已收到", notWant: "没有收到任何数据"},
		{name: "完全没有数据", reply: "",
			wantHint: "判定缓冲为空", notWant: "已收到"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			logPath := filepath.Join(dir, "dev.log")
			app := &App{}
			app.task.setDeviceLogs(map[string]*deviceLogWriter{"dev-1": {path: logPath}})

			s := &deviceSession{
				cfg:       DeviceConfig{ID: "dev-1", Name: "板卡A", Kind: DeviceSerial, Port: "COMX"},
				connected: true,
				ring:      newRxRing(1024),
				rx:        &rxChan{},
			}
			s.rwc = replyWriter{s: s, text: tc.reply}

			cmds := []AutoCmd{
				{Type: "TX", Text: "help", Enter: true}, // 无延时，设备立刻回
				{Type: "RX", Text: "set LED blink frequency"},
			}
			complete, reason := app.runCommandsOn(s, cmds, time.Now().Add(300*time.Millisecond), context.Background())
			if complete {
				t.Fatal("收到的数据不含期望文本，不该判定成功")
			}
			if !strings.Contains(reason, "没收到匹配数据") || !strings.Contains(reason, tc.wantHint) {
				t.Fatalf("失败原因应说明判定缓冲的实际情况，实际 %q", reason)
			}
			if strings.Contains(reason, tc.notWant) {
				t.Fatalf("失败原因不该出现 %q，实际 %q", tc.notWant, reason)
			}

			body, err := os.ReadFile(logPath)
			if err != nil {
				t.Fatalf("读日志: %v", err)
			}
			got := string(body)
			if !strings.Contains(got, "[RX 未命中 ") {
				t.Fatalf("日志缺少 [RX 未命中] 行:\n%s", got)
			}
			if tc.reply == "" {
				if !strings.Contains(got, "判定缓冲为空，这段时间没有收到任何数据") {
					t.Fatalf("日志应说明判定缓冲为空:\n%s", got)
				}
			} else {
				for _, want := range []string{"已收到", "bootinfo", "实际内容", "未包含全部期望文本"} {
					if !strings.Contains(got, want) {
						t.Fatalf("未命中日志缺少 %q:\n%s", want, got)
					}
				}
			}
		})
	}

	// 多段期望缺段时同样带上判定缓冲提示。
	app := &App{}
	app.task.setDeviceLogs(nil)
	s := &deviceSession{
		cfg:       DeviceConfig{ID: "dev-1", Name: "板卡A", Kind: DeviceSerial, Port: "COMX"},
		connected: true,
		ring:      newRxRing(1024),
		rx:        &rxChan{},
	}
	s.rwc = replyWriter{s: s, text: reply}
	cmds := []AutoCmd{
		{Type: "TX", Text: "help", Enter: true},
		{Type: "RX", Text: "set LED blink frequency{AND}NEVER_THERE"},
	}
	complete, reason := app.runCommandsOn(s, cmds, time.Now().Add(300*time.Millisecond), context.Background())
	if complete {
		t.Fatal("缺一段不该判定成功")
	}
	if !strings.Contains(reason, "缺少 1 段") || !strings.Contains(reason, "已收到") {
		t.Fatalf("缺段原因应带判定缓冲提示，实际 %q", reason)
	}
}

// rxPreview：换行压成 ⏎、控制字符变 �、超长时保留首尾。
func TestRxPreview(t *testing.T) {
	if got := rxPreview("a\r\nb\tc\x01", 0); got != "a⏎b c�" {
		t.Fatalf("rxPreview = %q", got)
	}
	long := strings.Repeat("0123456789", 100)
	got := rxPreview(long, 240)
	if !strings.HasPrefix(got, "…0123456789") || !strings.HasSuffix(got, "0123456789…") {
		t.Fatalf("超长预览应保留首尾: %q", got)
	}
	if !strings.Contains(got, " … ") {
		t.Fatalf("超长预览中部应省略: %q", got)
	}
	parts := strings.Split(got, " … ")
	if len(parts) != 2 {
		t.Fatalf("超长预览应只有一处省略: %q", got)
	}
	head := strings.TrimPrefix(parts[0], "…")
	tail := strings.TrimSuffix(parts[1], "…")
	if n := len([]rune(head + tail)); n != 240 {
		t.Fatalf("超长预览应保留 max=240 个内容字符，实际 %d", n)
	}
}
