# 配置目录、RX 行内编辑与设备使能命令 —— 设计文档

日期：2026-11-24　状态：待用户批准

## 1. 意图与起因

六项需求都来自真机使用：

1. exe 旁边散着 `pwr_dev.ini` / `auto_cmd.txt` / `task_config.ini` / `ui_config.ini` 四个文件，加上日志和 exe 本身，目录很乱；希望配置集中到 `config\`，日志仍留在 exe 同级。
2. 换一台机器部署时要反复查「到底需要装什么」，希望 README 里有一张依赖表，每项带下载地址。
3. RX MONITOR 里输入没有光标；光标移到行中间后按退格，删的却是行尾的字符。
4. 开了「保存日志」后，日志里看不出哪一刻接收判定命中（RX 命令等到了什么）。
5. 任务运行中还能点「运行时间 / 间隔时间 / 运行次数」改数字，改了立刻写盘，但本轮已经用旧值在跑。
6. 设备参数里只有上电、掉电两条命令，缺一条「使能命令」——有些电源板要先发一条使能才会接受 ON/OFF。

## 2. 目标

- 四个配置文件迁到 `<exe>\config\`，首次启动自动搬运旧文件，日志位置不变。
- README 有一张构建期 / 运行期依赖表，含版本要求与官方下载地址。
- RX 输入有闪烁光标；支持 ←/→/Home/End 移动、行中插入、Backspace 删光标前一个字符、Delete 删光标处字符；对不认 `ESC[D` 的下位机也成立。
- 日志在 RX 判定命中处写一行 `[RX 命中 …]`。
- 任务运行中三个数值不可编辑（按钮置灰 + 对话框入口拦截）。
- 每台设备多一条「使能命令」（内容 + HEX 开关 + 回车开关），任务启动时只发一次，可为空。

## 3. 非目标

- 不做完整的终端行编辑器（不做历史滚动、不做 ctrl-A/E/ctrl-W 键绑定）。
- 不改日志文件名、目录与格式（只多出新的标记行）。
- 不把配置文件搬进注册表 / 用户目录。
- 不改 AUTO CMD 或 PING 的既有语义。

## 4. 反目标

- 不为了「行中编辑」去依赖下位机的行编辑能力（不同设备行为不一致，正是当前 bug 的成因）。
- 不在 config 与 exe 根目录之间做「两份共存 / 优先级回退」——长期会有两套配置互相打脸。
- 不把 RX 判定标记塞进原始接收文本里（会污染日志、且跨分片无法定位）。

## 5. 约束

- 仅 Windows；Go 1.27 下 `wails build` 不可用，构建用 `go build -tags "desktop,production"`。
- 中文文件只能用 Edit/Write 工具改（PowerShell 文本改写会双重编码并加 BOM）。
- `SerialMateX/task.go`、`main.go` 是 CRLF，禁止 `gofmt -w`（会产生整文件假 diff）。
- 测试必须走 `powershell -NoProfile -ExecutionPolicy Bypass -File .tools\gotest.ps1`（`%TEMP%` 下跑 test exe 会被拦）。
- 前端构建：`$env:TEMP=$env:TMP="<ws>\.tools\tmp"; npm run build`。

## 6. 方案

### 6.1 配置文件集中到 `<exe>\config\`

新增 `SerialMateX/configdir.go`：

```go
const configDirName = "config"

// exeDir 返回可执行文件所在目录；取不到时退回当前目录。
func exeDir() string

// configDir 返回配置目录：SERIALMATEX_CONFIG_DIR 优先；
// 否则 <exe>\config。两种情况都尝试创建该目录；创建失败
// （如装在 Program Files 且无写权限、指向了一个文件路径）则退回 <exe>，
// 保证软件仍能运行，行为与今天一致。
func configDir() string
```

四个路径函数只改「目录」这一半，环境变量覆盖（`SERIALMATEX_PWRDEV_DIR` / `AUTOCMD_DIR` / `TASKCFG_DIR` / `UICFG_DIR`）保持原样，测试仍可用：

- `PwrDevPath()`（`SerialMateX/pwrdev.go:172`）→ `filepath.Join(configDir(), pwrDevFileName)`
- `AutoCmdPath()`（`SerialMateX/autocmd.go:60`）
- `TaskCfgPath()`（`SerialMateX/taskconfig.go:65`）
- `UICfgPath()`（`SerialMateX/uiconfig.go:33`）

日志不动：`taskLogDir()`（`SerialMateX/task.go:968`）继续返回 exe 同级。

**迁移**（1A）：`func migrateLegacyConfigs(legacyDir string) []string` —— 参数化旧目录（`main()` 传 `exeDir()`，测试传 `t.TempDir()`，这样测试不会去搬共享构建目录里的东西）。对四个文件名逐个：

1. 该文件的环境变量覆盖（`SERIALMATEX_PWRDEV_DIR` 等）已设置 → **跳过**（用户明确指定了别处，不该把文件搬进他的目录）；
2. `legacy := filepath.Join(legacyDir, name)`，`target := <对应 Path() 的目录>/name`；
3. `legacy == target` 或 `target` 已存在 → 跳过（config 优先，不覆盖）；
4. `legacy` 存在 → `os.Rename`；失败（跨卷 / 被占用）→ 读字节 + 写 target + 删旧文件。

调用点：`main()` 里，`loadStartupBackground()` 之前（否则读到的还是旧路径的颜色）。返回值仅用于判断是否需要提示（本次不做界面提示）。

`SERIALMATEX_CONFIG_DIR` 是面向用户的（便携部署：把配置放在 U 盘 / 共享目录），要写进 README。

### 6.2 README 依赖表

在 `README.md` 新增「依赖与下载地址」一节，两个表：

运行期（只是跑 exe）：

| 组件 | 要求 | 说明 | 获取 |
| --- | --- | --- | --- |
| Windows | 10 1809+ / 11，x64 | — | 系统自带 |
| Microsoft Edge WebView2 Runtime | Evergreen | 界面渲染依赖；Win11 与装了 Edge 的 Win10 通常已有 | https://developer.microsoft.com/microsoft-edge/webview2/ |
| 串口驱动 | 厂商提供 | USB 转串口芯片驱动 | 芯片厂官网 |

构建期：

| 组件 | 版本 | 用途 | 获取 |
| --- | --- | --- | --- |
| Go | ≥ 1.23 | 编译后端 | https://go.dev/dl/ |
| Node.js + npm | ≥ 18 | 构建前端 | https://nodejs.org/en/download |
| Wails CLI | v2.11.0（可选） | 生成前端绑定 / 打包；只用 `go build` 也能出 exe | https://wails.io/docs/gettingstarted/installation |

再加两段清单：Go 模块（`wails/v2 v2.11.0`、`go.bug.st/serial v1.6.4`、`ebitengine/purego v0.9.1`，其余 indirect 由 `go mod download` 自动取）；前端（`vue ^3.2.37`、`echarts ^6`、`vue-echarts ^8`；dev：`vite ^6`、`tailwindcss ^4`、`typescript ^5.7`、`vue-tsc ^2.2`）；以及图标资源工具 `SerialMateX/tools/gensyso`（独立 module，`tc-hib/winres v0.3.1`）。

### 6.3 RX 输入行内编辑 + 闪烁光标（3A）

**状态**（`SerialMateX/frontend/src/App.vue`）：

- `rxLineBuffer`（已有，`App.vue:955`）继续表示「本地认为这一行已输入的内容」；
- 新增 `const rxCursor = ref(0)`（0..`rxLineBuffer.length`）；
- 新增 `const rxInputFocused = ref(false)`，`.rx-log` 的 `@focus` / `@blur` 维护。

**唯一写入口**——擦尾重打，完全不发光标移动序列：

```ts
type RxEditKind = 'insert' | 'backspace' | 'delete' | 'replaceAll'

async function applyLineEdit(next: string, nextCursor: number, kind: RxEditKind) {
  const old = rxLineBuffer.value
  let erase = old.length - rxCursor.value
  if (kind === 'backspace') erase += 1
  if (kind === 'replaceAll') erase = old.length
  if (erase > 0) await sendRaw('\x7f'.repeat(erase))
  const tail = next.slice(kind === 'replaceAll' ? 0 : nextCursor)
  if (tail) await sendRaw(tail)
  rxLineBuffer.value = next
  rxCursor.value = kind === 'replaceAll' ? next.length : nextCursor
}
```

为什么成立：下位机（含 readline）收到连续 `\x7f` 就是连续退格；光标之后的内容重打一遍即可，不需要设备支持 `ESC[D`。用例：

| 场景 | 旧行 / 光标 | 新行 / 光标 | 发出 |
| --- | --- | --- | --- |
| 行尾插入 | `abc` / 3 | `abcd` / 4 | `d` |
| 行中插入 | `abc` / 1 | `aXbc` / 2 | `\x7f\x7f` + `Xbc` |
| 行中退格 | `abc` / 2 | `ac` / 1 | `\x7f\x7f` + `c` |
| 行尾退格 | `abc` / 3 | `ab` / 2 | `\x7f` |
| Delete | `abc` / 1 | `ac` / 1 | `\x7f\x7f` + `c` |
| 历史替换 | 任意 | `history` / 末尾 | `\x7f`×旧长度 + `history` |

**键映射**（改 `onRxKeydown`，`App.vue:2093`）：

Hex 视图（`showHex === true`）**保持今天的做法**：仍按 `ESC_KEYS` 发转义序列、Backspace 只发 `\x7f`，不做本地编辑、不显示光标——那是字节 dump 视图，不是行编辑器。下面的映射只作用于文本行视图。

- `←` / `→` / `Home` / `End`：只改 `rxCursor`（clamp 0..len），**不发字节**（今天发 `ESC[D`/`ESC[C`/`ESC[H`/`ESC[F`，下位机未必认，这正是「光标在中间但删行尾」的成因）。
- `Backspace`：`rxCursor > 0` 时 `applyLineEdit(line.slice(0,c-1)+line.slice(c), c-1, 'backspace')`；为 0 时只 `preventDefault`（不发光标）。
- `Delete`：`rxCursor < len` 时 `applyLineEdit(line.slice(0,c)+line.slice(c+1), c, 'delete')`。
- 可打印字符 / `Tab`：在 `rxCursor` 处插入，走 `applyLineEdit`。
- `Enter`：发 `rxEnterBytes()`（跟随 EOL 选择，现有实现不变），`rxLineBuffer=''`、`rxCursor=0`。
- `Escape`：发 `\x1b`，清空缓冲并把光标归零。
- `↑` / `↓`（历史）：把现有 `recallRxHistory`（`App.vue:2075` 起，今天发 `\x7f`×旧长度再打历史）改成一次 `applyLineEdit(history, history.length, 'replaceAll')`，语义不变。
- `Ctrl+C`：有选中 → 复制（现状）；否则发 `0x03` 并清空缓冲。
- 其他 `Ctrl+字母`：发 `0x01–0x1A` 并清空缓冲（设备会放弃当前行）。
- `Ctrl+V` / 右键粘贴：`onRxPaste` 改为在光标处插入。
- `PgUp` / `PgDn`：保持发 `ESC[5~` / `ESC[6~`（不参与本地编辑）。

**光标渲染**：只在 `rxInputFocused && isConnected && !showHex` 时显示。光标在行内的列位置：

```ts
const caretIndex = (lineText: string) => {
  const behind = rxLineBuffer.value.length - rxCursor.value
  return Math.max(0, Math.min(lineText.length, lineText.length - behind))
}
```

当前未完成行（`rxOpenIdx` 对应的那行，`dir === 'rx'`）按 `caretIndex` 切成 `前段` + `<span class="rx-caret" />` + `后段` 渲染；该行原有 `segs` 在有光标时暂不生效（行中编辑的瞬间该行按纯文本显示，光标回到行尾即恢复着色）。输入行结束时（`finishRxLine`）光标自然回到行尾。

**没有未完成行时**（刚回车、设备只回一行就停、设备根本不回显、刚进页面——`rxOpenIdx === -1`）：在日志末尾追加一条**合成的输入行** `.rx-line.rx-line--input`（不写进 `transcript`），只含 `.rx-caret`；用户键入的字符仍走 `applyLineEdit` 发给设备，设备回显后该行内容由 `pushRxChunk` 正常建立成真实行。这条合成行随 `rxInputFocused && isConnected && !showHex` 出现/消失，不算历史行、不参与行数上限与复制。

CSS：

```css
.rx-caret { display: inline-block; width: 1px; height: 1.05em; vertical-align: -0.16em;
  background: var(--col-primary); animation: rx-caret-blink 1.06s steps(1, end) infinite; }
@keyframes rx-caret-blink { 0%, 50% { opacity: 1 } 50.01%, 100% { opacity: 0 } }
@media (prefers-reduced-motion: reduce) { .rx-caret { animation: none } }
```

**兜底**：设备不回显时，本地光标位置与设备实际行可能不一致——界面始终以回显为准（`rxLineBuffer` 只用于计算擦除数，不参与显示）。不做「收不到回显就重发」的重试，避免双打。

### 6.4 日志标注接收判定（4A）

在 `runCommands` 的 RX 命中分支（`SerialMateX/task.go:864-872`），命中后写一行独立标记：

```
[RX 命中 21:10:33] 命令 3（RX "OK"）
```

实现：复用 `appendMarkedLog`（`SerialMateX/task.go:449`，自带「前面补换行」），`logPath` 与 TX 分支同样从 `t.logPath` 取（`SerialMateX/task.go:891-894` 的写法），文本用 `formatCmdLogText(cmd.Text, false)` 保留 `{ENTER}` 之类标记。判定失败仍只写既有的 `[CMD …]` 行，不新增。

### 6.5 数值框运行中锁定

- `.chip--num` 按钮加 `:disabled="taskLocked"`（`taskLocked` 已在 `App.vue:774`），CSS 补 `.chip--num:disabled { cursor: not-allowed; opacity: .45 }`。
- `openNumberDialog`（`App.vue:527`）开头加 `if (taskLocked.value) return;`——按钮置灰之外再兜一层，键盘/程序化触发也进不去。

### 6.6 设备使能命令（6A）

**模型**（`SerialMateX/pwrdev.go:16`）新增三个字段：

```go
PowerEnable      string `json:"powerEnable"`
PowerEnableHex   bool   `json:"powerEnableHex"`
PowerEnableEnter bool   `json:"powerEnableEnter"`
```

缺省：`PowerEnableHex = true`、`PowerEnableEnter = false`（与上电/掉电一致），在 `newPwrDevice` 里预置（布尔零值分不清「缺键」和「写 0」）。

**ini 键**：`PWR-ENABLE`（别名 `PWRENABLE` / `POWERENABLE` / `使能` / `使能指令` / `使能命令`）、`PWR-ENABLE-HEX`（`PWRENABLEHEX` / `使能HEX`）、`PWR-ENABLE-ENTER`（`PWRENABLEENTER` / `使能回车`）。解析沿用现有的键名归一化与 `parseBoolText`（只有键存在时才覆盖缺省）。模板与保存块各加三行；`PWR-ENABLE` 允许为空。

**任务**（`SerialMateX/task.go:605` 的轮循环内、上电分支之前）：

```go
if round == 1 && strings.TrimSpace(device.PowerEnable) != "" {
    if err := a.sendBytes(device.PowerEnable, device.PowerEnableHex, device.PowerEnableEnter); err != nil {
        failMsg = "使能失败：" + err.Error()
        stats.addFailure(round, "power", failMsg)
        aborted = true
        break
    }
    t.appendMarkedLog(logPath, "[PWR "+time.Now().Format("15:04:05")+"] 已发送使能命令\n")
}
```

放在 `round == 1` 分支里而不是循环之前，避免为了 `break` 之外再加一层缩进；效果相同——只会发一次，且在上电之前。使能失败与上电失败同待遇：中止任务、计入失败轮次。

**启动前预校验**：`StartTask` 里与 PWR-ON/PWR-OFF 同处（`SerialMateX/task.go:121-126`）再加一条——使能命令非空时先 `encodeCmdPayload` 一次，失败返回 `"使能命令无效：" + err`，让「HEX 缺省为开但填了 ASCII」在建任务时就被挡住，而不是开跑之后以「电源失败」中止。

**界面**：设备弹窗（`App.vue:3035-3061`）在上电命令块之上加同样一块「使能命令」（`.draft-cell--full` + `.draft-cmd-head` + `.draft-label` + HEX/回车两个 `switch`）；「上电」→「上电命令」、「掉电」→「掉电命令」。校验：使能命令可空；非空且 HEX=1 时按 `isHexTokenList` 校验（与上电/掉电同款）。弹窗内容变长，`.modal` 已有内部滚动，不改高度。

### 6.7 文案与文档清扫（跟着 6.1 / 6.3 一起做）

改了路径与按键语义，这些地方必须同步，否则界面和 README 会继续骗人：

- `App.vue:3080` 设备弹窗底部 `pwrDevPath || 'pwr_dev.ini（与 exe 同目录）'` → `'pwr_dev.ini（与 exe\\config 同目录）'`（`pwrDevPath` 由后端返回，实际值不用改）。
- `App.vue:97 / :557 / :1867 / :2577` 里「与 exe 同目录」的注释与提示文案。
- `RX_HINT`（`App.vue:998`）：删掉「←/→/Home/End 发转义序列」，改成「←/→/Home/End 移动光标；Backspace/Delete 行内编辑；PgUp/PgDn 发转义序列」。
- `SerialMateX/README.md` 里 `pwr_dev.ini` 等路径说明（+ 新 `SERIALMATEX_CONFIG_DIR` 一句话）。
- `.tools/cdp-shot.js` 桩返回的 `build\bin\pwr_dev.ini` → `build\bin\config\pwr_dev.ini`（只影响本地预览）。

## 7. 兼容与迁移

- 老 `pwr_dev.ini` 没有 `PWR-ENABLE*` → 使能命令为空 → 直接跳过，行为与今天完全一致。
- 老配置文件在 exe 根目录 → 首次启动搬家一次；若 `config\` 里已有同名文件则保留 config 的那份，旧文件不动（由用户自行处理，不删数据）。
- `config\` 不可写时退回 exe 同级，功能不变（只是没达到「集中」的目的）。

## 8. 测试计划

Go（每项先写失败测试）：

- `TestConfigDirUsesConfigSubdir`、`TestConfigDirEnvOverride`、`TestMigrateLegacyConfigsMovesFiles`、`TestMigrateKeepsExistingTarget`；
- `TestPwrDevEnableRoundTrip`（写→读，含 HEX/回车开关）、`TestPwrDevEnableDefaults`（缺键时 HEX=开、回车=关）；
- `TestTaskSendsEnableOnce`（`fakePwrPort` 记录写入顺序：使能 → 上电；跨轮只出现一次）、`TestTaskEnableEmptySkipped`、`TestTaskEnableFailureAborts`、`TestStartTaskRejectsBadEnableCmd`；
- `TestTaskLogRxMatchLine`（日志含 `[RX 命中 ` 且含命令序号与匹配文本）。

前端探针 `.tools/probe-rxedit.js`（CDP，复用 `cdp-shot.js` 的 Wails 桩与 `__sent` 记录）：

1. 连上串口后点接收区 → `.rx-caret` 存在且 `getComputedStyle().animationName === 'rx-caret-blink'`；空日志（无未完成行）时同样存在合成输入行与光标；
2. `←`/`→`/`Home`/`End` 不产生任何 `SendData`；
3. 输入 `abc` → `←` → 输入 `X` → SENT 尾巴是 `\x7f\x7f` + `Xbc`；
4. `abc` → `←←` → `Backspace` → SENT 尾巴是 `\x7f\x7f` + `c`；
5. `Delete`、行中粘贴、`Enter` 复位光标；
6. 任务运行中三个 `.chip--num` 均 `disabled: true`，结束后恢复。

## 9. 风险与已知限制

- 擦尾重打对「不回显」的设备无效：本地光标会与设备实际行错位，视觉上仍以回显为准。
- 行中编辑期间该行按纯文本渲染（暂时失去着色），光标回到行尾即恢复。
- 迁移优先用 `os.Rename`；跨卷或文件被占用导致 rename 失败时，退化为「原子写目标（`writeFileAtomic`）+ 删除旧文件」，写失败则清掉半成品并保留旧文件，下次启动再试。
- 使能命令失败会中止整个任务（这是刻意的：没有使能，后续上下电都不成立）。

## 10. 留给实现者的决定

- `caretIndex` 在「未完成行不以 `rxLineBuffer` 结尾」时的一侧夹取（本文件写的是夹到行尾）。
- `clearReceive`、断线、切皮肤等场景是否需要无条件 `rxCursor = 0`（建议是）。
- `[RX 命中 …]` 的措辞与是否带命令类型（本文件用 `命令 N（RX "…"）`）。
- 合成输入行在「设备不回显」时的收尾：是否在用户按回车后把它并入一条空的真实行（本文件：不入历史，仅随焦点存在）。