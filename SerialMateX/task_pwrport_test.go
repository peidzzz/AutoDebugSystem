package main

import "testing"

// TestPowerPortConflictOnlyConnectedSerial 电源口冲突只看“已连接的串口设备”：
// SSH 设备、配置里存在但没连接的串口都不该拦住任务。
func TestPowerPortConflictOnlyConnectedSerial(t *testing.T) {
	serial := &deviceSession{cfg: DeviceConfig{Name: "板卡A", Kind: DeviceSerial, Port: "COM7"}}
	ssh := &deviceSession{cfg: DeviceConfig{Name: "Linux板", Kind: DeviceSSH, Host: "10.0.0.2"}}

	if name, conflict := powerPortConflict(serial, "com7"); !conflict || name != "板卡A" {
		t.Fatalf("串口 COM7 与电源口 com7 应冲突，得到 name=%q conflict=%v", name, conflict)
	}
	if name, conflict := powerPortConflict(serial, " COM7 "); !conflict || name != "板卡A" {
		t.Fatalf("端口名两端空格应忽略，得到 name=%q conflict=%v", name, conflict)
	}
	if _, conflict := powerPortConflict(serial, "COM5"); conflict {
		t.Fatal("不同串口不应冲突")
	}
	if _, conflict := powerPortConflict(ssh, "COM7"); conflict {
		t.Fatal("SSH 设备不占用 COM 口，不应冲突")
	}
	if _, conflict := powerPortConflict(nil, "COM7"); conflict {
		t.Fatal("nil 会话不应冲突")
	}
}