package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// withDevicesDir 把 devices.ini 指到临时目录，返回目录路径。
func withDevicesDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("SERIALMATEX_DEVICES_DIR", dir)
	return dir
}

// 保存再读取必须原样往返：串口设备与 SSH 设备各一台，缺省值自动补齐。
func TestDevicesSaveLoadRoundTrip(t *testing.T) {
	dir := withDevicesDir(t)
	in := []DeviceConfig{
		{Name: "主控板", Kind: DeviceSerial, Port: "COM5"},
		{Name: "Linux 网关", Kind: DeviceSSH, Host: "192.168.1.50", User: "root", Password: "s3cret"},
	}
	if err := SaveDevices(in); err != nil {
		t.Fatalf("save: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, devicesFileName)); err != nil {
		t.Fatalf("devices.ini 没有落盘: %v", err)
	}

	out, err := parseDevicesFile(filepath.Join(dir, devicesFileName))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(out) != 2 {
		t.Fatalf("want 2 devices, got %d: %+v", len(out), out)
	}

	a, b := out[0], out[1]
	if a.ID != "dev-1" || a.Name != "主控板" || a.Kind != DeviceSerial || a.Port != "COM5" {
		t.Errorf("串口设备不一致: %+v", a)
	}
	if a.BaudRate != defaultDeviceBaud || a.DataBits != 8 || a.StopBits != 1 || a.Parity != "None" {
		t.Errorf("串口缺省值没补齐: %+v", a)
	}
	if b.ID != "dev-2" || b.Name != "Linux 网关" || b.Kind != DeviceSSH || b.Host != "192.168.1.50" ||
		b.User != "root" || b.Password != "s3cret" || b.SSHPort != defaultDeviceSSHPort {
		t.Errorf("SSH 设备不一致: %+v", b)
	}
}

// 设备命令集字段要能落盘并读回；没配命令集的设备写回时不产生 CmdSet 行。
func TestDevicesCmdSetRoundTrip(t *testing.T) {
	dir := withDevicesDir(t)
	in := []DeviceConfig{
		{Name: "板卡A", Kind: DeviceSerial, Port: "COM5", CmdSet: "power"},
		{Name: "板卡B", Kind: DeviceSerial, Port: "COM6"},
	}
	if err := SaveDevices(in); err != nil {
		t.Fatalf("save: %v", err)
	}
	out, err := parseDevicesFile(filepath.Join(dir, devicesFileName))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(out) != 2 || out[0].CmdSet != "power" || out[1].CmdSet != "" {
		t.Fatalf("CmdSet 往返不一致: %+v", out)
	}
}

// 手写 ini 只写必要字段时，其余参数走缺省值；Kind 缺省是 serial。
func TestDevicesParseDefaults(t *testing.T) {
	dir := withDevicesDir(t)
	content := `; 手写配置
[dev-1]
Name=板卡 A
Port=COM7

[dev-2]
Name=Linux
Kind=SSH
Host=10.0.0.2
USER=pi
`
	path := filepath.Join(dir, devicesFileName)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := parseDevicesFile(path)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(out) != 2 {
		t.Fatalf("want 2, got %+v", out)
	}
	if out[0].Kind != DeviceSerial || out[0].BaudRate != defaultDeviceBaud || out[0].Port != "COM7" {
		t.Errorf("dev-1 缺省值不对: %+v", out[0])
	}
	if out[1].Kind != DeviceSSH || out[1].Host != "10.0.0.2" || out[1].User != "pi" || out[1].SSHPort != 22 {
		t.Errorf("dev-2 解析不对: %+v", out[1])
	}
}

// ID 分配：空列表从 dev-1 开始，已有 dev-3 时跳号取最大值 +1，非法 ID 忽略。
func TestNextDeviceID(t *testing.T) {
	cases := []struct {
		in   []DeviceConfig
		want string
	}{
		{nil, "dev-1"},
		{[]DeviceConfig{{ID: "dev-1"}}, "dev-2"},
		{[]DeviceConfig{{ID: "dev-1"}, {ID: "dev-3"}}, "dev-4"},
		{[]DeviceConfig{{ID: "board/a"}, {ID: "dev-x"}}, "dev-1"},
	}
	for _, c := range cases {
		if got := NextDeviceID(c.in); got != c.want {
			t.Errorf("NextDeviceID(%+v) = %s, want %s", c.in, got, c.want)
		}
	}
}

// 保存前的校验：名称、ID、串口端口、SSH 主机与用户都必须合法。
func TestSaveDevicesValidation(t *testing.T) {
	withDevicesDir(t)
	cases := []struct {
		name    string
		devices []DeviceConfig
		wantErr string
	}{
		{"空名称", []DeviceConfig{{Kind: DeviceSerial, Port: "COM1"}}, "设备名称不能为空"},
		{"重名", []DeviceConfig{{Name: "A", Port: "COM1"}, {Name: "A", Port: "COM2"}}, "设备名称重复"},
		{"串口缺端口", []DeviceConfig{{Name: "A", Kind: DeviceSerial}}, "缺少 COM 端口"},
		{"SSH 缺主机", []DeviceConfig{{Name: "A", Kind: DeviceSSH, User: "root"}}, "缺少 IP"},
		{"SSH 缺用户", []DeviceConfig{{Name: "A", Kind: DeviceSSH, Host: "h"}}, "缺少用户名"},
		{"ID 重复", []DeviceConfig{{ID: "dev-1", Name: "A", Port: "COM1"}, {ID: "dev-1", Name: "B", Port: "COM2"}}, "设备 ID 重复"},
	}
	for _, c := range cases {
		err := SaveDevices(c.devices)
		if err == nil || !strings.Contains(err.Error(), c.wantErr) {
			t.Errorf("%s: err = %v, want contains %q", c.name, err, c.wantErr)
		}
	}
}

// 自动生成的模板必须可解析（全是注释，解析结果应为空列表）。
func TestDevicesTemplateIsParsable(t *testing.T) {
	dir := withDevicesDir(t)
	ensureDevicesFile()
	out, err := parseDevicesFile(filepath.Join(dir, devicesFileName))
	if err != nil {
		t.Fatalf("template parse: %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("模板不该解析出设备: %+v", out)
	}
}
