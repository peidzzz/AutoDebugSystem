# 接收区终端控制序列支持 — 实现计划

**Goal:** 让 RX MONITOR 的行视图按终端语义处理控制序列（退格 / 回车 / 制表 / 光标移动 / 擦除 / SGR 颜色），并按显示宽度（全角 = 2 列）建模；后端匹配与日志使用同一套语义的纯文本视图。

**Architecture:** 前端在 `App.vue` 内用列单元格网格 + 三态状态机（ground/esc/csi/csi-osc）解析 `serial-data`；后端新增 `SerialMateX/vttext.go`，`taskEngine.feed` 先把字节流还原成"屏幕文本"再写 `rxBuf` 与日志。两处实现共用一张用例表，语义必须逐条一致。

**Tech Stack:** Vue 3 + TypeScript（`SerialMateX/frontend/src/App.vue`，单文件组件）、Go 1.23（`SerialMateX` 模块）、CDP 探针（`.tools/*.js`）。

**Spec:** `docs/superpowers/specs/2026-11-23-terminal-sequences-design.md`

**For agentic workers:** 每个 Task 都是一次「写失败测试 → 跑红 → 实现 → 跑绿 → commit」。步骤用 `- [ ]` 勾选。**禁止用 PowerShell 改写中文文件**（`App.vue`、`task.go` 等），只能用 Edit/Write 工具。

---

## Global Constraints

- 不引入任何新依赖（前端不加包，Go 不加 module）。
- 不改发送路径：键盘发出的字节必须与现在完全一致（`\r`、`0x7F`、ESC 序列等）。
- 不改 TX 行、`[CMD]` 行、`[PING]` 行的格式与来源。
- 保留现有全部行为：清空、滚屏、复制（Ctrl+C）、`MAX_LOG_LINES = 2000`、`MAX_LOG_LINE_CHARS = 4096`、Hex 视图字节 dump。
- 前端构建：`$env:TEMP=$env:TMP="D:\User\document\A_Myworkfiles\STM32\MyProject\AutoDebugTool\.tools\tmp"; npm run build`（在 `SerialMateX\frontend`）。
- Go 测试：`powershell -NoProfile -ExecutionPolicy Bypass -File .tools\gotest.ps1 -Filter <Name> -Run tests`，全量 `-Run all`；「no tests to run」导致的 exit 1 是正常噪声。
- 分支：从 `main` 新建 `feat/terminal-sequences`（`main` 现为 `93c7f4a` 之后的发布提交）。
- 提交信息用 `feat(rx): …` / `fix(rx): …`。

## Review Focus

1. **前后端语义一致**：`vtuRuneWidth` 与 `charWidth` 的区间表逐条对应；`vtText` 与 `vtFeed` 对 `\b`、`\r`、`\t`、`ESC[K/D/C/G/J` 的处理必须得到同样的文本。逐条对照 spec 第 7 节用例表检查两侧。
2. **宽字符边界**：退格落在 `cont` 格时必须整字删除；覆盖写落在 `cont` 格时先清左格。检查 `putCell`、`backspace`、`eraseCells` 三处。
3. **缓冲区截断安全**：`rxBuf` 16KB 截断不能再切碎 UTF-8（改成按 rune 边界）；`MAX_LOG_LINE_CHARS` 裁剪不能留下半个宽字符。
4. **日志纯净**：`.log` 文件里不得出现 `\x1b`、`[K`、`[0m`；同时不得丢失正文（大小写、空格、中文）。
5. **性能**：2000 行 × 每行最多 4096 列，`syncRxPendingLine` 在每次数据块到达时重建当前行——必须只在当前行做 O(列数) 工作，不得遍历 2000 行。

---

### Task 1: 后端宽度表与 `vtText` 核心

**Files:**
- Create: `SerialMateX/vttext.go`
- Test: `SerialMateX/vttext_test.go`

**Interfaces:**
```go
type vtCell struct { ch rune; cont bool }
type vtText struct { line []vtCell; cursor int; out []rune }
func vtuRuneWidth(r rune) int            // 0 组合符号/ZWJ；2 宽；1 其余
func (v *vtText) Write(data []byte) string
func (v *vtText) Reset()
```

- [ ] 先写 `SerialMateX/vttext_test.go`：`TestVtuRuneWidth`（`'a'`→1、`'你'`→2、`'\u0301'`→0、`'─'`→1、`'😀'`→2）、`TestVtTextPlain`（`"hello\r\n"` → `"hello\n"`）、`TestVtTextBackspace`（`"ab\b \b"` → `"a"`；`"abc\b\bX"` → `"aX"`）。
- [ ] 跑 `-Filter TestVtuRuneWidth`，期望红（`undefined: vtuRuneWidth`）。
- [ ] 在 `SerialMateX/vttext.go` 实现宽度表（区间同 spec：`0x1100-0x115F`、`0x2E80-0xA4CF`、`0xAC00-0xD7A3`、`0xF900-0xFAFF`、`0xFE10-0xFE19`、`0xFE30-0xFE6F`、`0xFF00-0xFF60`、`0xFFE0-0xFFE6`、`0x1F300-0x1F64F`、`0x1F900-0x1F9FF`、`0x20000-0x3FFFD`；组合符 `0x0300-0x036F`、`0x200B-0x200F`、`0xFE0F` → 0）与 `vtCell`/`vtText` 骨架（`Write` 只管可打印字符、`\n`、`\r`、`\b`、`\x7f`、`\t`）。
- [ ] 跑 `-Filter TestVtText` 转绿；`gofmt -l SerialMateX/vttext.go` 无输出。
- [ ] commit `feat(rx): 新增 vtText，把带控制字符的字节流还原成屏幕文本`。

### Task 2: `vtText` 的宽字符与转义序列

**Files:**
- Modify: `SerialMateX/vttext.go`
- Test: `SerialMateX/vttext_test.go`

- [ ] 追加测试（期望红）：`TestVtTextWideBackspace`（`"你好\b\b"` → `"你"`；`"你好\b\b \x1b[K"` → `"你"`）、`TestVtTextCarriageReturn`（`"abc\rX"` → `"Xbc"`；`"你好\rA"` → `"A好"`）、`TestVtTextEraseLine`（`"abc\x1b[2K"` → `""`；`"abcdef\x1b[3D\x1b[K"` → `"abc"`）、`TestVtTextCursorMove`（`"abc\x1b[2DXY"` → `"aXY"`；`"a\x1b[3CX"` → `"a  X"`）、`TestVtTextSwallowSgr`（`"\x1b[01;31m\x1b[KWidth\x1b[m\x1b[K x2"` → `"Width x2"`）、`TestVtTextSwallowOscAndUnknown`（`"\x1b]0;t\x07ok"` → `"ok"`；`"\x1b[5Aok"` → `"ok"`；`"a\x1b(Bb"` → `"ab"`）。
- [ ] 跑 `-Filter TestVtText` 确认红。
- [ ] 实现：`putCell`（宽字符占 2 列、命中 `cont` 先清左格）、`eraseCells(from,to)`、`backspace`（落 `cont` 再退一列）、`\t` 补到 8 的倍数、CSI 参数收集 + `m`/`K`/`D`/`C`/`G`/`J` 执行、`ESC ]` 吞到 BEL 或 `ESC \`、其余 ESC 序列吞 1–2 字符。
- [ ] 跑 `-Filter TestVtText` 全绿。
- [ ] commit `feat(rx): vtText 支持宽字符退格与 CSI 擦除/移光标，吞掉 SGR 与 OSC`。

### Task 3: 任务引擎接入 `vtText`

**Files:**
- Modify: `SerialMateX/task.go`（`taskEngine` 结构 + `feed`、`clearRx`、`reset`）
- Test: `SerialMateX/task_rxmatch_test.go`

**Interfaces:**
```go
type taskEngine struct {
    // 既有字段不变，新增：
    vt vtText        // 接收字节 → 屏幕文本
}
```
- `feed(data []byte)`：`plain := t.vt.Write(data)`；`t.rxBuf.WriteString(plain)`；写日志也用 `plain`（原来写 `string(data)`）。
- `rxBuf` 截断改为按 rune 边界：找到 `len(s)-8192` 之后第一个非 continuation 字节（`b&0xC0 != 0x80`）处开始保留。
- `clearRx()` 与 `reset()` 里 `t.vt.Reset()`。

- [ ] 写 `SerialMateX/task_rxmatch_test.go`：`TestTaskRxMatchIgnoresAnsiColors`（RX 命令期望 `Width x2`，`taskSendHook` 返回 `"Sent"`，goroutine 喂 `"\x1b[01;31m\x1b[KWidth\x1b[m\x1b[K x2\r\n"` → 该轮 `complete`，`NormalCount == 1`）、`TestTaskLogHasNoEscapeBytes`（`SaveLog=1` 一轮，读日志断言不含 `"\x1b"`、`"[K"`、`"[0m"`，且含 `"Width x2"`）。
- [ ] 跑 `-Filter TestTaskRxMatchIgnoresAnsiColors`，期望红。
- [ ] 接入 `vtText` 并改截断逻辑。
- [ ] 跑 `-Filter TestTask` 全绿（既有 30+ 条不能退化），再 `-Run all`。
- [ ] commit `feat(task): RX 匹配与日志使用去除控制序列后的屏幕文本`。

### Task 4: 前端列网格（宽字符退格）

**Files:**
- Modify: `SerialMateX/frontend/src/App.vue`

**Interfaces（`App.vue` 内）:**
```ts
type RxCell = { ch: string; fg: number; bold: boolean; inverse: boolean; cont: boolean };
type RxStyle = { fg: number; bold: boolean; inverse: boolean };
const charWidth = (ch: string): number
let rxLineCells: RxCell[]; let rxLineCursor: number; let rxStyle: RxStyle;
const rxLineText = (): string
const putCell = (ch: string): void
const eraseCells = (from: number, to: number): void
const rxBackspace = (): void
```

- [ ] 把 `rxLineChars: string[]`（`App.vue:978`）替换为 `rxLineCells`，`rxLineCursor` 语义改为**列**；`syncRxPendingLine`、`finishRxLine`、`clearReceive`、`MAX_LOG_LINE_CHARS` 裁剪全部改走新原语（裁剪按整字符边界）。
- [ ] `pushRxChunk` 的 `\b`/`\x7f` 分支改为 `rxBackspace()`；`\t` 补到 8 列；其余不变（ESC 处理在 Task 5 补）。
- [ ] `npm run build` 通过；用 CDP 探针 `.tools/probe-ansi.js`（Task 7 一起写）先手工验证：注入 `"你好\b\b"` → `.rx-line` 文本为 `"你"`。
- [ ] commit `feat(rx): 行视图改按列建模，宽字符退格不再留下半个字`。

### Task 5: 前端 VT 状态机与 SGR

**Files:**
- Modify: `SerialMateX/frontend/src/App.vue`

**Interfaces:**
```ts
const applySgr = (params: number[]): void        // 0/1/22/7/27/39/30-37/90-97
const vtFeed = (text: string): void              // 替换 pushRxChunk 的逐字符循环
```

- [ ] `vtFeed` 实现三态：`ground`（`\n`/`\r`/`\b`/`\x7f`/`\t`/ESCAPE/可打印）、`esc`（`[`→csi、`]`→osc、其它→ground 丢两字符）、`csi`（参数 `0x20-0x3f`、final `0x40-0x7e` 执行 `m`/`K`/`D`/`C`/`G`/`J`，其余忽略）、`osc`（吞到 BEL 或 `ESC \`）。
- [ ] `putCell` 写入当前 `rxStyle` 快照；`applySgr` 改 `rxStyle`（`0` 全复位、`39` 只复位前景色）。
- [ ] `pushRxChunk` 改为调用 `vtFeed`；Hex 视图改为 `emitHexDump(bytes)`：直接 append 一行字节 dump，并复位 `rxLineCells`/`rxLineCursor`/`rxStyle`（不复用文本行）。
- [ ] `npm run build` 通过。
- [ ] commit `feat(rx): 行视图按终端语义解析 CSI/OSC 与 SGR`。

### Task 6: 分段渲染与 ANSI 调色板

**Files:**
- Modify: `SerialMateX/frontend/src/App.vue`（`transcript` 类型、`appendLogLine`、模板 `.rx-line`、样式）

**Interfaces:**
```ts
type RxSeg = { text: string; fg: number; bold: boolean; inverse: boolean };
type LogLine = { id: number; dir: 'rx' | 'tx'; text: string; time: string; segs?: RxSeg[] };
const buildSegs = (): RxSeg[]     // 当前行按样式连续分组
```

- [ ] `appendLogLine` 增加可选 `segs` 参数；`syncRxPendingLine` / `finishRxLine` 同时更新 `text` 与 `segs`（`segs` 为空数组时按无样式处理）。
- [ ] 模板：`.rx-line` 内 `<template v-if="line.segs?.length"><span v-for="(s,i) in line.segs" .../></template><template v-else>{{ line.text }}</template>`。
- [ ] 样式：`.rx-log` 上定义 `--ansi-0 … --ansi-15`（xterm 默认浅色调色板）；`.rx-fg-N { color: var(--ansi-N) }`、`.is-bold { font-weight: 600 }`、`.is-inv { background: currentColor; }` + 文字用 `var(--card)`；`[data-skin="cyberpunk"]`、`[data-skin="ai-native"]` 覆盖暗底调色板。
- [ ] `npm run build` 通过。
- [ ] commit `feat(rx): 行视图按 SGR 显示 16 色高亮`。

### Task 7: 探针与全量验收

**Files:**
- Create: `.tools/probe-ansi.js`（复用 `require('./cdp-shot.js').STUB`）
- Test: 无（探针即验收脚本）

- [ ] 探针断言并打印 JSON：`{"sgr":[{"text":"Width x2"},{"color":"#cd3131"},...],"backspace":"ab","wide":"你","wideBackspace":"你X","osc":"done","tab":"a       b","noGarbage":true}`。
- [ ] 起预览：`node .tools\serve-dist.js "<ws>\SerialMateX\frontend\dist" 5201` + `msedge --headless=new --remote-debugging-port=9223 --user-data-dir=%TEMP%\edge-cdp-shot about:blank`，跑 `node .tools\probe-ansi.js http://127.0.0.1:9223 http://127.0.0.1:5201/`。
- [ ] `gotest.ps1 -Run all` 三包全绿；`npm run build` 通过。
- [ ] 构建 exe：`cd SerialMateX; $env:GOFLAGS='-mod=mod'; $env:GOPROXY='https://goproxy.cn,direct'; go build -tags "desktop,production" -ldflags "-w -s -H windowsgui" -o build\bin\SerialMateX.exe .`，验证 `VersionInfo` 与图标哈希，非管理员启动冒烟（从普通目录复制运行）。
- [ ] `docs/superpowers/plans/` 与 `docs/superpowers/specs/` 一并提交；commit `test(rx): 终端序列行为验收探针`。

### Task 8（可选，实机反馈后）: 歧义宽度

- [ ] 若实机仍出现半格错位，收集具体字符，扩展 `vtuRuneWidth`/`charWidth` 的歧义宽度区间，两侧同改并补用例。

---

## Self-Review

- **Spec 覆盖**：§3 目标 → T1/T2（Go 语义）、T4/T5（前端语义）、T6（颜色）、T3（匹配与日志）；§7 用例表 → T1/T2/T3 测试 + T7 探针逐条对应。
- **类型一致**：`vtCell{ch,cont}`（Go）与 `RxCell{ch,fg,bold,inverse,cont}`（TS）字段名刻意一致（TS 多三个样式字段，Go 侧不需要样式）。
- **测试可失败**：每条新测试都要求先跑红再实现；Go 侧红来自 `undefined: xxx`，前端侧红来自探针断言失败。
- **风险**：前端一次数据块可能要处理上千字符 × 列宽计算，`syncRxPendingLine` 已在每块末尾做一次整行重建（O(列数)），不得改成"每次 putCell 都重建"，否则明显掉帧。