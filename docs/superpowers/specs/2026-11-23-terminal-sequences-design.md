# 接收区支持终端控制序列（退格 / 擦除 / ANSI 颜色）

## 1. 问题

用户 m04202 报两个实机问题，截图在 `debug/1.jpg`、`debug/2.jpg`：

1. **退格出现乱码**（`debug/1.jpg`）：被测设备（Linux 板）串口回显里退格一个字符，界面留下的不是"删掉字符"，而是多余空格加一串 `[K`。图片只有 521×175，OCR 只能读到一行 `…pc: hei[[[[K`。
   用户补充（m04246）：「我只看到这个，可能跟不同字符的一半有关，感觉像是每个字被拆成了 2 半，多按几下退格键再回车就是空命令」。

   这两句合起来指向两件事，都要处理：

   - **a. 转义序列漏成字面量**：`ESC[K` 变成 `[K`、`ESC[01;31m` 变成 `[01;31m`（本节根因）。
   - **b. 退格按"字符"删，终端按"列"删**：中文/全角字符占 2 列，终端每删一个宽字符会发 2 个 `\b`。我们现在的模型（`rxLineChars: string[]`）一个 `\b` 删一个**字符**，于是删一个汉字会连带删掉它前面的那个字符、删到行首时又会残留半个宽字符 —— 这正是"每个字被拆成 2 半"。而且敲进去的确实是空命令（"按几下退格再回车就是空命令"），说明**发送没问题，是显示在骗人**。
2. **`grep --color` 高亮显示不出来，任务接收也匹配不上**（`debug/2.jpg`，1510×417）：界面把 ANSI 转义序列当普通字符打出来了：

```
LnkCap: Port #0, Speed 8GT/s, [01;31m[KWidth[m[K x2, ASPM L1, Exit Latency L1 unlimited
LnkSta: Speed 8GT/s (ok), [01;31m[KWidth[m[K x1 (downgraded)
```

   本该是彩色的 `Width`，变成了灰色字面量 `[01;31m[KWidth[m[K`。

## 2. 根因

两条都是同一个原因：**接收链路没有任何终端控制序列处理**。

- 前端 `SerialMateX/frontend/src/App.vue:1054` 的 `pushRxChunk(chunk: string)` 只认四种字符：`\n`（收尾）、`\r`（光标归零覆盖）、`\b` 与 `\x7f`（删光标前一个字符）、其余 `code < 0x20` 丢弃。它把 ESC 丢掉、把后面的 `[01;31m`、`[K` 当普通字符插进行里。
- 同一个函数把行当成**一维字符数组**（`rxLineChars: string[]`，`App.vue:978`），一格一个字符、一格一列。终端是**一维列数组**：全角字符占 2 列。两者对不上，宽字符的退格就会错位。
- readline 的退格序列通常是 `\b` + 空格 + `ESC[K`：`\b` 删掉字符 ✔，紧接着那个空格被插入 ✘（本该被 `ESC[K` 擦掉），`ESC` 丢弃后 `[K` 变成可见字符 ✘。于是每次退格多一个空格 + 一段 `[K`。
- 后端 `SerialMateX/task.go:382` 的 `feed(data []byte)` 直接把原始字节塞进 `rxBuf`，`waitForMatch` 在**带转义字节的原文**上做子串匹配。`grep --color` 把目标词包在 `ESC[01;31m ESC[K` 与 `ESC[m ESC[K` 之间，所以：
  - 若 RX 期望文本正好是那个被着色的词（`Width`），还能匹配上；
  - 若期望文本跨过着色边界（例如 `Width x2`、`Speed 8GT/s (ok), Width x1`），中间夹着 ESC 字节就匹配不上 —— 这正是用户看到的"判定失败"。

## 3. 目标

- 接收区按终端语义处理：`\b`、`\x7f`、`\r`、`\n`、`\t`，以及 CSI 序列里的光标左/右移（`D`/`C`）、定位（`G`）、擦除行（`K`）、擦除屏（`J`）。
- 行模型按**列**建模、按**显示宽度**占位：全角字符（中文、假名、全角符号、emoji）占 2 列；退格是**纯光标移动**（一次退 1 列），真正擦掉字符的是随后的空格覆盖或 `ESC[K`（与 xterm / readline 一致）。
- 支持 16 色 SGR（`30-37`、`90-97`、`1`、`22`、`7`、`27`、`0`、`39`），在行视图里真的显示颜色；其它 SGR（`4` 下划线、`38;5`/`38;2` 等）解析但不额外效果。
- 后端匹配与写日志使用**同一个终端语义的纯文本视图**：`grep --color` 的输出里 `Width x2` 能匹配，`.log` 文件里不再有 ESC 字节和 `[K`。
- 保留现有全部行为：Hex 视图仍是字节 dump；TX 行、`[CMD]`/`[PING]` 行、清空、滚屏、复制、2000 行上限、4096 字符行上限。

## 4. 非目标

- 不做完整终端模拟：不支持光标上下移动、滚动区、备屏、光标形状、24 位真彩色、图片协议（OSC 1337 等一律丢弃）。
- 不改 SERIAL 页的发送路径，也不改 AUTO CMD 的编码（TX 仍按原样发）。
- 不改日志文件的整体结构（只是内容里不再出现控制序列）。
- 不改右栏、PING、任务统计逻辑（除匹配用的缓冲来源）。

## 5. 前端方案

### 5.1 列单元格模型

现在的 `let rxLineChars: string[]`（`App.vue:978`）改为按**列**存的网格：

```ts
// 一格一列。宽字符占 2 列：左格存字符与样式，右格是宽度占位（ch === ''）。
type RxCell = { ch: string; fg: number; bold: boolean; inverse: boolean; cont: boolean };
let rxLineCells: RxCell[] = [];
let rxLineCursor = 0;                                   // 列光标
let rxStyle = { fg: -1, bold: false, inverse: false };  // 当前 SGR 态
```

- `charWidth(ch)`：0（组合符号 / 变体选择符 / ZWJ）、2（East-Asian Wide/Fullwidth、emoji 主区）、1（其余）。判定用一张本地区间表，不引入依赖。
- `rxLineText()` 跳过 `cont` 格拼成字符串；`clampLineText` 仍只裁文本。
- 写字符（`putCell(ch)`）：
  - 若光标落在某个宽字符的右格（`cont`）上，先把它的左格抹成空格 → 光标回到左格再写；
  - 宽度 2 的字符左格存字符、右格存 `cont`；写完后光标 += 宽度；
  - 写到行尾之外时按需补空格（保持列号与实际列对齐）。
- 退格（`\b` / `\x7f`）：**只把光标左移 1 列**，不直接删字符 —— 终端的擦除靠 `\b 空格 ESC[K` 这一串完成（`\b` 退、空格覆盖、`ESC[K` 把后面的残渣截掉）。这样一次退格绝不会把宽字符削成半个；`say "你好\b\b"` 只移动光标，文本仍是 `你好`。
- 光标左移（`ESC[nD`）后若落在宽字符的右格（`cont`），再左移一列（`alignCursor`），否则写字符会把宽字符劈成两半。后端 `vttext.go` 与前端必须给出同一个结果。
- `syncRxPendingLine` / `finishRxLine` / `appendLogLine` 的文本逻辑不变，只是取文本的入口换成 `rxLineText()`。
- `MAX_LOG_LINE_CHARS` 超限裁剪时，按整字符边界删（整段宽字符一起删），光标同步平移。

### 5.2 解析器

新增 `vtFeed(text: string)`（替换 `pushRxChunk` 的逐字符循环），状态机三态：`ground` / `esc` / `csi`。

- `ground`：`\n` → `finishRxLine()`；`\r` → 光标 0；`\b` 或 `\x7f` → **光标左移一列**（不删字符，擦除交给随后的空格与 `ESC[K`）；`\t` → 光标补到下一个 8 的倍数（超出按空格补齐）；`\x1b` → 进 `esc`；其它 `<0x20` 丢弃；可打印字符按 `putCell` 覆盖或追加（带当前 `rxStyle` 快照）。
- `esc`：`[` → `csi`；`]` → `osc`（吞到 BEL 或 `ESC \`）；其它 → 回 `ground`（两个字符都丢）。
- `csi`：累积 `0x20-0x3f` 为参数串，遇到 `0x40-0x7e` 收尾并执行：
  - `m` → `applySgr(params)`；
  - `K`（0/默认=光标到行尾、1=行首到光标**含光标那一格**、2=整行）→ 擦除对应单元格（擦到的最后一格是宽字符右格时整字擦掉）；
  - `D` n → 光标左移 n（落在宽字符右格时再左移一格）；`C` n → 右移 n（超出行尾则补空格，光标钳在上限）；`G` n → 光标移到第 n 列；
  - 参数为 0 表示「移动 0 格」，只有参数缺省时才用默认值 1；
  - `J`（0/2）→ 清空当前行；`A`/`B`/`H`/`f`/`h`/`l` → 忽略（只把参数吞掉）；
  - 其它 → 忽略。
- OSC 与未识别的序列一律吞掉、不产生可见字符。这是"No garbage"的兜底：任何 `ESC` 开头的东西都不会漏成字面量。

### 5.3 渲染

`transcript` 里的行增加可选的 `segs?: { text: string; fg: number; bold: boolean; inverse: boolean }[]`。`finishRxLine` / `syncRxPendingLine` 在写文本的同时用 `buildSegs()` 把连续同样式的单元格合成一段。

模板里：

```html
<span v-for="(s, i) in line.segs" :key="i" class="rx-seg"
      :class="[s.fg >= 0 ? `rx-fg-${s.fg}` : '', s.bold ? 'is-bold' : '', s.inverse ? 'is-inv' : '']">{{ s.text }}</span>
```

没有 `segs` 的行（TX、`[CMD]`、`[PING]`、Hex dump）仍走 `{{ line.text }}`。

### 5.4 配色

在 `.rx-log` 上定义 16 个变量（xterm 默认调色板的浅色版）：

`.rx-fg-0 … .rx-fg-15 { color: var(--ansi-N) }`，另加 `.is-bold { font-weight: 600 }`、`.is-inv { background: currentColor; color: var(--card) }`。

暗色皮肤（Cyberpunk / AI-Native）在各自 `[data-skin=...]` 块里覆盖 `--ansi-*` 的暗底版本。默认色（`fg = -1`）沿用 `.rx-line.is-rx` 的 `--text-main`。

### 5.5 Hex 视图

Hex 视图不跑解析器：`emitHexDump(bytes)` 直接把 `formatData(bytes, true)` 的行 append 进 transcript，并把 `rxLineCells`/光标/SGR 复位，避免字节 dump 与文本行互相污染。

## 6. 后端方案

新增 `SerialMateX/vttext.go`：

```go
// vtText 把带终端控制序列的字节流还原成"屏幕上看到的纯文本"。
// 只实现行内效果：退格、回车、制表、光标左右移、擦除行/屏；SGR 只吞不记。
// 行按列存：宽字符占 2 列，退格按列走，与前端解析器同一套语义。
type vtText struct {
    line   []vtCell  // vtCell{ch rune; cont bool}
    cursor int
    out    strings.Builder
}
func (v *vtText) Write(data []byte) string   // 返回本次新增的纯文本（可能为空）
func (v *vtText) Reset()
func vtuRuneWidth(r rune) int                // 0/1/2，区间表与前端 charWidth 一致
```

- `feed` 改为：`plain := t.vt.Write(data)`；`t.rxBuf.WriteString(plain)`；写日志也用 `plain`（日志文件因此不再含 ESC 与 `[K`）。
- `clearRx()`、`reset()` 同时 `t.vt.Reset()`。
- `rxBuf` 16KB 截断保持，但改成按 rune 边界截断（顺带修掉现状按字节切会切碎 UTF-8 的隐患）。

语义与前端解析器逐条对齐（两处实现、同一套测试用例），保证"界面看到的"与"能匹配到的"一致。

## 7. 测试

Go（`SerialMateX/vttext_test.go`）：

| 用例 | 输入 → 期望 |
| --- | --- |
| 普通文本 | `"hello\r\n"` → `"hello\n"` |
| 退格 | `"ab\b \b"` → `"a "`（`\b` 只移光标，空格才是擦除）；`"abc\b\bX"` → `"aXc"` |
| 宽字符退格 | `"你好\b\b"` → `"你好"`（只移光标）；`"你好\b\b\x1b[K"` → `"你"`；`"中文\b\b  \x1b[K"` → `"中  "`（不能留下半个字） |
| 宽字符光标左移 | `"你好\x1b[1DX"` → `"你X "`；`"你好\x1b[3DX"` → `"X 好"`（落在右格时再退一格） |
| 宽字符覆盖 | `"你好\rA"` → `"A好"`（覆盖整个宽字符的第一列，右格被清） |
| 回车覆盖 | `"aaa\rbb"` → `"bba"` |
| CSI K 擦除 | `"abc\b \x1b[K"` → `"ab"`；`"abc\x1b[2K"` → `""` |
| CSI D/C | `"abc\x1b[2DXY"` → `"aXY"` |
| SGR 吞掉 | `"\x1b[01;31m\x1b[KWidth\x1b[m\x1b[K x2"` → `"Width x2"` |
| OSC 吞掉 | `"\x1b]0;title\x07ok"` → `"ok"` |
| 未识别 CSI | `"\x1b[5Aok"` → `"ok"` |

任务层（`SerialMateX/task_ping_test.go` 或新 `task_rxmatch_test.go`）：

- `TestTaskRxMatchIgnoresAnsiColors`：RX 命令期望 `Width x2`，`taskSendHook` 后喂 `"\x1b[01;31m\x1b[KWidth\x1b[m\x1b[K x2\r\n"` → 该轮 `complete == true`。
- `TestTaskLogHasNoEscapeBytes`：`SaveLog=1` 跑一轮 → 日志里不含 `\x1b` 与 `[K`。

前端（CDP 探针 `.tools/probe-ansi.js`）：

- 注入 `serial-data`：`"\x1b[01;31m\x1b[KWidth\x1b[m\x1b[K x2\r\n"` → DOM 里 `.rx-line` 文本为 `Width x2`，且第一段 `.rx-fg-1`（红）生效、`color` 计算值不是默认文本色。
- 注入 `"abc\b \x1b[K"` → 行文本为 `"ab"`，没有 `[K`、没有多余空格。
- 注入 `"你好\b\b"` → 行文本 `"你"`（不是半个字、也不是空行）；注入 `"你好\b\bX"` → `"你X"`。
- 注入 `"\x1b]0;title\x07done\r\n"` → 行文本 `done`。

## 8. 风险与兼容

- **日志内容变化**：`.log` 里不再有 ESC 与 `[K`。这是改进，但如果有下游脚本依赖原文，需要说明（目前没有）。
- **`\t` 对齐**：制表按 8 列补空格，与大多数终端一致；行宽变化会让旧日志的制表看起来不同。
- **颜色只到 16 色**：`38;5`/`38;2` 被解析但按默认色显示，避免实现 256 色/真彩色映射表。若用户后续需要再补。
- **两处实现一致性**：前端 TS 与后端 Go 各一份状态机 + 一份宽度表，靠同一张用例表约束；任何一侧新增序列或改宽度规则必须同时改另一侧，写在 `## Review Focus` 里。
- **歧义宽度字符**（`±`、`°`、制表框线 `─│` 等 East-Asian Ambiguous）一律按 1 列处理。如果被测设备所在 locale 把它们当 2 列，删到这些字符时仍可能错位半格 —— 这是终端世界的既有分歧，不追求解决，先在实机上确认没有踩到。
- **不改发送路径**：用户敲键盘发出去的内容仍然按原样（0x7F 等）发，不因为显示层能解析就不发。

## 9. 交付顺序

1. 本设计批准 → 写实现计划（前端解析器 + 后端 vtText + 测试）。
2. 再写「命令测试开关 + 供电设备标签」的实现计划（设计已于 2026-11-22 批准）。
3. 两份计划合到同一条分支（当前 `feat/task-power-serial` 已合入 main，可从 main 新建 `feat/terminal-sequences`），实现、验收、构建 exe 后交用户实机复测。