package main

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

// newMatchEngine 造一个只用于匹配测试的引擎：stopCh / vt 都就绪，不启动真实任务。
func newMatchEngine() *taskEngine {
	e := &taskEngine{}
	e.reset(defaultTaskConfig())
	e.rt.Running = true
	return e
}

func TestWaitForMatchAllUnordered(t *testing.T) {
	e := newMatchEngine()
	go func() {
		time.Sleep(60 * time.Millisecond)
		e.vt.Write([]byte("READY\r\n"))
		time.Sleep(60 * time.Millisecond)
		e.vt.Write([]byte("OK\r\n"))
	}()

	ok, missing := e.waitForMatchAll([]string{"OK", "READY"}, time.Now().Add(3*time.Second))
	if !ok {
		t.Fatalf("两段都出现过就该命中，missing=%v", missing)
	}
}

func TestWaitForMatchAllStickyBeyondWindow(t *testing.T) {
	e := newMatchEngine()
	go func() {
		// 第一段先出现，随后灌 2 万字符把它挤出 16K 的可见窗口
		e.vt.Write([]byte("Width x2\r\n"))
		time.Sleep(80 * time.Millisecond)
		e.vt.Write([]byte(strings.Repeat("x", 20000)))
		time.Sleep(80 * time.Millisecond)
		e.vt.Write([]byte("\r\nASPM L1\r\n"))
	}()

	ok, missing := e.waitForMatchAll([]string{"Width x2", "ASPM L1"}, time.Now().Add(4*time.Second))
	if !ok {
		t.Fatalf("第一段已被窗口挤掉，但它是出现过的，应当算命中：missing=%v", missing)
	}
}

func TestWaitForMatchAllReportsMissing(t *testing.T) {
	e := newMatchEngine()
	go func() {
		time.Sleep(50 * time.Millisecond)
		e.vt.Write([]byte("OK\r\n"))
	}()

	ok, missing := e.waitForMatchAll([]string{"OK", "READY"}, time.Now().Add(400*time.Millisecond))
	if ok {
		t.Fatal("READY 从未出现，不该命中")
	}
	if !reflect.DeepEqual(missing, []string{"READY"}) {
		t.Fatalf("missing = %v, 期望 [READY]", missing)
	}
}

func TestWaitForMatchAllStopReturnsFalse(t *testing.T) {
	e := newMatchEngine()
	go func() {
		time.Sleep(60 * time.Millisecond)
		e.closeStop()
	}()

	start := time.Now()
	ok, missing := e.waitForMatchAll([]string{"OK"}, time.Now().Add(5*time.Second))
	if ok || missing != nil {
		t.Fatalf("停止时应返回 false, nil，实际 ok=%v missing=%v", ok, missing)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("停止后应立刻返回")
	}
}

func TestTaskRxAndMatchesAcrossChunks(t *testing.T) {
	app := startRxFixture(t, "RX Width x2{AND}ASPM L1 0\n")
	go func() {
		time.Sleep(250 * time.Millisecond)
		app.task.feed([]byte("Width x2, ASPM"))
		time.Sleep(120 * time.Millisecond)
		app.task.feed([]byte(" L1, Exit Latency\r\n"))
	}()

	rt := waitTaskDone(t, app, 8*time.Second)
	if rt.NormalCount != 1 {
		t.Fatalf("两段先后出现应算命中: NormalCount=%d Message=%q", rt.NormalCount, rt.Message)
	}
	log := readTaskLog(t)
	if !strings.Contains(log, `RX 命中`) {
		t.Fatalf("命中后应有标记行:\n%s", log)
	}
}

func TestTaskRxAndTimeoutMentionsMissing(t *testing.T) {
	app := startRxFixture(t, "RX OK{AND}NEVER{AND}ALSO_NEVER 0\n")
	go func() {
		time.Sleep(250 * time.Millisecond)
		app.task.feed([]byte("OK\r\n"))
	}()

	rt := waitTaskDone(t, app, 10*time.Second)
	if rt.NormalCount != 0 {
		t.Fatalf("缺段不该算正常: NormalCount=%d", rt.NormalCount)
	}
	log := readTaskLog(t)
	if !strings.Contains(log, "缺少 2 段") {
		t.Fatalf("日志应报出缺 2 段:\n%s", log)
	}
	for _, want := range []string{"NEVER", "ALSO_NEVER"} {
		if !strings.Contains(log, want) {
			t.Fatalf("缺失段 %q 没写进日志:\n%s", want, log)
		}
	}
	if strings.Contains(log, `"OK"`) {
		t.Fatalf("已命中的段不该出现在缺失列表里:\n%s", log)
	}
	if !strings.Contains(log, "命令 1 未执行完：任务已停止") &&
		!strings.Contains(log, "缺少 2 段") {
		t.Fatalf("应走缺段文案:\n%s", log)
	}
}

func TestStartTaskRejectsAndInTx(t *testing.T) {
	writeTaskFixtures(t,
		"[Task]\nSaveLog=1\nAbnormalPause=0\nWaitSeconds=1\nDelaySeconds=0\nRunCount=1\n",
		"TX AT{AND}BT 0\n",
		"[Dev]\nName=Dev\nPort=COM9\nPWR-ON=0x01\nPWR-OFF=0x00\n")
	taskSendHook = func(string) string { return "Sent" }
	t.Cleanup(func() { taskSendHook = nil })

	app := &App{isConnected: true, connType: TypeSerial}
	res := app.StartTask(TaskRunOptions{DeviceName: "Dev"})
	if !strings.Contains(res, "{AND}") {
		t.Fatalf("TX 里的 {AND} 应被拦下，实际返回 %q", res)
	}
}