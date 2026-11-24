package main

import (
	"strings"
	"testing"
)

// 使能命令写的是 ASCII 但 HEX 缺省为开时，必须在启动前就报错，
// 而不是开跑之后以「电源失败」中止。
func TestStartTaskRejectsBadEnableCmd(t *testing.T) {
	writeTaskFixtures(t,
		"[Task]\nSaveLog=0\nRunCount=1\nWaitSeconds=2\n",
		"TX AT\n",
		"[DemoBoard]\nName=DemoBoard\nPort=COM7\nPWR-ON=0x01\nPWR-OFF=0x00\nPWR-ENABLE=PWR ON\nPWR-ENABLE-HEX=1\n",
	)
	app := &App{isConnected: true, connType: TypeSerial, serialPortName: "COM1"}
	msg := app.StartTask(TaskRunOptions{DeviceName: "DemoBoard"})
	if !strings.Contains(msg, "使能命令无效") {
		t.Fatalf("StartTask() = %q, want 使能命令无效", msg)
	}
}