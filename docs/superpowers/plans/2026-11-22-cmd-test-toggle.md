# 命令测试开关与「供电设备」标签

## Goal

给任务加一个「命令测试」开关：关掉后任务只做上下电，不再发送/等待 AUTO CMD 里的命令；同时把设备选择栏的标题从「设备选择」改成「供电设备」。

## Architecture

`TaskConfig` 新增 `CmdTest` 字段（ini 键 `CmdTest`，缺省 **开**）。关闭时 `runTask` 跳过 `runCommands`，但仍等满「运行时间」、照常掉电与间隔倒计时；PING 与统计逻辑保持不变（命令相关统计不记，总结里这一行写「未开启」）。前端在 TASK SETTINGS 的「异常暂停」下面加一行开关，右栏 AUTO CMD 关闭时显示提示行。

## Tech Stack

Go 1.x（Wails v2 后端）、Vue 3 + TypeScript + Vite（前端）、Tailwind 4（`src/style.css`）。

## Spec

`docs/superpowers/specs/2026-11-22-cmd-test-toggle-design.md`

**For agentic workers:** 每个 Task 都是「先写失败测试 → 跑红 → 实现 → 跑绿 → 提交」。仓库里的中文文件只能用 Edit/Write 工具改，禁止用 PowerShell 的 `Get-Content` / `Set-Content` 改写（会把中文二次编码并加 BOM）。

## Global Constraints

- 老配置文件不写 `CmdTest` 时必须表现为「开」，与当前行为完全一致。
- 「命令测试」与「PING 检测」是两个独立开关，互不控制：PING 只看 `PingEnable` + 地址合法。
- 命令测试关闭时不允许把「空命令列表」当成错误拦下（`StartTask` 的校验只在开启命令测试时才要求有命令）。
- 总结块里命令测试关闭时写 `* 命令执行：  未开启`；开启但命令列表为空时写 `* 命令执行：  未配置命令`。
- 界面文案用中文，标签固定为「供电设备」与「命令测试」。
- 前端构建必须带 `$env:TEMP=$env:TMP="<repo>\.tools\tmp"`，否则 esbuild 报 `Access is denied`。

## Review Focus

- `parseBoolValueDefaultTrue` 与既有 `parseBoolValue` 的默认值语义相反，两处都有测试覆盖。
- 命令测试关闭 + PING 开启的轮次：`complete` 恒为 true，PING 失败仍能触发异常暂停。
- 命令测试关闭 + 异常暂停开启：没有命令可失败，异常暂停不应被误触发。
- 空命令列表 + 命令测试关闭 + PING 关闭：`StartTask` 直接拒绝（没有任何可做的事）。
- 老 ini（无 `CmdTest` 行）读出来必须是 true，且 `SaveTaskConfig` 之后该行被补上。
- 前端开关在任务运行中必须禁用。

## File Structure

- `SerialMateX/taskconfig.go` — 新增字段、键别名、模板与保存逻辑。
- `SerialMateX/taskconfig_cmdtest_test.go` — 新增测试（不动既有测试文件）。
- `SerialMateX/task.go` — 启动校验、轮次循环、统计开关。
- `SerialMateX/taskstats.go` — `cmdEnabled` 与总结行。
- `SerialMateX/task_cmdtest_test.go` — 新增测试。
- `SerialMateX/task_summary_test.go` — 追加命令测试关闭的总结断言。
- `SerialMateX/frontend/src/App.vue` — 标签改名、模型字段、设置行、右栏提示行。
- `.tools/probe-cmdtest.js` — 新增前端探针。

---

## Task 1: 配置层

**Files:** `SerialMateX/taskconfig.go`, `SerialMateX/taskconfig_cmdtest_test.go`

**Interfaces:**
- `TaskConfig` 新增 `CmdTest bool \`json:"cmdTest"\``
- `func parseBoolValueDefaultTrue(value string) bool`：`"0" "false" "no" "off" "否" "关"` → false，其它（含空串）→ true

- [ ] 写失败测试 `TestTaskCfgCmdTestDefaultsToTrue`（老 ini 无该键 → true）、`TestTaskCfgCmdTestParsing`（`CmdTest=0` → false，`CmdTest=abc`/缺值 → true，别名 `CmdTestEnable`/`命令测试` 也认）、`TestSaveTaskConfigWritesCmdTest`（保存后文件里出现 `CmdTest=0`，再读回来是 false）
- [ ] 跑 `powershell -NoProfile -ExecutionPolicy Bypass -File .tools\gotest.ps1 -Filter TestTaskCfgCmdTest -Run tests` 确认编译失败
- [ ] 实现：字段 + `defaultTaskConfig()` 里 `CmdTest: true`、键 `CMDTEST|CMDTESTENABLE|命令测试`、模板与保存注释块各加 `; CmdTest    = 命令测试 0/1`、`[Task]` 段在 `AbnormalPause=` 之后写 `CmdTest=`
- [ ] 跑 `-Filter TestTaskCfgCmdTest` 转绿，再跑 `-Filter TestSaveTaskConfig` 确认没破坏既有期望
- [ ] 提交 `feat(task): task_config.ini 支持命令测试开关`

## Task 2: 任务循环与统计

**Files:** `SerialMateX/task.go`, `SerialMateX/taskstats.go`, `SerialMateX/task_cmdtest_test.go`, `SerialMateX/task_summary_test.go`

**Interfaces:**
- `taskStats` 新增 `cmdEnabled bool`
- `runTask` 每轮：`complete, failReason := true, ""`，`if cfg.CmdTest { complete, failReason = a.runCommands(cmds, deadline) }`

- [ ] 写失败测试 `TestTaskCmdTestOffSkipsCommands`（命令测试关 → `taskSendHook` 一次都没被调用，`NormalCount == RunCount`）、`TestTaskCmdTestOffStillWaitsRuntime`（`WaitSeconds=2` 时整轮耗时不小于 2 秒）、`TestTaskCmdTestOffPingStillRuns`（命令测试关 + PING 开 → ping hook 被调用，丢包触发暂停且 `PausedReason == "ping"`）、`TestStartTaskAllowsEmptyCmdsWhenCmdTestOff`（空命令 + 关 → 能启动；空命令 + 关 + PING 关 → 报 `AUTO CMD 里还没有命令`）、`TestFormatTaskSummaryCmdTestOff`（`* 命令执行：  未开启`）
- [ ] 跑 `powershell -NoProfile -ExecutionPolicy Bypass -File .tools\gotest.ps1 -Filter TestTaskCmdTest -Run tests` 确认红
- [ ] 实现：`StartTask` 校验改成 `if cfg.CmdTest && len(cmds) == 0 && !cfg.PingEnable`；`stats := &taskStats{pingEnabled: cfg.PingEnable, cmdEnabled: cfg.CmdTest}`；每轮按 `cfg.CmdTest` 决定是否 `runCommands`；命令相关计数（`cmdsTotal`/`cmdsNormal`/失败明细）只在 `cfg.CmdTest && len(cmds) > 0` 时记
- [ ] `formatTaskSummary` 的「命令执行」行按 `!cmdEnabled` → `未开启`、`cmdsTotal==0` → `未配置命令`、否则正常计数
- [ ] 跑 `-Filter TestTaskCmdTest`、`-Filter TestFormatTaskSummary` 转绿，再跑 `-Run all` 全绿
- [ ] 提交 `feat(task): 关闭命令测试时每轮只上下电，统计与总结同步标注`

## Task 3: 前端

**Files:** `SerialMateX/frontend/src/App.vue`, `.tools/probe-cmdtest.js`

**Interfaces:**
- `TaskConfigModel` 新增 `cmdTest: boolean`（`loadTaskConfig` 里 `cfg.cmdTest === undefined ? true : !!cfg.cmdTest`）
- `type TaskFlagKey` 增加 `'cmdTest'`

- [ ] `App.vue` 里 `<label class="field-label">设备选择</label>` 改成 `供电设备`，同步改注释（`App.vue` 顶部模型注释、「设备选择」相关的 4 处注释）与 `README.md`、`SerialMateX/README.md` 里的同一措辞
- [ ] 在「异常暂停」那个 `.setting-row` 之后插入「命令测试」行：`<span class="setting-label">命令测试</span>` + `<button class="switch" :class="{ 'is-on': taskConfig.cmdTest }" :disabled="taskRt.running" @click="toggleTaskFlag('cmdTest')">` + `<span class="switch-text">{{ taskConfig.cmdTest ? '开' : '关' }}</span>`，结构照抄相邻行
- [ ] 右栏：`.cmd-list` 与 `.run-foot` 之间（PING 行之前）插入 `<p v-if="!taskConfig.cmdTest" class="cmd-off-note">命令测试已关闭，本轮只上下电</p>`，样式复用现有 10px 小字（`font-size: 10px; color: var(--text-sub); padding: 0 12px 6px;`）
- [ ] 写探针 `.tools/probe-cmdtest.js`（复用 `require('./cdp-shot.js').STUB`）：切到 TASK → 断言 8 个 `.setting-row` 标签顺序含「命令测试」在「异常暂停」之后 → 默认开 → 点一下变关且 `SaveTaskConfig` 收到 `cmdTest:false` → 右栏出现提示行 → 点启动后开关 `disabled:true` →「设备选择」已变「供电设备」
- [ ] 跑 `node .tools\probe-cmdtest.js http://127.0.0.1:9223 http://127.0.0.1:5201/`（先 `$env:TEMP=...; npm run build`，静态服务与 CDP 已在 5201/9223）
- [ ] 提交 `feat(ui): 任务设置新增命令测试开关，设备选择改称供电设备`

## Task 4: 验收

- [ ] `powershell -NoProfile -ExecutionPolicy Bypass -File .tools\gotest.ps1 -Run all` 三包全绿
- [ ] `cd SerialMateX\frontend; $env:TEMP=$env:TMP="..\..\.tools\tmp"; npm run build` 通过
- [ ] `cd SerialMateX; go build -tags "desktop,production" -ldflags "-w -s -H windowsgui" -o build\bin\SerialMateX.exe .`（先 `$env:GOFLAGS='-mod=mod'`、`$env:GOPROXY='https://goproxy.cn,direct'`）
- [ ] 复制 exe 到普通目录非管理员启动冒烟（窗口标题、版本 0.0.2.0）
- [ ] 账本追加：`.superpowers\sdd\2026-11-16-task-power-serial\progress.md`

## Self-Review

- spec 覆盖：字段/键别名/模板、启动校验、轮次形状、PING 独立、统计与总结、界面标签与开关、提示行，均有对应 Task。
- 类型一致：`CmdTest`（Go）/`cmdTest`（JSON、前端）、`cmdEnabled`（stats）三处命名一致。
- Review Focus 的每一条都落到具体测试名。