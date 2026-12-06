package main

import (
	"encoding/base64"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

// setupDeviceApp 准备一个带一台串口设备的 App；返回 App、设备 ID 与「设备另一端」的管道。
func setupDeviceApp(t *testing.T, cfg DeviceConfig) (*App, string, io.ReadWriteCloser) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("SERIALMATEX_DEVICES_DIR", dir)
	if cfg.ID == "" {
		cfg.ID = "dev-1"
	}
	if cfg.Name == "" {
		cfg.Name = "测试板"
	}
	if err := SaveDevices([]DeviceConfig{cfg}); err != nil {
		t.Fatalf("save devices: %v", err)
	}

	server, client := net.Pipe()
	oldOpen := openDeviceTransport
	openDeviceTransport = func(DeviceConfig) (io.ReadWriteCloser, error) {
		return server, nil
	}
	t.Cleanup(func() { openDeviceTransport = oldOpen; _ = client.Close() })

	app := &App{}
	app.syncDeviceSessions()
	return app, cfg.ID, client
}

// waitFor 轮询条件成立，避免对异步连接/读循环的时间假设。
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("等待超时: %s", what)
}

// 连接后设备输出要进入 8 MiB 缓冲，并能按 Base64 取回；发送走同一条通道。
func TestDeviceSessionConnectReceiveAndSend(t *testing.T) {
	app, id, peer := setupDeviceApp(t, DeviceConfig{Kind: DeviceSerial, Port: "COM_TEST"})

	if got := app.DeviceConnect(id); got != "Connecting" {
		t.Fatalf("DeviceConnect = %q", got)
	}
	waitFor(t, "设备连上", func() bool {
		infos := app.GetDevices()
		return len(infos) == 1 && infos[0].Connected
	})

	// 设备 → 上位机
	go func() { _, _ = peer.Write([]byte("boot ok\r\n")) }()
	waitFor(t, "收到设备数据", func() bool { return app.GetDeviceBuffer(id) != "" })

	raw, err := base64.StdEncoding.DecodeString(app.GetDeviceBuffer(id))
	if err != nil {
		t.Fatalf("解码缓冲: %v", err)
	}
	if string(raw) != "boot ok\r\n" {
		t.Fatalf("缓冲内容 = %q", raw)
	}
	if got := app.GetDevices()[0].BufferBytes; got != len(raw) {
		t.Fatalf("BufferBytes = %d, want %d", got, len(raw))
	}

	// 上位机 → 设备
	readDone := make(chan string, 1)
	go func() {
		buf := make([]byte, 64)
		n, _ := peer.Read(buf)
		readDone <- string(buf[:n])
	}()
	if got := app.DeviceSend(id, "AT+RST\r"); got != "Success" {
		t.Fatalf("DeviceSend = %q", got)
	}
	select {
	case got := <-readDone:
		if got != "AT+RST\r" {
			t.Fatalf("设备收到 %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("设备没收到发送的数据")
	}

	if !app.ClearDeviceBuffer(id) {
		t.Fatal("ClearDeviceBuffer 返回 false")
	}
	if got := app.GetDeviceBuffer(id); got != "" {
		t.Fatalf("清空后缓冲应为空，实际 %q", got)
	}
}

// 断开后：状态变为未连接，发送被拒绝，不会 panic。
func TestDeviceSessionDisconnect(t *testing.T) {
	app, id, _ := setupDeviceApp(t, DeviceConfig{Kind: DeviceSerial, Port: "COM_TEST"})
	app.DeviceConnect(id)
	waitFor(t, "设备连上", func() bool { return app.GetDevices()[0].Connected })

	if got := app.DeviceDisconnect(id); got != "Success" {
		t.Fatalf("DeviceDisconnect = %q", got)
	}
	waitFor(t, "设备断开", func() bool { return !app.GetDevices()[0].Connected })

	if got := app.DeviceSend(id, "x"); !strings.Contains(got, "未连接") {
		t.Fatalf("断开后发送应失败，实际 %q", got)
	}
}

// 选中设备与非法 ID 的返回值。
func TestDeviceSelectAndUnknownID(t *testing.T) {
	app, id, _ := setupDeviceApp(t, DeviceConfig{Kind: DeviceSerial, Port: "COM_TEST"})
	if got := app.DeviceSelect(id); got != "Success" {
		t.Fatalf("DeviceSelect = %q", got)
	}
	if got := app.GetSelectedDevice(); got != id {
		t.Fatalf("GetSelectedDevice = %q", got)
	}
	if got := app.DeviceSelect("dev-404"); !strings.Contains(got, "设备不存在") {
		t.Fatalf("非法 ID 应报错，实际 %q", got)
	}
	if got := app.DeviceConnect("dev-404"); !strings.Contains(got, "设备不存在") {
		t.Fatalf("未知设备连接应报错，实际 %q", got)
	}
}

// devices.ini 变化时：同 ID 会话保留、删除的设备被移除。
func TestSyncDeviceSessionsKeepsExisting(t *testing.T) {
	app, id, _ := setupDeviceApp(t, DeviceConfig{Kind: DeviceSerial, Port: "COM_TEST"})
	app.DeviceConnect(id)
	waitFor(t, "设备连上", func() bool { return app.GetDevices()[0].Connected })

	// 改名字但保留同一个 ID：会话不能丢
	cfg := app.GetDeviceConfigs()[0]
	cfg.Name = "改名了"
	if err := app.SaveDevices([]DeviceConfig{cfg}); err != nil {
		t.Fatalf("save: %v", err)
	}
	infos := app.GetDevices()
	if len(infos) != 1 || infos[0].Name != "改名了" {
		t.Fatalf("改名后设备列表不对: %+v", infos)
	}
	if !infos[0].Connected {
		t.Fatal("同 ID 设备改名不应断开连接")
	}
}
// 卡片第二行是地址，第三行是帧格式 / 登录密码。
func TestDeviceAddressShowsSerialBaud(t *testing.T) {
	if got := deviceAddress(DeviceConfig{Kind: DeviceSerial, Port: "COM7", BaudRate: 921600}); got != "COM7" {
		t.Fatalf("串口地址 = %q, want %q", got, "COM7")
	}
	if got := deviceAddress(DeviceConfig{Kind: DeviceSSH, User: "root", Host: "10.0.0.2", SSHPort: 22}); got != "root@10.0.0.2:22" {
		t.Fatalf("SSH 地址 = %q", got)
	}
	if got := deviceDetail(DeviceConfig{Kind: DeviceSerial, BaudRate: 115200, StopBits: 1, Parity: "N"}); got != "115200 · 停止位 1 · 校验 无" {
		t.Fatalf("串口详情 = %q", got)
	}
	if got := deviceDetail(DeviceConfig{Kind: DeviceSerial, BaudRate: 9600, StopBits: 2, Parity: "E"}); got != "9600 · 停止位 2 · 校验 偶" {
		t.Fatalf("串口详情 = %q", got)
	}
	if got := deviceDetail(DeviceConfig{Kind: DeviceSSH, Password: "secret"}); got != "密码 secret" {
		t.Fatalf("SSH 详情 = %q", got)
	}
}

// 串口被占用时要给出好懂的提示，而不是原生的 Access is denied。
func TestSerialPortBusyDetection(t *testing.T) {
	if !serialPortBusy(errors.New("Access is denied.")) {
		t.Fatal("应识别 Access is denied")
	}
	if !serialPortBusy(errors.New("打开 COM3 失败：拒绝访问。")) {
		t.Fatal("应识别 拒绝访问")
	}
	if serialPortBusy(errors.New("The system cannot find the file specified.")) {
		t.Fatal("文件不存在不应算被占用")
	}
	if serialPortBusy(nil) {
		t.Fatal("nil 不应算被占用")
	}
}
