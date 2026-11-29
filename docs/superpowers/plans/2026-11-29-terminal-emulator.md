# RX MONITOR 换成 xterm 终端 实施计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 把 RX MONITOR 的文本视图从「按行伪终端」换成 xterm.js 真终端，使 `minicom`/`top` 这类全屏程序能正确显示并被键盘操作。

**Architecture:** 前端只保留一套文本渲染：`<div ref="termHost">` + xterm `Terminal`，接收字节直接 `term.write(Uint8Array)`，键盘由 `term.onData` 原样转发给串口。行视图（`transcript`/`vtFeed`/`rxLineCells`/`rxCaret*`）整套删除，Hex 视图与 `rawDataBuffer` 保留。后端只加一个「会话标记」事件，让 `[RX 命中]` / `[PWR]` 这类只写日志的标记也能进终端。

**Tech Stack:** Vue 3 + TypeScript + Vite 6；`@xterm/xterm@6.0.0`、`@xterm/addon-fit@0.11.0`（MIT）；Go/Wails 后端；CDP 探针作为前端测试。

**Spec:** `docs/superpowers/specs/2026-11-29-terminal-emulator-design.md`

## Global Constraints

- 依赖只能从 npmmirror 装：`--registry=https://registry.npmmirror.com`（`registry.npmjs.org` 在本机不可达）。
- 版本锁死：`@xterm/xterm@6.0.0`、`@xterm/addon-fit@0.11.0`；本轮不引入 `addon-search`（留第 3 项需求）。
- 不做本地回显：屏幕字符全部来自设备回显（用户 2026-11-29 决定）。
- 界面文案与代码注释用中文；`SerialMateX/frontend/src/App.vue` 与其它中文文件只能用 Edit/Write 工具改，禁止 PowerShell `Set-Content`。
- 不改 Vite 构建配置；`xterm.css` 从包内 import。
- 前端改名/改结构后，`npm run build` 必须通过，Go 三包测试必须保持 `PASSED`。
- 构建命令：前端 `cd SerialMateX\frontend; $env:TEMP=$env:TMP="<ws>\.tools\tmp"; npm run build`；exe `cd SerialMateX; $env:GOFLAGS='-mod=mod'; $env:GOPROXY='https://goproxy.cn,direct'; go build -tags "desktop,production" -ldflags "-w -s -H windowsgui" -o build\bin\SerialMateX.exe .`。
- 测试命令：`powershell -NoProfile -ExecutionPolicy Bypass -File .tools\gotest.ps1 -Run all`（三包）。
- 探针运行时固定用：静态服务 `node .tools\serve-dist.js "<ws>\SerialMateX\frontend\dist" 5201`（必须绝对路径）+ headless Edge CDP `http://127.0.0.1:9223`。

## Review Focus

1. **只发 LF 的设备**（MCU 里 `printf("x\n")`）：屏幕应换行且回到行首，不能阶梯缩进 ⇒ Task 2。
2. **最小窗口宽度下的列数**：1200px 窗口时 80 列 ncurses 界面不能被折行 ⇒ Task 1。
3. **粘贴含中文/多行**：不能双份、不能吞字符、每行之间要回车 ⇒ Task 3。
4. **选区复制与 Ctrl+C**：有选区时复制、不发 `0x03`；无选区时 `0x03` 照发 ⇒ Task 3。
5. **任务运行中的高频输出**：持续写入时不阻塞界面，`[TX]` 标记不能接在设备半行后面 ⇒ Task 4。

---

### Task 1: 挂载 xterm 终端并保住 80 列

**Files:**
- Modify: `SerialMateX/frontend/package.json`（新增两个依赖）
- Modify: `SerialMateX/frontend/src/App.vue`（import、`termHost`/`term`、`onMounted`/`onUnmounted`、`.rx-term` 样式、把 `.rx-log` 分支换成 `.rx-term`）
- Modify: `SerialMateX/main.go:40`（`MinWidth`）
- Create: `.tools/probe-term.js`

**Interfaces:**
- Produces: `term: Terminal | null`、`termHost: Ref<HTMLDivElement | null>`、`fitAddon: FitAddon`、`window.__rxTerm = term`（给探针读 `cols/buffer/options`，桌面应用无对外页面，可常驻）。
- Produces: `.rx-term` 容器类名，后续任务只往里加行为。

- [ ] **Step 1: 安装依赖**

```powershell
cd SerialMateX\frontend
npm i @xterm/xterm@6.0.0 @xterm/addon-fit@0.11.0 --registry=https://registry.npmmirror.com
```

预期：`package.json` 出现 `"@xterm/xterm": "^6.0.0"`、`"@xterm/addon-fit": "^0.11.0"`。

- [ ] **Step 2: 写探针的挂载断言（先红）**

新建 `.tools/probe-term.js`，骨架复用 `require('./cdp-shot.js').STUB`（Wails 桩）与 `cdp-eval.js` 的连接方式。本任务只加第一组：

```js
// probe-term.js 结构：build 页面 → 执行断言 → 打印 { allPass, checks }
checks.push(await check('终端已挂载', async () => {
  const has = await evalInPage('!!document.querySelector(".rx-term .xterm-screen")');
  const cols = await evalInPage('window.__rxTerm ? window.__rxTerm.cols : 0');
  return { ok: has && cols > 0, detail: { has, cols } };
}));
checks.push(await check('最小窗口仍有 80 列', async () => {
  await setViewport(1200, 820);
  await sleep(400);
  const cols = await evalInPage('window.__rxTerm.cols');
  return { ok: cols >= 80, detail: { cols } };
}));
```

- [ ] **Step 3: 跑探针确认失败**

Run: `node .tools\probe-term.js http://127.0.0.1:9223 http://127.0.0.1:5201/`
Expected: FAIL —— `.rx-term` 不存在、`window.__rxTerm` 为 `undefined`。

- [ ] **Step 4: 在 `App.vue` 里挂载终端**

- import 区加：`import '@xterm/xterm/css/xterm.css'`、`import { Terminal } from '@xterm/xterm'`、`import { FitAddon } from '@xterm/addon-fit'`。
- 状态：`const termHost = ref<HTMLDivElement | null>(null)`、`let term: Terminal | null = null`、`const fitAddon = new FitAddon()`。
- `onMounted` 末尾（已有异步初始化之后）加 `mountTerminal()`；`onUnmounted` 加 `term?.dispose(); term = null`。
- 新增 `const mountTerminal = () => { if (!termHost.value || term) return; term = new Terminal({ fontFamily: "'Cascadia Mono', Consolas, monospace", fontSize: 12.5, lineHeight: 1.35, cursorBlink: true, scrollback: 5000, convertEol: true, allowTransparency: false, theme: themeFromCssVars() }); term.loadAddon(fitAddon); term.open(termHost.value); fitAddon.fit(); (window as any).__rxTerm = term; new ResizeObserver(() => requestAnimationFrame(() => fitAddon.fit())).observe(termHost.value); }`。
- `themeFromCssVars()` 先返回最小实现：`{ background: cssVar('--bg-main'), foreground: cssVar('--text-main'), cursor: cssVar('--col-primary') }`（`cssVar` 读 `getComputedStyle(document.querySelector('.app-root')).getPropertyValue(name).trim()`；Task 5 再补 ANSI 16 色）。
- 模板：把 `App.vue` 的 `<div v-else-if="!showHex" ... class="rx-log custom-scrollbar">…</div>` 整块换成 `<div v-show="!showHex" ref="termHost" class="rx-term custom-scrollbar"></div>`。
- 样式：`.rx-term { flex: 1 1 auto; min-height: 0; padding: 6px 0 6px 10px; }` 与 `.rx-term .xterm-viewport { background: transparent !important; }`。

- [ ] **Step 5: 提高最小窗口宽度到 80 列**

`SerialMateX/main.go:40` `MinWidth: 1200` → `MinWidth: 1280`，注释追加「中间栏至少 80 列（minicom 默认 80×24），低于此宽度全屏程序会折行」。

- [ ] **Step 6: 重新构建并跑探针**

Run: `cd SerialMateX\frontend; $env:TEMP=$env:TMP="<ws>\.tools\tmp"; npm run build`（预期 `✓ built`）
再跑 Step 3 的探针命令。Expected: PASS，`终端已挂载 {has:true, cols:~90}`、`最小窗口仍有 80 列 {cols:>=80}`。

- [ ] **Step 7: 提交**

```bash
git add SerialMateX/frontend/package.json SerialMateX/frontend/package-lock.json SerialMateX/frontend/src/App.vue SerialMateX/main.go
git commit -m "feat(rx): 用 xterm 挂载终端视图，最小窗口保证 80 列"
```

---

### Task 2: 数据通路切到终端，删除行视图

**Files:**
- Modify: `SerialMateX/frontend/src/App.vue`（`processIncomingBatch`；删除 `transcript`/`vtFeed`/`pushRxChunk`/`appendLogLine`/`rxLineCells`/`rxLineCursor`/`rxStyle`/`rxCaret*`/`rxLineBuffer`/`rxCursor`/`applyLineEdit`/`insertAtCursor`/`colWidthOf`/`rxSendQueue`/`charWidth`/`applyTerminalChars`/`clampLineText`/`MAX_LOG_LINES`/`MAX_LOG_LINE_CHARS`/`RX_MAX_COLS`/`lineDecoder`/`RX_HINT` 的行视图部分）
- Modify: `.tools/probe-term.js`（新增断言）

**Interfaces:**
- Consumes: Task 1 的 `term`、`termHost`。
- Produces: `writeTermBytes(bytes: number[]): void`（内部 `term?.write(new Uint8Array(bytes))`），后续任务与测试都通过它写屏幕。

- [ ] **Step 1: 写失败的断言**

`.tools/probe-term.js` 增加：

```js
checks.push(await check('RX 字节进终端', async () => {
  // 桩里 __events['serial-data'] 与真实事件同构
  await evalInPage(`window.__events['serial-data']([104,101,108,108,111,13,10])`); // "hello\r\n"
  await sleep(400);
  const line = await evalInPage('window.__rxTerm.buffer.active.getLine(0).translateToString(true)');
  return { ok: line.trim() === 'hello', detail: { line } };
}));
checks.push(await check('只发 LF 也回行首', async () => {
  await evalInPage(`window.__events['serial-data']([97,10,98])`); // "a\n b"
  await sleep(400);
  const l1 = await evalInPage('window.__rxTerm.buffer.active.getLine(1).translateToString(true)');
  return { ok: l1.trim() === 'b', detail: { l1 } };
}));
checks.push(await check('清空复位', async () => {
  await evalInPage('document.querySelector(".clear-btn").click()');
  await sleep(300);
  const rows = await evalInPage('window.__rxTerm.buffer.active.length');
  const count = await evalInPage('document.querySelector(".count-pill").textContent');
  return { ok: rows === 1 && /^0\s*Bytes/.test(count.trim()), detail: { rows, count } };
}));
checks.push(await check('备用屏可进出', async () => {
  await evalInPage(`window.__events['serial-data']([27,91,63,49,48,52,57,104])`); // ESC[?1049h
  await sleep(300);
  const alt = await evalInPage('window.__rxTerm.buffer.active.type');
  await evalInPage(`window.__events['serial-data']([27,91,63,49,48,52,57,108])`);
  await sleep(300);
  const normal = await evalInPage('window.__rxTerm.buffer.active.type');
  return { ok: alt === 'alternate' && normal === 'normal', detail: { alt, normal } };
}));
```

- [ ] **Step 2: 跑探针确认失败**

Expected: FAIL —— 屏幕仍是空的（RX 数据还喂给已删除的行视图/`receivedData`）。

- [ ] **Step 3: 改 `processIncomingBatch`（`App.vue:1811`）**

```ts
// 1. 绘图解析 + Hex 缓冲保持不动
parseAndPlot(consolidatedBytes);
rawDataBuffer.value.push(...consolidatedBytes);
if (rawDataBuffer.value.length > MAX_BUFFER_SIZE) {
  rawDataBuffer.value.splice(0, rawDataBuffer.value.length - MAX_BUFFER_SIZE);
}
// 2. 终端：xterm 自己解码 UTF-8、自己处理控制序列与跨分片
writeTermBytes(consolidatedBytes);
// 3. Hex 视图的文本只在这一支维护
if (showHex.value) {
  receivedData.value += formatData(consolidatedBytes, true);
  if (receivedData.value.length > MAX_BUFFER_SIZE) {
    receivedData.value = receivedData.value.slice(-MAX_BUFFER_SIZE);
  }
}
rxCount.value += totalLen;
return totalLen;
```

新增 `const writeTermBytes = (bytes: number[]) => { term?.write(new Uint8Array(bytes)); }`。

- [ ] **Step 4: 删除行视图全部代码**

删除：`transcript`、`appendLogLine`、`clampLineText`、`charWidth`、`rxLineCells`/`rxLineCursor`/`rxStyle`/`rxOpenIdx`/`DEFAULT_STYLE`/`RxCell`/`RxStyle`/`RxSeg`/`LogLine`、`vtFeed` 及其状态与 `execCSI`/`eraseLine`/`applySgr`/`buildSegs`/`finishRxLine`/`syncRxPendingLine`/`rxLineText`/`trimRxLine`、`rxCaretIndex`/`rxCaretOn`/`rxCaretAtEnd`/`rxLineBuffer`/`rxCursor`/`rxInputFocused`/`applyLineEdit`/`insertAtCursor`/`colWidthOf`/`rxSendQueue`/`enqueueRxSend`、`ESC_KEYS`/`handleHexViewKey` 中只服务行视图的部分、`applyTerminalChars`、`MAX_LOG_LINES`、`MAX_LOG_LINE_CHARS`、`RX_MAX_COLS`、`lineDecoder`、`.rx-log` / `.rx-line` / `.rx-seg` / `.rx-caret` / `.rx-line--input` 的全部 CSS 与 `--ansi-*` 变量（Task 5 若需要会重新加回给 xterm 主题用）。
`clearReceive` 改为：`term?.reset(); rawDataBuffer.value = []; receivedData.value = ''; rxCount.value = 0;`。
`scrollToBottom` 改为 `term?.scrollToBottom()`。

- [ ] **Step 5: 构建并跑探针**

Expected: PASS，四条断言全绿；`npm run build` 无 TypeScript 报错（`vue-tsc` 由构建脚本执行）。

- [ ] **Step 6: 提交**

```bash
git commit -m "refactor(rx): 接收区改用 xterm 渲染，删除按行视图"
```

---

### Task 3: 键盘、粘贴、复制与 Enter

**Files:**
- Modify: `SerialMateX/frontend/src/App.vue`

**Interfaces:**
- Consumes: `sendRaw(text: string): Promise<boolean>`（`App.vue:2076`）、`rxEnterBytes(): string`（`App.vue:2096`）。
- Produces: `attachCustomKeyEventHandler` 的三个分支（Enter 覆盖、Ctrl+V 粘贴、Ctrl+Shift+C 复制），供 Task 6 的 README 键位表引用。

- [ ] **Step 1: 写失败的断言**

```js
checks.push(await check('方向键/Tab/F1/Ctrl+C 原样转发', async () => {
  await evalInPage('window.__rxTerm.focus()');
  const seqs = [];
  for (const key of ['ArrowUp', 'Tab', 'F1']) { await pressKey(key); }
  await pressKey('c', { ctrl: true });
  const sent = await evalInPage('window.__sent.map(b => Array.from(b).join(","))');
  return { ok: sent.slice(-4).join('|') === '27,91,65|9|27,79,80|3', detail: { sent } };
}));
checks.push(await check('Enter 走 EOL 设置', async () => {
  const before = await evalInPage('window.__sent.length');
  await pressKey('Enter');
  const last = await evalInPage('Array.from(window.__sent[window.__sent.length-1]).join(",")');
  return { ok: last === '13', detail: { before, last } };
}));
checks.push(await check('粘贴按行发送', async () => {
  await pasteText('a\r\nb');
  await sleep(300);
  const sent = await evalInPage('window.__sent.map(b => Array.from(b).join(","))');
  return { ok: sent.slice(-2).join('|') === '97,13|98', detail: { sent } };
}));
```

- [ ] **Step 2: 跑探针确认失败**

Expected: FAIL —— 键盘事件没有转发（屏幕上没有 `window.__sent` 新增）。

- [ ] **Step 3: 接键盘**

```ts
const mountTerminal = () => {
  /* …Task 1 的内容… */
  term.onData((data) => { void sendRaw(data); });
  term.attachCustomKeyEventHandler((e) => {
    if (e.type !== 'keydown') return true;
    if (e.key === 'Enter') { void sendRaw(rxEnterBytes()); return false; }
    if (e.ctrlKey && !e.shiftKey && (e.key === 'v' || e.key === 'V')) { void pasteFromClipboard(); return false; }
    if (e.ctrlKey && e.shiftKey && (e.key === 'c' || e.key === 'C')) { void copySelection(); return false; }
    if (e.ctrlKey && !e.shiftKey && (e.key === 'c' || e.key === 'C') && term?.hasSelection()) { void copySelection(); return false; }
    return true;
  });
};
```

- `pasteFromClipboard()`：读 `navigator.clipboard.readText()`，按 `/\r?\n/` 切段，段内 `sendRaw(seg)`，段间 `sendRaw(rxEnterBytes())`（复用现有 `onRxPaste` 的语义，函数体照搬）。
- `copySelection()`：`navigator.clipboard.writeText(term?.getSelection() ?? '')` 后 `term?.clearSelection()`。
- Hex 视图（`.rx-text` textarea）保留现有 `@keydown="onRxKeydown"`，`onRxKeydown` 只剩「Hex 视图的键位映射」这一条路径，删除与行视图相关的分支。

- [ ] **Step 4: 构建并跑探针**

Expected: PASS。

- [ ] **Step 5: 提交**

```bash
git commit -m "feat(rx): 终端接管键盘，Enter 跟随行尾设置，支持选区复制与粘贴发送"
```

---

### Task 4: 会话标记进终端（含后端事件）

**Files:**
- Modify: `SerialMateX/app.go`（新增 `emitTaskNote`）
- Modify: `SerialMateX/task.go`（`task.go:636`、`task.go:896` 两处标记同时发事件）
- Modify: `SerialMateX/frontend/src/App.vue`（监听 `task-note`、`writeNote`、标题栏开关）
- Test: `SerialMateX/task_note_test.go`

**Interfaces:**
- Produces（Go）：`func (a *App) emitTaskNote(at, text string)` 发事件 `task-note`，载荷 `map[string]string{"text": text, "time": at}`；无 `a.ctx` 时静默返回（与 `emitTaskTx` 同款）。
- Produces（前端）：`writeNote(text: string, color = 32): void`、`const showNotes = ref(true)`。

- [ ] **Step 1: 写失败的后端测试**

`SerialMateX/task_note_test.go`：

```go
// 命中标记既要写日志，也要推事件给界面。
func TestTaskEmitsNoteOnRxMatch(t *testing.T) {
	port := writeTaskFixtures(t, "[Task]\nSaveLog=1\nRunCount=1\nWaitSeconds=2\n", "RX ready 00\n", pwrFixture)
	var got []string
	noteHook = func(at, text string) { got = append(got, text) }
	defer func() { noteHook = nil }()
	// …启动任务、喂 "ready\r\n"、等结束…
	if !strings.Contains(strings.Join(got, "\n"), "RX 命中") { t.Fatalf("notes = %v", got) }
}
```

（`noteHook` 是 Task 4 在 `task.go` 里加的包级变量，签名 `func(at, text string)`，默认 `nil` 时走 `a.emitTaskNote`；测试靠它拿事件而不依赖 Wails 上下文。）

- [ ] **Step 2: 跑测试确认失败**

Run: `cd SerialMateX; go test -c -o ..\.tools\tmp\sm.test.exe .` → 预期编译失败 `undefined: noteHook`。

- [ ] **Step 3: 实现后端**

- `app.go` 新增 `emitTaskNote`（照抄 `emitTaskTx`，事件名 `task-note`）。
- `task.go` 新增 `var noteHook func(at, text string)` 与 `func (t *taskEngine) note(logPath, at, text string) { t.appendMarkedLog(logPath, text+"\n"); if noteHook != nil { noteHook(at, text) } else { t.app.emitTaskNote(at, text) } }`（`taskEngine` 上已有指向 `App` 的字段时按现有写法取；若没有，就在调用点就地判断）。
- 两处调用改为 `t.note(logPath, at, "[RX 命中 "+at+"] 命令 "+…+")`、`t.note(logPath, time.Now().Format("15:04:05"), "[PWR "+…+"] 已发送使能命令")`。

- [ ] **Step 4: 实现前端标记渲染**

```ts
const writeNote = (text: string, color = 32) => {
  if (!showNotes.value) return;
  term?.write('\r\n' + `\x1b[2;${color}m${text}\x1b[0m` + '\r\n');
};
```

- 改 `EventsOn("task-tx", …)`：保留原有 `taskConfig`/日志无关逻辑，改为 `writeNote('[TX ' + data.time + '] ' + data.text, 32)`。
- 新增 `EventsOn("task-note", (data) => writeNote('[' + data.time + '] ' + data.text, 36))`。
- 标题栏 `.bar-group` 末尾加 `button.switch`「会话标记」，`@click="showNotes = !showNotes"`（10px 小字，与现有 `.switch` 同款）。

- [ ] **Step 5: 跑测试与探针**

Run: `go test … -test.run TestTaskEmitsNoteOnRxMatch` → PASS；`.tools/probe-term.js` 增加断言：

```js
checks.push(await check('标记行带颜色且独立成行', async () => {
  await evalInPage(`window.__events['task-tx']({ text: 'AT+RST', time: '21:10:33' })`);
  await sleep(400);
  const all = await evalInPage('Array.from({length: window.__rxTerm.buffer.active.length}, (_, i) => window.__rxTerm.buffer.active.getLine(i).translateToString(true)).join("\\n")');
  return { ok: /^\s*\[TX 21:10:33\] AT\+RST\s*$/m.test(all), detail: { all: all.slice(-200) } };
}));
```

Expected: PASS。

- [ ] **Step 6: 提交**

```bash
git commit -m "feat(task): 命中与使能标记推送到终端，RX 区可关闭会话标记"
```

---

### Task 5: 皮肤主题与滚动

**Files:**
- Modify: `SerialMateX/frontend/src/App.vue`（`themeFromCssVars` 补 ANSI 16 色；`applySkin` 里刷新主题；`fit()` 时机）

**Interfaces:**
- Consumes: 现有皮肤 CSS 变量（`--bg-main`、`--text-main`、`--col-primary`、`--col-error`）。
- Produces: `themeFromCssVars(): ITheme`（16 色映射表写死为 Bench 浅色板与 Cyberpunk/AI-Native 暗色板两份，按 `--bg-main` 亮度选择）。

- [ ] **Step 1: 写失败的断言**

```js
checks.push(await check('皮肤决定终端配色', async () => {
  const bg = await evalInPage('getComputedStyle(document.querySelector(".app-root")).getPropertyValue("--bg-main").trim()');
  const themed = await evalInPage('window.__rxTerm.options.theme.background');
  return { ok: sameColor(bg, themed), detail: { bg, themed } };
}));
checks.push(await check('换肤后主题跟着变', async () => {
  await evalInPage('window.__events && document.querySelector(".icon-btn--more") && 0'); // 打开换肤面板由现成探针辅助
  await applySkinById('cyberpunk');
  await sleep(500);
  const themed = await evalInPage('window.__rxTerm.options.theme.background');
  const bg = await evalInPage('getComputedStyle(document.querySelector(".app-root")).getPropertyValue("--bg-main").trim()');
  return { ok: sameColor(bg, themed), detail: { bg, themed } };
}));
checks.push(await check('滚到最新', async () => {
  for (let i = 0; i < 300; i++) await evalInPage(`window.__events['serial-data'](Array.from("line${'${i}'}\\r\\n").map(c=>c.charCodeAt(0)))`);
  const atBottom = await evalInPage('window.__rxTerm.buffer.active.viewportY + window.__rxTerm.rows >= window.__rxTerm.buffer.active.length - 1');
  return { ok: atBottom, detail: { atBottom } };
}));
```

- [ ] **Step 2: 跑探针确认失败**（主题只有三项、`background` 与 `--bg-main` 不相等或切肤后不刷新）

- [ ] **Step 3: 实现**

- `themeFromCssVars()` 返回完整 `ITheme`：`background/foreground/cursor/cursorAccent/selectionBackground` + `black…brightWhite` 16 色；暗色判断 `parseFloat(luminance) < 0.5` → 用暗色板。
- `applySkin(id)` 末尾加 `if (term) term.options.theme = themeFromCssVars();`（在 `localStorage.setItem` 之后、`showSkinPanel = false` 之前）。
- `fit()` 时机：面板折叠切换（`txOpen`）、窗口 `resize`、`mode` 从 TASK 切回 SERIAL 三处都调 `requestAnimationFrame(() => { fitAddon.fit(); term?.scrollToBottom(); })`。

- [ ] **Step 4: 构建并跑探针** → PASS

- [ ] **Step 5: 提交**

```bash
git commit -m "feat(rx): 终端配色跟随皮肤，尺寸变化自适应"
```

---

### Task 6: 验收、文档与清理

**Files:**
- Modify: `README.md`（RX 视图说明、键位表、最小窗口宽度）
- Modify: `SerialMateX/README.md`（同上，供使用者查阅）
- Delete: `.tools/probe-ansi.js`、`.tools/probe-rxedit.js`
- Modify: `.superpowers/sdd/…/progress.md`（若沿用上一轮的 SDD 账本目录，则新建本轮账本）

- [ ] **Step 1: 回归全部探针**

Run（四个都要跑）：
- `node .tools\probe-term.js http://127.0.0.1:9223 http://127.0.0.1:5201/` → `allPass: true`
- `node .tools\probe-cmdtest.js …` → `allPass: true`
- `node .tools\probe-devmodal.js …` → `allPass: true`
- `node .tools\probe-numlock.js …` → `allPass: true`

- [ ] **Step 2: 跑 Go 测试**

Run: `powershell -NoProfile -ExecutionPolicy Bypass -File .tools\gotest.ps1 -Run all`
Expected: `PASSED: serial-assistant, serial-assistant/pkg/jlink, serial-assistant/pkg/updater`。

- [ ] **Step 3: 改文档**

`README.md` 与 `SerialMateX/README.md`：接收区描述改成「终端视图（xterm）：支持全屏程序、回滚 5000 行」；键位表改为「Ctrl+Shift+C 复制选区、Ctrl+C 有选区复制/无选区发 0x03、Ctrl+V 粘贴并发送、Enter 跟随行尾设置」；补一句「最小窗口 1280×820，低于此宽度全屏程序会折行」。

- [ ] **Step 4: 重建 exe 并冒烟**

Run: 构建命令（见 Global Constraints）后：
`$p=Start-Process .\SerialMateX\build\bin\SerialMateX.exe -PassThru; Start-Sleep 4; -not $p.HasExited`
Expected: `True`；随后关掉该进程。

- [ ] **Step 5: 提交**

```bash
git add -A
git commit -m "docs(rx): 说明终端视图与键位，删除行视图时代的探针"
```

---

## Self-Review

- 覆盖：spec §5.1/5.2→Task 1；§5.3→Task 2；§5.4→Task 3；§5.5（含后端 `task-note`）→Task 4；§5.6→Task 2；§5.7（含 MinWidth 1280）→Task 1/5；§5.9 文件清单与 §7 测试→各任务 + Task 6。
- 命名一致性：`writeTermBytes` / `writeNote` / `themeFromCssVars` / `noteHook` / `emitTaskNote` / `task-note` 全文一致。
- Review Focus 五条各自有对应任务（1→Task 2，2→Task 1，3/4→Task 3，5→Task 4）。