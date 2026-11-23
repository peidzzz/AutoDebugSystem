# 命令测试开关与「供电设备」标签

## 1. 意图

用户 m04149 提两件事：

1. TASK 页的设备下拉标签「设备选择」改成「供电设备」——它选的是给被测设备供电的那台电源的控制口，叫"设备选择"容易被当成"要调试的设备"。
2. TASK 设置里「异常暂停」下面加一个「命令测试」开关：开（默认）=今天的行为（启动后按 AUTO CMD 发送/等待接收）；关 = 只做上下电与 PING，不碰 AUTO CMD 里的命令。PING 仍按自己的开关独立运行（有 IP 且开关打开就跑）。

用户已确认两点语义（ask_user_question）：

- **PING 保持独立开关**，命令测试关掉不影响 PING。
- **命令测试关掉后仍等满「运行时间」再掉电**，轮次形状为：上电 → 等满运行时间 → 掉电 → 间隔 → 下一轮。

## 2. 目标

- 标签文案与相关文档改为「供电设备」。
- `task_config.ini` 新增 `CmdTest`，界面新增第五个开关行。
- 命令测试关时：不发送任何 AUTO CMD 命令、不因命令未完成而判失败，仍按运行时间/间隔/次数跑完上下电与 PING。

## 3. 非目标

- 不改 PING 的执行条件与判定（丢包率 ≤50% 通过）。
- 不改 AUTO CMD 的编辑/导入/HEX/回车逻辑。
- 不改运行时间、间隔时间、运行次数的语义。
- 不改 SERIAL 页与电源口（双串口）逻辑。
- 命令测试关时不隐藏、不禁用 AUTO CMD 列表（用户可能想先编好再打开）。

## 4. 约束

- 老版本 `task_config.ini`（没有 `CmdTest` 键）读进来必须是「开」，行为与今天完全一致。
- 手改坏的值（`CmdTest=abc`）也按「开」处理：宁可照旧跑命令，不要因为拼错一个值就静默变成"只上下电"。
- 中文文件只能用 Edit/Write 工具改，禁止 PowerShell 文本改写（会双重编码）。

## 5. 配置

`TaskConfig` 增加：

```go
CmdTest bool `json:"cmdTest"` // 命令测试（开：跑 AUTO CMD；关：只上下电）
```

- `defaultTaskConfig()` 里 `CmdTest: true`。
- 键解析（`taskconfig.go` 的 `switch key`）新增：`case "CMDTEST", "CMDTESTENABLE", "命令测试":`，用**新**的 `parseBoolValueDefaultTrue(value)`：
  - `"0" "false" "no" "off" "否" "关"` → false；
  - 其余（含空串、`abc`、`1`、`true`、`是`、`开`）→ true。
- `taskCfgTemplate` 与 `SaveTaskConfig` 的注释块各加一行 `; CmdTest    = 命令测试 0/1`；`[Task]` 段在 `AbnormalPause=` 之后写 `CmdTest=`。

## 6. 任务执行

`SerialMateX/task.go`：

- 启动校验（现在的 `task.go:96`）改为：

```go
if cfg.CmdTest && len(cmds) == 0 && !cfg.PingEnable {
    return "AUTO CMD 里还没有命令"
}
```

  即命令测试关掉时允许空命令列表（只上下电 / 只 PING）。

- `runTask` 每轮（现在的 `task.go:636-654`）：

```go
deadline := time.Now().Add(time.Duration(cfg.WaitSeconds) * time.Second)
stopTick := t.startDeadlineTicker(deadline)
complete, failReason := true, ""
if cfg.CmdTest {
    complete, failReason = a.runCommands(cmds, deadline)
}
stopTick()
```

  倒计时与 `countdown(deadline, "running", "powerOff")` 不变（用户要求仍等满运行时间）。

- 统计：`stats.cmdEnabled = cfg.CmdTest`；`cmd` 相关计数与失败只在 `cfg.CmdTest && len(cmds) > 0` 时记。
  `taskStats` 增加 `cmdEnabled bool`，`formatTaskSummary` 里「命令执行」一行的优先级：
  `!cmdEnabled` → `* 命令执行：  未开启`；否则 `cmdsTotal == 0` → `* 命令执行：  未配置命令`；否则正常计数。

- PING 条件 `cfg.PingEnable && complete && !t.stopped()` 不变；命令测试关时 `complete` 恒 true，所以 PING 照跑。
- 异常暂停条件不变：命令测试关时只有 PING 失败能触发暂停。

## 7. 界面

- `App.vue:2360` `<label class="field-label">设备选择</label>` → `供电设备`；同步改注释（`App.vue:97/202/271/939/2357`）与 `README.md:78`、`SerialMateX/README.md:23`、`:34` 里的措辞。
- `TaskConfigModel` 加 `cmdTest: boolean`；`loadTaskConfig` 读 `cfg.cmdTest === undefined ? true : !!cfg.cmdTest`（缺字段按开）；`persistTaskConfig` 已整体提交 `taskConfig`，无需改动。
- `TaskFlagKey` 加 `'cmdTest'`，设置行插在「异常暂停」行之后（`.setting-row` + `.switch`，与相邻行完全同款，不新增样式）。
- 右栏 AUTO CMD 列表与「启动」按钮之间，命令测试关闭时显示一行提示（复用现有 10px 小字样式，新增 `.cmd-off-note`）：「命令测试已关闭，本轮只上下电」。开关打开时不渲染该元素。

## 8. 测试

Go（`SerialMateX`）：

| 测试 | 断言 |
| --- | --- |
| `TestTaskCfgCmdTestDefaultsToTrue` | ini 无该键 → `GetTaskConfig().CmdTest == true` |
| `TestTaskCfgCmdTestParsing` | `CmdTest=0` → false；`命令测试=1` → true；`CmdTest=abc` → true |
| `TestSaveTaskConfigWritesCmdTest` | 保存后文件里有且只有一行 `CmdTest=`，值与入参一致 |
| `TestTaskCmdTestOffSkipsCommands` | 两条命令 + `CmdTest=false` → `taskSendHook` 一次都没被调用、日志无 `[TX`、`NormalCount == RunCount` |
| `TestTaskCmdTestOffStillWaitsRuntime` | `WaitSeconds=2`、`CmdTest=false` → 只有一轮时总耗时 ≥1.5s（确实等过运行时间） |
| `TestTaskCmdTestOffPingStillRuns` | `CmdTest=false` + `PingEnable=true` → `pingRunHook` 被调用 `RunCount` 次，PING 失败仍按异常暂停/计数 |
| `TestStartTaskAllowsEmptyCmdsWhenCmdTestOff` | 空命令 + `CmdTest=false` + PING 关 → 不报「AUTO CMD 里还没有命令」 |
| `TestFormatTaskSummaryCmdTestOff` | 「命令执行」一行是 `未开启`，与 PING 的 `未开启` 并存 |

前端（CDP 探针 `.tools/probe-cmdtest.js`）：

- 设置行共 5 个开关，第 5 个标签为「命令测试」，默认显「开」。
- 点一下 → 后端 `SaveTaskConfig` 收到 `cmdTest: false`，右栏出现「命令测试已关闭，本轮只上下电」。
- 任务运行中该开关 `disabled=true`。
- 标签文案实测为「供电设备」。

## 9. 风险

- 用户在 ini 里手写 `CmdTest=0` 但忘了，下一轮发现命令不跑——由右栏提示行负责暴露。若仍然困惑，后续可在 TASK STATUS 里加一行显示「命令测试：关」。
- `parseBoolValueDefaultTrue` 与既有 `parseBoolValue` 语义不同（一个默认 false、一个默认 true），必须在函数注释里写明，避免后来的人误用。

## 10. 失败轮次明细里的命令条目

命令测试关闭时不会产生 `kind="cmd"` 的失败记录；总结的「失败轮次」只可能来自 `ping` 或 `power`。`cmdsTotal` 为 0 时该小节本就省略命令相关文字，无需额外处理。