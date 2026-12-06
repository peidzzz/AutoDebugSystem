package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestSavePwrDevicesRoundTrip 验证保存后再读回，指令与端口（含空格分隔的多个十六进制数）保持不变；
// 设备里的串口参数缺键时由解析层补缺省值，期望值同样过一遍 withDefaults。
func TestSavePwrDevicesRoundTrip(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SERIALMATEX_PWRDEV_DIR", dir)

	app := &App{}
	devices := []PwrDevice{
		{Name: "BoardA", Port: "COM7", PowerOn: "0x01 0x02 AA", PowerOff: "0x00 0x00"},
		{Name: "BoardB", Port: "COM11", PowerOn: "AA 01", PowerOff: "AA 00"},
	}
	if err := app.SavePwrDevices(devices); err != nil {
		t.Fatalf("save: %v", err)
	}

	got := app.GetPwrDevices()
	if len(got) != 2 {
		t.Fatalf("want 2, got %d: %+v", len(got), got)
	}
	if want := devices[0].withDefaults(); got[0] != want {
		t.Errorf("device0 mismatch:\n got %+v\nwant %+v", got[0], want)
	}
	if want := devices[1].withDefaults(); got[1] != want {
		t.Errorf("device1 mismatch:\n got %+v\nwant %+v", got[1], want)
	}

	// 文件里应当有可读的 PWR-ON 行
	raw, err := os.ReadFile(filepath.Join(dir, "pwr_dev.ini"))
	if err != nil {
		t.Fatal(err)
	}
	if !containsAll(string(raw), "[BoardA]", "Port=COM7", "PWR-ON=0x01 0x02 AA", "PWR-OFF=0x00 0x00") {
		t.Errorf("unexpected ini content:\n%s", raw)
	}
}

// TestSavePwrDevicesRejectsDuplicates 验证重名会被拒绝。
func TestSavePwrDevicesRejectsDuplicates(t *testing.T) {
	t.Setenv("SERIALMATEX_PWRDEV_DIR", t.TempDir())
	app := &App{}
	err := app.SavePwrDevices([]PwrDevice{
		{Name: "Same", Port: "COM1"},
		{Name: "Same", Port: "COM2"},
	})
	if err == nil {
		t.Fatal("expected duplicate name error")
	}
}

// TestTaskConfigDefaultsAndRoundTrip 验证默认值、保存与再次读取。
func TestTaskConfigDefaultsAndRoundTrip(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SERIALMATEX_TASKCFG_DIR", dir)

	app := &App{}
	cfg := app.GetTaskConfig()
	if cfg.WaitSeconds != defaultWaitSeconds || cfg.DelaySeconds != defaultDelaySeconds || cfg.RunCount != defaultRunCount {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
	if _, err := os.Stat(filepath.Join(dir, taskCfgFileName)); err != nil {
		t.Fatalf("task_config.ini not created: %v", err)
	}

	want := TaskConfig{SaveLog: true, SavePower: false, WaitSeconds: 12, DelaySeconds: 3, RunCount: 7}
	if err := app.SaveTaskConfig(want); err != nil {
		t.Fatalf("save: %v", err)
	}
	got := app.GetTaskConfig()
	if got != want {
		t.Fatalf("round trip mismatch:\n got %+v\nwant %+v", got, want)
	}
}

// TestTaskConfigClamps 验证越界值被收敛到合法区间。
func TestTaskConfigClamps(t *testing.T) {
	t.Setenv("SERIALMATEX_TASKCFG_DIR", t.TempDir())
	app := &App{}
	if err := app.SaveTaskConfig(TaskConfig{WaitSeconds: -5, DelaySeconds: 999999, RunCount: 0}); err != nil {
		t.Fatalf("save: %v", err)
	}
	got := app.GetTaskConfig()
	if got.WaitSeconds != 0 || got.DelaySeconds != maxTaskSeconds || got.RunCount != 1 {
		t.Fatalf("clamp mismatch: %+v", got)
	}
}

// TestTaskConfigShowNotesDefaultsClean 验证「标记 / 干净」的缺省是干净：
// 老配置里没有 ShowNotes 这一行时也必须读成 false，且保存后能原样读写。
func TestTaskConfigShowNotesDefaultsClean(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SERIALMATEX_TASKCFG_DIR", dir)

	// 老配置：没有 ShowNotes 键
	old := "[Task]\nCmdTest=1\nWaitSeconds=5\n"
	if err := os.WriteFile(filepath.Join(dir, taskCfgFileName), []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	app := &App{}
	if cfg := app.GetTaskConfig(); cfg.ShowNotes {
		t.Fatalf("老配置缺 ShowNotes 时应为干净（false），got %+v", cfg)
	}

	// 勾上标记后落盘，重新读取应为 true，且文件里有可读的 ShowNotes=1
	if err := app.SaveTaskConfig(TaskConfig{ShowNotes: true, WaitSeconds: 5, DelaySeconds: 1, RunCount: 1}); err != nil {
		t.Fatalf("save: %v", err)
	}
	if cfg := app.GetTaskConfig(); !cfg.ShowNotes {
		t.Fatalf("ShowNotes 应为 true，got %+v", cfg)
	}
	raw, err := os.ReadFile(filepath.Join(dir, taskCfgFileName))
	if err != nil {
		t.Fatal(err)
	}
	if !containsAll(string(raw), "ShowNotes=1") {
		t.Errorf("配置文件里缺少 ShowNotes=1:\n%s", raw)
	}

	// 再关掉，读回来必须是 false
	if err := app.SaveTaskConfig(TaskConfig{ShowNotes: false, WaitSeconds: 5, DelaySeconds: 1, RunCount: 1}); err != nil {
		t.Fatalf("save: %v", err)
	}
	if cfg := app.GetTaskConfig(); cfg.ShowNotes {
		t.Fatalf("关掉后应为 false，got %+v", cfg)
	}
}

func containsAll(text string, parts ...string) bool {
	for _, part := range parts {
		found := false
		for i := 0; i+len(part) <= len(text); i++ {
			if text[i:i+len(part)] == part {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}
