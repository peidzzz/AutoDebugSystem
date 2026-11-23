package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTaskCfgCmdTestDefaultsToTrue(t *testing.T) {
	// 老配置里没有 CmdTest 这一行时，行为必须与加开关之前完全一致（= 开）
	dir := t.TempDir()
	t.Setenv("SERIALMATEX_TASKCFG_DIR", dir)
	body := "[Task]\nRunCount=1\nAbnormalPause=0\n"
	if err := os.WriteFile(filepath.Join(dir, "task_config.ini"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if cfg := (&App{}).GetTaskConfig(); !cfg.CmdTest {
		t.Fatalf("缺省应为开: %+v", cfg)
	}
	if !defaultTaskConfig().CmdTest {
		t.Fatalf("defaultTaskConfig 里 CmdTest 应为 true")
	}
}

func TestTaskCfgCmdTestParsing(t *testing.T) {
	cases := []struct {
		name string
		body string
		want bool
	}{
		{"关-0", "[Task]\nCmdTest=0\n", false},
		{"关-false", "[Task]\nCmdTest=false\n", false},
		{"关-否", "[Task]\nCmdTest=否\n", false},
		{"开-1", "[Task]\nCmdTest=1\n", true},
		{"空值按开", "[Task]\nCmdTest=\n", true},
		{"乱写按开", "[Task]\nCmdTest=abc\n", true},
		{"别名 CmdTestEnable", "[Task]\nCmdTestEnable=0\n", false},
		{"中文键", "[Task]\n命令测试=0\n", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("SERIALMATEX_TASKCFG_DIR", dir)
			if err := os.WriteFile(filepath.Join(dir, "task_config.ini"), []byte(c.body), 0o644); err != nil {
				t.Fatal(err)
			}
			if got := (&App{}).GetTaskConfig().CmdTest; got != c.want {
				t.Fatalf("%s: CmdTest=%v，期望 %v", c.name, got, c.want)
			}
		})
	}
}

func TestSaveTaskConfigWritesCmdTest(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SERIALMATEX_TASKCFG_DIR", dir)
	app := &App{}
	in := TaskConfig{CmdTest: false, WaitSeconds: 5, DelaySeconds: 1, RunCount: 1}
	if err := app.SaveTaskConfig(in); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "task_config.ini"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "CmdTest=0") {
		t.Fatalf("保存后应写出 CmdTest=0:\n%s", raw)
	}
	if got := app.GetTaskConfig().CmdTest; got {
		t.Fatalf("往返丢了 CmdTest=false: %+v", got)
	}
	// 注释块里也要有这一行，方便用户手改
	if !strings.Contains(string(raw), "; CmdTest") {
		t.Fatalf("注释块缺 CmdTest 说明:\n%s", raw)
	}
}

func TestParseBoolValueDefaultTrue(t *testing.T) {
	for _, v := range []string{"0", "false", "FALSE", "no", "off", "否", "关", " 0 "} {
		if parseBoolValueDefaultTrue(v) {
			t.Fatalf("%q 应解析为 false", v)
		}
	}
	for _, v := range []string{"", "1", "true", "yes", "on", "是", "开", "abc"} {
		if !parseBoolValueDefaultTrue(v) {
			t.Fatalf("%q 应解析为 true", v)
		}
	}
}