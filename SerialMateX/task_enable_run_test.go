package main

import (
	"errors"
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

// 使能命令写不出去时必须直接中止：不发上电、不算正常轮，原因留在 Message 里。
func TestTaskEnableFailureAborts(t *testing.T) {
	port := writeTaskFixtures(t,
		"[Task]\nSaveLog=1\nRunCount=2\nWaitSeconds=2\nInitialState=0\nAbnormalPause=0\n",
		"TX AT 00\n",
		"[DemoBoard]\nName=DemoBoard\nPort=COM7\nPWR-ON=0x01\nPWR-OFF=0x00\nPWR-ENABLE=0xAA\nPWR-ENABLE-HEX=1\n",
	)
	taskSendHook = func(string) string { return "Sent" }
	defer func() { taskSendHook = nil }()
	pwrWriteHook = func([]byte) error { return errors.New("串口已拔出") }
	defer func() { pwrWriteHook = nil }()

	app := &App{isConnected: true, connType: TypeSerial, serialPortName: "COM1"}
	if msg := app.StartTask(TaskRunOptions{DeviceName: "DemoBoard"}); msg != "" {
		t.Fatalf("StartTask: %s", msg)
	}
	rt := waitTaskDone(t, app, 20*time.Second)

	if rt.NormalCount != 0 {
		t.Fatalf("使能失败不能算正常轮: normal=%d", rt.NormalCount)
	}
	if !strings.Contains(rt.Message, "使能失败") || !strings.Contains(rt.Message, "串口已拔出") {
		t.Fatalf("中止原因不对: %q", rt.Message)
	}
	writes := port.written()
	for _, w := range writes {
		if len(w) == 1 && w[0] == 0x01 {
			t.Fatalf("使能失败后不该再发上电: writes=%v", writes)
		}
	}
	log := readTaskLog(t)
	if !strings.Contains(log, "失败轮次") || !strings.Contains(log, "使能失败") {
		t.Fatalf("总结里要能看出使能失败:\n%s", log)
	}
	waitPwrClosed(t, port)
}