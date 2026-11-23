package main

import (
	"context"
	"strings"
	"testing"
	"time"
)

// startCmdTestTask 是「命令测试」相关用例的公共前置：
// 假电源口（writeTaskFixtures 内部安装）、TX 恒成功、可选注入 pingRunHook。
func startCmdTestTask(t *testing.T, cfg, cmds string, hook func(ctx context.Context, ip string) (int, error)) *App {
	t.Helper()
	writeTaskFixtures(t, cfg, cmds, "[Dev]\nName=Dev\nPort=COM9\nPWR-ON=0x01\nPWR-OFF=0x00\n")
	taskSendHook = func(string) string { return "Sent" }
	pingRunHook = hook
	t.Cleanup(func() {
		taskSendHook = nil
		pingRunHook = nil
	})

	app := &App{isConnected: true, connType: TypeSerial}
	if res := app.StartTask(TaskRunOptions{DeviceName: "Dev"}); res != "" {
		t.Fatalf("启动失败: %s", res)
	}
	return app
}

func TestTaskCmdTestOffSkipsCommands(t *testing.T) {
	sent := 0
	app := startCmdTestTask(t,
		"[Task]\nSaveLog=1\nCmdTest=0\nAbnormalPause=0\nWaitSeconds=1\nDelaySeconds=0\nRunCount=2\n",
		"TX AT 0\n",
		nil)
	// 覆盖 startCmdTestTask 装的 hook：这里要数命令有没有被发出去
	taskSendHook = func(string) string { sent++; return "Sent" }

	rt := waitTaskDone(t, app, 10*time.Second)
	if sent != 0 {
		t.Fatalf("命令测试关闭后不该发送任何命令，实际发了 %d 条", sent)
	}
	if rt.NormalCount != 2 || rt.Round != 2 {
		t.Fatalf("只上下电的轮次应都算正常: %+v", rt)
	}
	log := readTaskLog(t)
	if strings.Contains(log, "[CMD ") {
		t.Fatalf("命令测试关闭时不该留下 [CMD] 行:\n%s", log)
	}
	if !strings.Contains(log, "* 命令执行：  未开启") {
		t.Fatalf("总结里命令一行应为「未开启」:\n%s", log)
	}
}

func TestTaskCmdTestOffStillWaitsRuntime(t *testing.T) {
	app := startCmdTestTask(t,
		"[Task]\nSaveLog=0\nCmdTest=0\nAbnormalPause=0\nWaitSeconds=2\nDelaySeconds=0\nRunCount=1\n",
		"TX AT 0\n",
		nil)

	start := time.Now()
	waitTaskDone(t, app, 10*time.Second)
	if elapsed := time.Since(start); elapsed < 1800*time.Millisecond {
		t.Fatalf("命令测试关闭也要等满运行时间，实际只用了 %v", elapsed)
	}
}

func TestTaskCmdTestOffPingStillRuns(t *testing.T) {
	pings := 0
	app := startCmdTestTask(t,
		"[Task]\nSaveLog=1\nCmdTest=0\nAbnormalPause=1\nWaitSeconds=1\nDelaySeconds=0\nRunCount=3\nPingEnable=1\nPingIP=192.168.1.10\n",
		"TX AT 0\n",
		func(ctx context.Context, ip string) (int, error) { pings++; return 1, nil }) // 1/4 回包 → 丢包 75% → 不通过

	rt := waitTaskPaused(t, app, 10*time.Second)
	if pings == 0 {
		t.Fatalf("命令测试关闭不影响 PING，应该已经 ping 过")
	}
	if rt.PausedReason != "ping" {
		t.Fatalf("PausedReason = %q, want ping（命令测试关闭时只剩 PING 能让它暂停）", rt.PausedReason)
	}
	if res := app.EndTask(); res != "" {
		t.Fatalf("EndTask: %s", res)
	}
	waitTaskDone(t, app, 5*time.Second)
}

func TestStartTaskValidationWithCmdTest(t *testing.T) {
	cases := []struct {
		name string
		cfg  string
		want string
	}{
		{
			name: "空命令+命令测试关+无PING 应拒绝",
			cfg:  "[Task]\nCmdTest=0\nPingEnable=0\nWaitSeconds=1\nDelaySeconds=0\nRunCount=1\n",
			want: "AUTO CMD 里还没有命令",
		},
		{
			name: "空命令+命令测试关+PING开 应放行",
			cfg:  "[Task]\nCmdTest=0\nPingEnable=1\nPingIP=192.168.1.10\nWaitSeconds=1\nDelaySeconds=0\nRunCount=1\n",
			want: "",
		},
		{
			name: "空命令+命令测试开 应拒绝",
			cfg:  "[Task]\nCmdTest=1\nPingEnable=0\nWaitSeconds=1\nDelaySeconds=0\nRunCount=1\n",
			want: "AUTO CMD 里还没有命令",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			writeTaskFixtures(t, c.cfg, "", "[Dev]\nName=Dev\nPort=COM9\nPWR-ON=0x01\nPWR-OFF=0x00\n")
			taskSendHook = func(string) string { return "Sent" }
			pingRunHook = func(ctx context.Context, ip string) (int, error) { return 4, nil }
			t.Cleanup(func() {
				taskSendHook = nil
				pingRunHook = nil
			})
			app := &App{isConnected: true, connType: TypeSerial}
			got := app.StartTask(TaskRunOptions{DeviceName: "Dev"})
			if got != c.want {
				t.Fatalf("StartTask = %q, want %q", got, c.want)
			}
			if got == "" {
				if res := app.StopTask(); res != "" {
					t.Fatalf("StopTask: %s", res)
				}
				waitTaskDone(t, app, 5*time.Second)
			}
		})
	}
}

func TestFormatTaskSummaryCmdTestOff(t *testing.T) {
	s := &taskStats{cmdEnabled: false, roundsTotal: 2, roundsNormal: 2}
	out := formatTaskSummary(s, "任务完成", time.Date(2026, 11, 22, 10, 0, 0, 0, time.Local))
	if !strings.Contains(out, "* 命令执行：  未开启") {
		t.Fatalf("命令测试关闭时命令一行应为「未开启」:\n%s", out)
	}
	if !strings.Contains(out, "* PING 检测： 未开启") {
		t.Fatalf("PING 未开启也应标注:\n%s", out)
	}
	if strings.Contains(out, "* 失败轮次") {
		t.Fatalf("全正常时不该有失败小节:\n%s", out)
	}
}