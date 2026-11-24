package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 老文件没有使能命令相关键时：内容为空、HEX 缺省开、回车缺省关。
func TestPwrDevEnableDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pwr_dev.ini")
	content := "[Demo]\nName=Demo\nPort=COM3\nPWR-ON=0x01\nPWR-OFF=0x00\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	devices, err := parsePwrDevFile(path)
	if err != nil || len(devices) != 1 {
		t.Fatalf("parse: %v %+v", err, devices)
	}
	if devices[0].PowerEnable != "" || !devices[0].PowerEnableHex || devices[0].PowerEnableEnter {
		t.Fatalf("defaults wrong: %+v", devices[0])
	}
}

// 保存后再读回：使能命令的三件套必须原样往返。
func TestPwrDevEnableRoundTrip(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SERIALMATEX_PWRDEV_DIR", dir)
	app := &App{}
	devs := []PwrDevice{{
		Name: "Demo", Port: "COM3", PowerOn: "0x01", PowerOff: "0x00",
		PowerOnHex: true, PowerOffHex: true,
		PowerEnable: "0xAA", PowerEnableHex: true, PowerEnableEnter: false,
	}}
	if err := app.SavePwrDevices(devs); err != nil {
		t.Fatalf("save failed: %v", err)
	}
	path := filepath.Join(dir, "pwr_dev.ini")
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"PWR-ENABLE=0xAA", "PWR-ENABLE-HEX=1", "PWR-ENABLE-ENTER=0"} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("ini missing %q:\n%s", want, body)
		}
	}
	back, err := parsePwrDevFile(path)
	if err != nil || len(back) != 1 || back[0].PowerEnable != "0xAA" ||
		!back[0].PowerEnableHex || back[0].PowerEnableEnter {
		t.Fatalf("round trip wrong: %+v %v", back, err)
	}
}

// 中文键名也认，手写配置不用记英文。
func TestPwrDevEnableChineseKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pwr_dev.ini")
	content := "[Demo]\nName=Demo\nPort=COM3\n使能命令=0x55\n使能HEX=0\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	devices, err := parsePwrDevFile(path)
	if err != nil || len(devices) != 1 {
		t.Fatalf("parse: %v %+v", err, devices)
	}
	if devices[0].PowerEnable != "0x55" || devices[0].PowerEnableHex {
		t.Fatalf("chinese keys ignored: %+v", devices[0])
	}
}