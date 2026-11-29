# RX MONITOR 换成真正的终端内核（xterm.js）

日期：2026-11-29
状态：待批准

## 1. 意图与起因

用户用 SerialMateX 的串口连 Linux 板子，在板子上跑 `minicom`、`top` 这类全屏（ncurses）
程序时，接收区画出来是花的：文字重叠、字间夹杂碎块（见 `debug/4.jpg`）。用户的要求是
**能看清也能操作**——方向键能在菜单里走、能进 minicom 的设置页改东西。

现状：接收区是"按行"的伪终端。`SerialMateX/frontend/src/App.vue` 的 `vtFeed` 与后端
`SerialMateX/vttext.go` 只实现了 `\n`/`\r`/`\b`、`ESC[K`、`ESC[D/C/G`、SGR 颜色，
没有二维屏幕。ncurses 全靠 `ESC[行;列H` 把光标挪到指定位置重画，这些序列被当成正文吞掉，
于是界面糊成一团。

## 2. 目标 / 非目标

目标：

- 接收区能正确渲染 ncurses 全屏程序（备用屏、光标定位、清屏、插/删行、滚动区域、256 色）。
- 键盘能操作这些程序：方向键、Home/End、PgUp/PgDn、Tab、Esc、F1–F12、Ctrl/Alt 组合
  原样转发给设备。
- 回滚可查、可选区复制。
- 原有能力不退化：Hex 视图、清空、字节计数、任务运行时的 `[TX …]` / `[RX 命中 …]`
  标记、随皮肤变色、点击接收区直接键入。

非目标：

- 不做 24 位真彩之外的扩展（xterm 自带，我们不额外配）。
- 不改后端 `vtText` 的 RX 判定语义（见 §9 风险）。
- 不在本轮做搜索（第 3 项需求单独做，但会复用同一个内核）。

## 3. 方案对比

| 方案 | 说明 | 结论 |
|---|---|---|
| **A. 全面换成 xterm.js** | 接收区只留一套渲染，二维屏幕/备用屏/回滚/选区/鼠标全自带 | **选定** |
| B. 行视图 + 终端视图双轨 | 保留现有行视图，另加一个终端视图 | 淘汰：两套渲染并存，行为与状态容易分叉 |
| C. 自研二维网格 | 不引依赖 | 淘汰：要补全 CUP/CUU/ED/IL/DL/备用屏/滚区，且永远追不上 ncurses 的边角 |

用户已选 A。

## 4. 约束

- 依赖从 npmmirror 装：`registry.npmjs.org` 在本机不可达，`registry.npmmirror.com` 可用。
- 版本：`@xterm/xterm@6.0.0`、`@xterm/addon-fit@0.11.0`（搜索用的 `@xterm/addon-search@0.16.0`
  留到第 3 项再加）。三者均为 MIT。
- 前端构建仍是 Vite 6 + Vue 3 + TypeScript，不改构建配置。
- 界面文案中文；终端字体 `Cascadia Mono`，与现有 `.rx-log` 一致。

## 5. 设计

### 5.1 依赖与挂载

```
npm i @xterm/xterm@6.0.0 @xterm/addon-fit@0.11.0 --registry=https://registry.npmmirror.com
```

`App.vue` 顶部 `import '@xterm/xterm/css/xterm.css'`，`import { Terminal } from '@xterm/xterm'`，
`import { FitAddon } from '@xterm/addon-fit'`。

新增 `const termHost = ref<HTMLDivElement | null>(null)`、`let term: Terminal | null = null`、
`const fitAddon = new FitAddon()`。`onMounted` 里 `term = new Terminal({...})`、`term.loadAddon(fitAddon)`、
`term.open(termHost.value)`、`fitAddon.fit()`；`onUnmounted` 里 `term?.dispose()`。

模板里把现在的 `.rx-log` div（`App.vue:2934-2950`）换成：

```html
<div v-show="!showHex" ref="termHost" class="rx-term custom-scrollbar" @mousedown="focusTerm"></div>
```

Hex 视图（`.rx-text` textarea）保持不变。

### 5.2 终端选项

```ts
{
  fontFamily: "'Cascadia Mono', Consolas, monospace",
  fontSize: 12.5,
  lineHeight: 1.35,
  cursorBlink: true,
  scrollback: 5000,
  // 只发 LF 的 MCU（printf("x\n")）按今天行视图的语义处理：换行并回到行首，
  // 否则真终端会让它阶梯缩进，属于可见的行为退化。
  convertEol: true,
  allowTransparency: false,
  theme: themeFromCssVars(),
  rightClickSelectsWord: false,
}
```

`themeFromCssVars()` 读 `.app-root` 上的 `--bg-main`、`--text-main`、`--col-primary`、
`--ansi-0` … `--ansi-15`，生成 xterm 的 `theme` 对象。切皮肤（`applySkin`）后重新赋值
`term.options.theme = themeFromCssVars()`；深色皮肤（cyberpunk / ai-native）沿用现有的暗底
ANSI 调色板。

### 5.3 数据通路

`processIncomingBatch`（`App.vue:1811`）里：

- 保留：`parseAndPlot`、`rawDataBuffer`（Hex 用）、`rxCount` 累加。
- 替换：`receivedData` 文本拼接、`lineDecoder`、`vtFeed`、`transcript`、`appendLogLine`、
  `syncRxPendingLine`、`finishRxLine` 以及配套的 `rxLineCells`/`rxLineCursor`/`rxStyle`/
  `rxLineBuffer`/`rxCursor`/`rxCaret*` 全部删除。
- 新增：`term?.write(new Uint8Array(consolidatedBytes))` —— xterm 自己处理 UTF-8 解码与
  控制序列，跨分片的半个字符也由它内部缓冲。

收到的字节同时喂给终端；Hex 视图仍由 `rawDataBuffer` 生成（切换 Hex 时把终端隐藏、
`formatted` 重建，切回来不需要重放——终端自己留着屏幕）。

### 5.4 键盘

`term.onData(d => sendRaw(d))`：方向键/Tab/F1–F12/Ctrl/Alt 由 xterm 生成正确序列，
不再需要手写 `ESC_KEYS`。

**不做本地回显**（用户 2026-11-29 决定）：默认只用在会回显的设备上，屏幕上的字符由设备
回显产生；这样 `minicom` 之类的全屏程序也不会和我们补画的字打架。真遇到不回显的设备，
输入区就是"看不见自己打的字"，由用户自己决定要不要接在带回显的程序后面。

粘贴：`term.attachCustomKeyEventHandler` 里拦截 Ctrl+V / Ctrl+Shift+V，走现有的
「粘贴并发送」路径（与今天一致）；其余组合交给 xterm。

复制：xterm 的选区不是浏览器原生选区，所以 `Ctrl+Shift+C` 与「有选区的 `Ctrl+C`」都由我们
写剪贴板（`term.getSelection()`），只有**没有选区**的 `Ctrl+C` 才交给 xterm 发 `\x03`。

Enter：由 `attachCustomKeyEventHandler` 拦截，改走 `rxEnterBytes()`，让行尾设置（CR/LF/CRLF）
继续生效——xterm 默认只发 `\r`。

Hex 视图（`.rx-text`）保留自己的 `handleHexViewKey` 键位映射，不接终端的键盘通路。

焦点：点击终端即聚焦（xterm 自带 helper textarea），不再需要 `tabindex` 与 `@focus`。

### 5.5 会话标记（TX / RX 命中 / PING）

原来写进行视图的标记行改成写终端：

```ts
const writeNote = (text: string, color = 32) => {
  term?.write('\r\n' + `\x1b[2;${color}m${text}\x1b[0m` + '\r\n');
}
```

- 任务发出的命令：`[TX 21:10:33] AT+RST`（绿色）。
- RX 判定命中：`[RX 命中 21:10:33] 命令 3（RX "OK"）`（青色）。
- 使能命令发送成功：`[PWR …] 已发送使能命令`（黄色）。

前置 `\r\n` 保证标记不会接在设备半行后面。RX 标题栏加「显示会话标记」开关（默认开），
关掉后只写设备原始输出。

标记同时仍然写进日志文件（后端行为不变）。

**后端需要发事件**：`[RX 命中 …]`（`task.go:896`）与 `[PWR …]`（`task.go:636`）今天只
`appendMarkedLog` 写文件，前端收不到；`[TX …]` 已经有 `task-tx` 事件。因此新增
`app.go` 的 `emitTaskNote(at, text)` → 事件 `task-note`，`task.go` 里加 `noteHook`
（测试用），让这两类标记也能进终端。

### 5.6 清空与计数

`clearReceive()` 改成 `term?.reset()`（清屏 + 复位状态，包括备用屏），再清
`rawDataBuffer`、`rxCount`、`receivedData`。不再需要清 `transcript` 等。

### 5.7 尺寸

`FitAddon` + `ResizeObserver(termHost)`；面板折叠、窗口缩放、从 TASK 切回 SERIAL 时都
调 `fit()` 并 `term.scrollToBottom()`。`fit()` 前后加 `requestAnimationFrame` 避免布局未完成。

列数必须够 80（`minicom` 默认 80×24，ncurses 界面按 80 列画）：把 `main.go` 的
`MinWidth` 从 1200 提到 1280，实测最小窗口下 `term.cols >= 80`；低于这个宽度全屏程序会
折行，折行位置不受我们控制。

## 5.9 文件改动清单

- `SerialMateX/frontend/package.json`：两个 xterm 依赖（`addon-search` 留第 3 项需求）。
- `SerialMateX/frontend/src/App.vue`：删行视图整套状态与模板，新增终端挂载与事件接线。
- `SerialMateX/frontend/src/style.css`：无改动（`xterm.css` 从包内 import）。
- `SerialMateX/app.go` + `SerialMateX/task.go`：新增 `emitTaskNote` / `noteHook`（见 §5.5）。
- `SerialMateX/main.go`：`MinWidth` 1200 → 1280（见 §5.7）。
- `SerialMateX/task_note_test.go`：新增，断言命中标记会推事件。
- 样式：`.rx-term { flex: 1 1 auto; min-height: 0; padding: 6px 0 6px 10px; }` +
  `.rx-term .xterm-viewport { background: transparent !important; }` 让皮肤底色透出来。

## 6. 兼容与迁移

- 本地没有任何持久化数据依赖行视图；`config\` 里的配置不受影响。
- `MAX_LOG_LINES` / `MAX_LOG_LINE_CHARS` / `RX_MAX_COLS` 这些行视图常量随行视图一起删除；
  回滚深度改由 `scrollback: 5000` 决定。
- Hex 视图不变，`MAX_BUFFER_SIZE` 仍按 1 MB 截断。

## 7. 测试计划

探针 `.tools/probe-term.js`（CDP + Wails 桩，复用 `cdp-shot.js` 的 `STUB`）：

1. 注入 `\x1b[2J\x1b[H` + 带 SGR 的文本 → 通过 `term.buffer.active` 断言行内容与颜色属性。
2. 注入 `\x1b[?1049h` → `term.buffer.active.type === 'alternate'`；`\x1b[?1049l` → 回到 `normal`。
3. 光标定位：写入 `\x1b[3;5HX` 后第 3 行第 5 列是 `X`。
4. 键盘：按 `↑` / `Tab` / `F1` / `Ctrl+C` → `__sent` 里分别是 `\x1b[A` / `\t` / `\x1bOP` / `\x03`。
5. 键盘不改写屏幕：桩不回显时键入 `a`，`__sent` 有 `a`，屏幕内容不变（回显交给设备）。
6. 清空：`clearReceive` 后 `buffer.active.length` 回到 1 行且 `rxCount === 0`。
7. 换肤：切 cyberpunk 后 `term.options.theme.background` 与 `--bg-main` 一致。
8. 会话标记：注入 `task-tx` 事件后终端里出现 `[TX ` 且带绿色 SGR。

同时保留并回归：`probe-cmdtest`、`probe-devmodal`、`probe-numlock`。
`probe-ansi.js` 与 `probe-rxedit.js` 删除（它们断言的是被替换掉的行视图）。

手工验收：真机连 Linux 板子跑 `minicom`，能进配置菜单、方向键可走、改完保存退出不花屏。

## 8. 风险与已知限制

- 包体增大：xterm + fit 约 250 KB 未压缩（gzip 后约 90 KB）。
- 全屏程序的输出与 RX 判定口径仍然不同：后端 `vtText` 是按行文本，ncurses 界面文字
  可能散在不同行/列，`RX` 命令的匹配在这种场景下不可靠（本轮不解决，README 里写明）。
- 终端把 ESC 序列吃掉后，`receivedData` 文本不再存在，Hex 视图与文本视图内容不再一致
  （Hex 永远看原始字节，这正是它的用途）。
- 老浏览器/WebView2 版本过旧可能缺 `ResizeObserver`；WebView2 Evergreen 已含。
- 设备不回显时输入不可见：按用户决定不做本地回显，这类设备不在支持范围内。

## 9. 留给实现者的决定

- 「显示会话标记」开关的默认值与是否需要落进 `ui_config.ini`（本文件：默认开、不落盘）。
- `scrollback` 取 5000 还是 2000（本文件：5000，够回溯又不至于吃内存）。
- 是否给终端加「字号 +/-」快捷操作（本文件：不做）。