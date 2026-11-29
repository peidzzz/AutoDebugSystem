package main

import (
	"strings"
	"sync"
	"testing"
	"time"
)

// 命中标记既要写日志，也要推事件给界面：终端视图里它是一行带色的会话标记。
// 断言两件事：事件里带整行文本、日志文件里也确实落了一行（noteHook 只是替换推送通道）。
func TestTaskEmitsNoteOnRxMatch(t *testing.T) {
	writeTaskFixtures(t,
		"[Task]\nSaveLog=1\nRunCount=1\nWaitSeconds=4\nCmdTest=1\n",
		"RX OK\n",
		"[DemoBoard]\nName=DemoBoard\nPort=COM7\nPWR-ON=0x01\nPWR-OFF=0x00\n",
	)
	var mu sync.Mutex
	var got []string
	noteHook = func(at, text string) {
		mu.Lock()
		got = append(got, text)
		mu.Unlock()
	}
	defer func() { noteHook = nil }()

	app := &App{isConnected: true, connType: TypeSerial, serialPortName: "COM1"}
	go func() {
		time.Sleep(400 * time.Millisecond)
		app.task.feed([]byte("OK\r\n"))
	}()
	if msg := app.StartTask(TaskRunOptions{DeviceName: "DemoBoard"}); msg != "" {
		t.Fatalf("StartTask: %s", msg)
	}
	waitTaskDone(t, app, 20*time.Second)

	mu.Lock()
	joined := strings.Join(got, "\n")
	mu.Unlock()
	if !strings.Contains(joined, "RX 命中") || !strings.Contains(joined, `命令 1（RX "OK"）`) {
		t.Fatalf("notes = %v", got)
	}
	waitLogContains(t, "RX 命中", 3*time.Second)
}

// 使能命令发出后同样要有标记行，否则终端上看不出任务做过什么。
func TestTaskEmitsNoteOnEnable(t *testing.T) {
	writeTaskFixtures(t,
		"[Task]\nSaveLog=1\nRunCount=1\nWaitSeconds=2\nCmdTest=0\n",
		"TX AT\n",
		"[DemoBoard]\nName=DemoBoard\nPort=COM7\nPWR-ON=0x01\nPWR-OFF=0x00\nPWR-ENABLE=0xAA\nPWR-ENABLE-HEX=1\n",
	)
	var mu sync.Mutex
	var got []string
	noteHook = func(at, text string) {
		mu.Lock()
		got = append(got, text)
		mu.Unlock()
	}
	defer func() { noteHook = nil }()

	app := &App{isConnected: true, connType: TypeSerial, serialPortName: "COM1"}
	if msg := app.StartTask(TaskRunOptions{DeviceName: "DemoBoard"}); msg != "" {
		t.Fatalf("StartTask: %s", msg)
	}
	waitTaskDone(t, app, 20*time.Second)

	mu.Lock()
	joined := strings.Join(got, "\n")
	mu.Unlock()
	if !strings.Contains(joined, "已发送使能命令") {
		t.Fatalf("notes = %v", got)
	}
	waitLogContains(t, "已发送使能命令", 3*time.Second)
}

// 没有装 noteHook 时走 a.emitTaskNote 分支（单元测试里 ctx 为 nil，应静默返回，不能 panic）。
func TestTaskNoteWithoutHookIsSilent(t *testing.T) {
	writeTaskFixtures(t,
		"[Task]\nSaveLog=1\nRunCount=1\nWaitSeconds=2\nCmdTest=0\n",
		"TX AT\n",
		"[DemoBoard]\nName=DemoBoard\nPort=COM7\nPWR-ON=0x01\nPWR-OFF=0x00\nPWR-ENABLE=0xAA\nPWR-ENABLE-HEX=1\n",
	)
	noteHook = nil
	app := &App{isConnected: true, connType: TypeSerial, serialPortName: "COM1"}
	if msg := app.StartTask(TaskRunOptions{DeviceName: "DemoBoard"}); msg != "" {
		t.Fatalf("StartTask: %s", msg)
	}
	rt := waitTaskDone(t, app, 20*time.Second)
	if rt.Running {
		t.Fatalf("task still running: %+v", rt)
	}
	waitLogContains(t, "已发送使能命令", 3*time.Second)
}

// 日志是异步刷的，标记行可能比 waitTaskDone 晚一点点落盘。
func waitLogContains(t *testing.T, want string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if strings.Contains(readTaskLog(t), want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("log does not contain %q:\n%s", want, readTaskLog(t))
		}
		time.Sleep(50 * time.Millisecond)
	}
}