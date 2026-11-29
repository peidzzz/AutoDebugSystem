package main

import (
	"strings"
	"sync"
	"testing"
	"time"
)

// 命中标记既要写日志，也要推事件给界面：终端视图里它是一行带色的会话标记。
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
}