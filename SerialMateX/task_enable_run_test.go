package main

import (
	"strings"
	"testing"
	"time"
)

// 使能命令只发一次，且必须在第一次上电之前发出。
func TestTaskSendsEnableOnce(t *testing.T) {
	port := writeTaskFixtures(t,
		"[Task]\nSaveLog=1\nRunCount=2\nWaitSeconds=2\nInitialState=0\n",
		"TX AT 00\n",
		"[DemoBoard]\nName=DemoBoard\nPort=COM7\nPWR-ON=0x01\nPWR-OFF=0x00\nPWR-ENABLE=0xAA\nPWR-ENABLE-HEX=1\nPWR-ENABLE-ENTER=0\n",
	)
	taskSendHook = func(string) string { return "Sent" }
	defer func() { taskSendHook = nil }()

	app := &App{isConnected: true, connType: TypeSerial, serialPortName: "COM1"}
	if msg := app.StartTask(TaskRunOptions{DeviceName: "DemoBoard"}); msg != "" {
		t.Fatalf("StartTask: %s", msg)
	}
	waitTaskDone(t, app, 20*time.Second)

	writes := port.written()
	enables := 0
	for _, w := range writes {
		if len(w) == 1 && w[0] == 0xAA {
			enables++
		}
	}
	if enables != 1 {
		t.Fatalf("enable written %d times, want 1 (writes=%v)", enables, writes)
	}
	if len(writes) == 0 || len(writes[0]) != 1 || writes[0][0] != 0xAA {
		t.Fatalf("first write = %v, want enable before power-on", writes)
	}
	if log := readTaskLog(t); !strings.Contains(log, "已发送使能命令") {
		t.Fatalf("log missing enable line:\n%s", log)
	}
}

// 没配使能命令时不能凭空多发一次写入。
func TestTaskSkipsEnableWhenEmpty(t *testing.T) {
	port := writeTaskFixtures(t,
		"[Task]\nSaveLog=0\nRunCount=1\nWaitSeconds=2\nInitialState=0\n",
		"TX AT 00\n",
		"[DemoBoard]\nName=DemoBoard\nPort=COM7\nPWR-ON=0x01\nPWR-OFF=0x00\nPWR-ENABLE=\n",
	)
	taskSendHook = func(string) string { return "Sent" }
	defer func() { taskSendHook = nil }()

	app := &App{isConnected: true, connType: TypeSerial, serialPortName: "COM1"}
	if msg := app.StartTask(TaskRunOptions{DeviceName: "DemoBoard"}); msg != "" {
		t.Fatalf("StartTask: %s", msg)
	}
	waitTaskDone(t, app, 20*time.Second)

	if writes := port.written(); len(writes) == 0 || writes[0][0] != 0x01 {
		t.Fatalf("first write = %v, want power-on 0x01", writes)
	}
}