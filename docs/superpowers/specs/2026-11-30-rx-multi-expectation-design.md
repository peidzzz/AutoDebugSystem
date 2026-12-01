# RX 多段期望（`{AND}`）设计

日期：2026-11-30
状态：待批准
相关代码：`SerialMateX/autocmd.go`、`SerialMateX/task.go`、`SerialMateX/frontend/src/App.vue`

## 1. 意图

AUTO CMD 的接收判定今天只支持**一个连续子串**：`RX OK` 就是「缓冲里出现 `OK`」。

真实场景是反过来的：一条命令让设备吐一大段（`lspci -vvv`、`dmesg | grep xxx`），
用户只想确认其中**不连续的几处**信息都在——比如「`Width x2` 出现了、`Speed 8GT/s` 出现了、
`ASPM L1` 出现了」。今天只能把期望压成一个长串（要求连续），或者拆成三条命令（要求按顺序）。

用户选择的语义（2026-11-30）：**无序全包含** —— 这几段在**这条命令执行期间都出现过**就算命中，
不关心先后。

## 2. 目标

1. 命令文本里用 `{AND}` 分隔多段期望，**都出现过即命中，顺序无关**。
2. 不含 `{AND}` 的老命令，行为与今天逐字一致（包含失败文案）。
3. 判定失败时，`[CMD]` 行说清楚**缺了哪几段**，而不是只说"没收到匹配数据"。
4. 日志与终端标记仍显示配置里的原始文本（保留 `{AND}`），不需要二次解释。
5. `auto_cmd.txt` 的模板注释里能看到这个语法（否则用户不知道有它）。

## 3. 非目标

- **不做正则/通配**：段内仍是字面匹配（与今天一致，也避免用户被正则元字符坑）。
- **不做"同一帧内同时出现"**：不做时间窗，也不要求几段在相邻几行内。
- **不在 TX 命令里支持 `{AND}`**：TX 的文本是要发给设备的字节，`{AND}` 在那里没有意义。
  前端保存时拦下，后端 `StartTask` 兜底（见 5.4，**不**放进 `SaveAutoCmds`）。
- **不改变"命令开始前清空缓冲"**：仍然只看这条命令开始之后收到的数据。

## 4. 约束

- 判定用的文本必须与界面显示同源：`taskEngine.vt.String()`（终端视图文本），取缓冲必须在 `t.mu` 下
  （`feed` 在锁内写 `t.vt`）。
- 段内不做 `{ENTER}`/`{UP}` 之类标记展开——RX 期望匹配的是**屏幕上出现的字面文本**，
  `decodeCmdText` 只被 `encodeCmdPayload`（TX 路径）调用，这一点与今天一致。
- **粘性记忆**：`vtText` 只保留最近 `vtMaxRunes = 16384` 个 rune，`commitLine` 会丢弃最早的行
  （`SerialMateX/vttext.go:19`、`:273-276`）。大段输出（`lspci -vvv`）很容易超过这个窗口，
  因此判定必须是"**曾经出现过**"（命中即置位），**不能**每轮拿当前缓冲重新过滤
  ——否则靠前的段会在后续段出现前被挤出窗口，永远等不到"同时都在"的那一刻。
- `SerialMateX/autocmd.go`、`SerialMateX/task.go`、`SerialMateX/frontend/src/App.vue`
  三个文件都是 **CRLF**：改动用 Edit/Write 工具；脚本批改必须先归一成 `\n`、写完再换回。

## 5. 方案

### 5.1 语法

```
RX Width x2{AND}Speed 8GT/s{AND}ASPM L1 00
```

- `{AND}` 不区分大小写（`{and}`、`{And}` 同义），且**允许花括号内空格**（`{ AND }`），
  与 `decodeCmdText` 对 `{ ENTER }` 的处理一致。
- 每段两端空白会被裁掉：`RX OK {AND} READY 00` 等于 `OK` + `READY`。
- 空段忽略：`RX OK{AND}{AND}READY 00` 等价于两段。
- 只有分隔符、没有任何文本（`RX {AND} {AND} 00`）：视为"不判定期望"，立刻命中
  —— 与今天 `needle == ""` 的语义一致。（注意 `RX` 后面完全为空的行不会被载入，
  `parseAutoCmdsText` 会丢弃空文本行，前端清空文本等于删除该条。）
- **示例必须写行尾数字**：`mkat` 会把「空格 + 纯数字」当行尾延时数字
  （`SerialMateX/autocmd.go:177-185`，已有测试固化），所以 `RX … Lane 4`（不写 `00`）会被解析成
  「文本 … Lane」+ 延时 4。文档与提示里所有示例都带 ` 00`，并注明"最后一段别以空格+纯数字结尾"。
- TX 命令（`cmd.Type != "RX"`）里出现 `{AND}`：视为配置错误，前端保存时拦、启动时后端再拦。
  **判定一律用 `cmd.Type`**，不要用「文本是否以 RX 开头」——`parseAutoCmdLine` 的前导标记可跟
  空格 / `\t` / `:` / `=` 四种分隔符，前缀判断会漏拦或误判。

### 5.2 实现

`SerialMateX/autocmd.go` 新增：

```go
// splitRxExpectations 按 {AND} 切分接收判定的多段期望
// （大小写不敏感、允许 { AND }、丢弃空段；没有分隔符时返回单元素切片）
func splitRxExpectations(text string) []string

// hasAndSeparator 报告文本里是否出现 {AND} 分隔符（TX 命令校验用）
func hasAndSeparator(text string) bool
```

实现用一次线性扫描（不引 `regexp`）：找 `{`，跳过空白后不区分大小写比对 `AND`，再跳过空白看 `}`。

`SerialMateX/task.go`：

```go
// waitForMatchAll 等待所有段都出现过（顺序无关，命中即记住，不受 16K 窗口淘汰影响）；
// 返回 false 时 missing 是始终没出现过的段，用于写失败原因。
func (t *taskEngine) waitForMatchAll(parts []string, until time.Time) (bool, []string)
```

- 内部维护 `seen := make([]bool, len(parts))`；每轮只在**未命中**的段里比对，命中就置位。
- 循环顺序照抄现有 `waitForMatch`（`task.go:375-388`）：先比对、再判 `time.Now().Before(until)`、
  再 `t.sleep(50ms)`；`t.sleep` 返回 false（被停止）时返回 `false, nil`，让调用方走"任务已停止"分支。
- `len(parts) == 0` → 立刻 `true, nil`。
- **`waitForMatch` 保留**：`len(parts) <= 1` 时仍走旧函数，保证老命令的时序与文案逐字不变；
  多段才走 `waitForMatchAll`。

`runCommands` 的 RX 分支（`task.go:886-891`）改为：

```go
parts := splitRxExpectations(cmd.Text)
matched := true
var missing []string
if len(parts) <= 1 {
    matched = t.waitForMatch(cmd.Text, deadline)
} else {
    matched, missing = t.waitForMatchAll(parts, deadline)
}
if !matched {
    if t.stopped() { /* 原样：命令 N 未执行完：任务已停止，不计失败原因 */ }
    // 单段：沿用 today 的 `命令 %d（%s %q）在运行时间内没收到匹配数据`
    // 多段：`命令 %d（%s %q）在运行时间内缺少 %d 段：%q、%q`
}
```

- **`t.stopped()` 分支必须留在缺段文案之前**，否则点停止会变成"缺少 N 段"并被记一次失败。
- 失败文案里的类型占位用 `cmd.Type`（现有格式串就是这个），不要硬编码 `RX`。
- 缺段列表用 `%q` 逐个格式化后以 `、` 连接（ASCII 双引号，与现有文案风格一致）。

`[RX 命中 …]` 标记行不变（仍用 `formatCmdLogText(cmd.Text, false)`），因为它是给人对照配置看的。

`SerialMateX/autocmd.go` 的两处头注释同步补语法说明（每次保存都会重写它们，不改就等于没文档）：
`autoCmdTemplate`（约 36-46 行）与 `formatAutoCmds` 的表头（约 381-386 行）。

### 5.3 前端

`SerialMateX/frontend/src/App.vue`（命令编辑弹窗：`autoCmdDialog`、`openAutoCmdDialog`、
`confirmAutoCmdDialog`、`toggleDialogCmdType`；hint 在 3223-3224 两条静态 `<p class="hint-line">`）：

1. `cmdKeyButtons` 增加 `{AND}` 芯片，**只在 `autoCmdDialog.type === 'RX'` 时出现**
   （用一个 computed 列表控制，TX 下不显示，避免用户误加）。
2. RX 模式的 hint 追加一句：「可写多段，用 `{AND}` 连接：都出现过即算命中，顺序不限」。
3. TX 模式里输入 `{AND}`：与「HEX 不合法」同款处理 —— 内联 `<p class="err-line">` 提示 +
   `确认` 按钮 `:disabled`，不关弹窗（探针据此断言 DOM，而不是断言弹窗）。

### 5.4 拒绝时机（唯一口径）

- **前端**：`confirmAutoCmdDialog` 里拦（见 5.3 第 3 条）。
- **后端**：`StartTask` 里拦，位置在空列表检查之后（`task.go:98-100`）、`openPwrDevice`
  （`task.go:135`）**之前**，返回 `命令 N 里出现了 {AND}，它只能用在接收判定（RX）命令里`。
  `CmdTest=0`（本轮不执行命令）时**也拦**——配置本身是错的，早点暴露。
- **`SaveAutoCmds` / `ImportAutoCmdsFrom` 不校验**：前端 `persistAutoCmds` 只 `console.error`，
  放这里会让用户看不到提示，还会让"删一条无关命令"整表重写失败。手改文件带 TX `{AND}` 的
  用户会在点「启动」时看到弹窗，这一点写进 README。

### 5.5 顺带：「命令测试」开关挪到右栏 PING 上方（用户 2026-12-01 追加）

「命令测试」是**每条任务命令**的总开关，它决定 AUTO CMD 列表这一轮跑不跑，
放在 TASK SETTINGS 里离它管的东西太远。按用户要求移到右侧 AUTO CMD 栏、
紧挨 PING 那一行的上方：

- TASK SETTINGS 里删掉「命令测试」那个 `.setting-row`（`App.vue:2619` 一带），
  其余行顺序不变、`panel-sep` 结构不动。
- `.rail--r` 内、`.ping-bar` **之前**加一行 `.ping-bar.cmdtest-bar`
  （复用同一套样式，只多一个类名便于探针定位）：左侧 `.ping-label` 文案「命令测试」，
  右侧 `button.switch`（`is-on` 跟随 `taskConfig.cmdTest`、`:disabled="taskLocked"`、
  `@click="toggleTaskFlag('cmdTest')"`）。
- 「命令测试已关闭，本轮只上下电」这行 `.cmd-off-note` 留在原位置，即新开关行与 PING 行之间。
- 运行时仍然锁定（`taskLocked`），与其它四个开关一致。
- 探针 `probe-cmdtest.js` 增加断言：开关出现在 `.rail--r` 内、位于 `.ping-bar` 之前、
  TASK SETTINGS 里不再有「命令测试」这一行、运行中 `disabled`、关闭时提示行仍在。

## 6. 测试计划

Go（`SerialMateX/`）：

| 测试 | 断言 |
| --- | --- |
| `TestSplitRxExpectations` | 单段原样；`{and}`/`{And}`/`{ AND }` 都切；空白裁剪；空段丢弃；全空得 `nil` |
| `TestWaitForMatchAllUnordered` | 先喂 `READY` 后喂 `OK` → `true` |
| `TestWaitForMatchAllStickyBeyondWindow` | 先喂 20KB 噪声（把第一段挤出 16K 窗口）再喂剩余段 → 仍 `true` |
| `TestWaitForMatchAllReportsMissing` | 只喂一段，超时后 `missing` 恰为另一段 |
| `TestTaskRxAndMatchesAcrossChunks` | 分片、乱序到达 → `NormalCount` 加一，日志有 `[RX 命中` |
| `TestTaskRxAndTimeoutMentionsMissing` | `[CMD]` 行含「缺少」与缺失段文本（断言 `%q` 形式） |
| `TestStartTaskRejectsAndInTx` | TX 命令含 `{AND}` → `StartTask` 返回错误（fixture 需照 `task_rxmatch_test.go:19-25` 先摆 `isConnected`/`connType`） |

回归注意：`task_cmdlog_test.go:27`、`task_note_test.go:40`、`task_rxlog_test.go:26` 断言了
`命令 N（RX "…"）` 前缀，单段路径必须逐字保持；`task_summary_test.go:15,26` 是手工 `addFailure`
拼串、不走 `runCommands`，不受影响。

前端探针 `.tools/probe-and.js`（复用 `require('./cdp-shot.js').STUB`）：

1. 编辑 RX 命令填 `OK {AND} READY`（自动带 ` 00`）→ 保存成功、列表显示原文。
2. 切 TX 后填 `AT{AND}RST` → `.err-line` 出现、确认按钮 `disabled`。
3. RX 编辑器 hint 含 `{AND}` 字样；TX 模式不出现 `{AND}` 芯片。
   注：STUB 里的 `SaveAutoCmds`/`StartTask` 是假的，前端探针只验前端。

## 7. 兼容性

- 老配置（没有 `{AND}`）：`splitRxExpectations` 返回单元素切片 → 走 `waitForMatch`，判定与文案不变。
- 极端 case：用户原来就在 RX 期望里找**字面**的 `{AND}`（几乎不可能），行为会变成分段。
  写进 `SerialMateX/README.md` 的 RX 说明（落点 `README.md:77` 附近）。

## 8. 风险

- **16K 窗口**：靠粘性记忆解决"段被挤出窗口"，但**已经出现过的内容被覆盖**（`\r` 原地刷新的进度条）
  仍可能漏判；与今天单段判定一致，README 说明「期望应针对稳定可见的文本」。
- **轮询间隔**：50ms 一次，极端情况下某段出现与消失都在间隔内（`\r` 覆盖）→ 漏判。
  粘性记忆只能记住"采样到过"的，这一点无法彻底消除，同属设备侧行为。
- **多段更容易撞上设备清行**（`\x1b[K`），仍不在本轮处理。

## 9. 留给实现者的决定

- `[RX 命中 …]` 是否附带命中段数（`（3/3 段）`）：可选，先不加，保持日志稳定。
- 失败原因里缺失段超过 3 个时的省略写法（`另外 2 段`）——只有配置很多段才触发，可后补。