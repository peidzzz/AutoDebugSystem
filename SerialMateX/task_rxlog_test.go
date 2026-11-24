package main

import (
	"strings"
	"testing"
	"time"
)

// 接收判定命中时要在日志里留一行，说明是第几条命令、匹配的内容是什么。
func TestTaskLogRxMatchLine(t *testing.T) {
	writeTaskFixtures(t,
		"[Task]\nSaveLog=1\nRunCount=1\nWaitSeconds=4\nCmdTest=1\n",
		"RX OK\n",
		"[DemoBoard]\nName=DemoBoard\nPort=COM7\nPWR-ON=0x01\nPWR-OFF=0x00\n",
	)
	app := &App{isConnected: true, connType: TypeSerial, serialPortName: "COM1"}
	go func() {
		time.Sleep(400 * time.Millisecond)
		app.task.feed([]byte("OK\r\n"))
	}()
	if msg := app.StartTask(TaskRunOptions{DeviceName: "DemoBoard"}); msg != "" {
		t.Fatalf("StartTask: %s", msg)
	}
	waitTaskDone(t, app, 20*time.Second)
	log := readTaskLog(t)
	if !strings.Contains(log, "[RX 命中 ") || !strings.Contains(log, `命令 1（RX "OK"）`) {
		t.Fatalf("log missing RX match line:\n%s", log)
	}
}

// 没命中就不该有命中行，否则日志会误导人。
func TestTaskLogRxNoMatchLineWhenMissed(t *testing.T) {
	writeTaskFixtures(t,
		"[Task]\nSaveLog=1\nRunCount=1\nWaitSeconds=2\nCmdTest=1\n",
		"RX OK\n",
		"[DemoBoard]\nName=DemoBoard\nPort=COM7\nPWR-ON=0x01\nPWR-OFF=0x00\n",
	)
	app := &App{isConnected: true, connType: TypeSerial, serialPortName: "COM1"}
	if msg := app.StartTask(TaskRunOptions{DeviceName: "DemoBoard"}); msg != "" {
		t.Fatalf("StartTask: %s", msg)
	}
	waitTaskDone(t, app, 20*time.Second)
	if log := readTaskLog(t); strings.Contains(log, "[RX 命中 ") {
		t.Fatalf("unexpected RX match line:\n%s", log)
	}
}