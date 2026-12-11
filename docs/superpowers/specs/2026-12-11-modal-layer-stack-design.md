# 弹层层级与关闭行为统一（设计）

日期：2026-12-11
状态：待批准
规模：小改动（单文件为主）

## 背景 / 问题

弹窗套弹窗时，后打开的弹窗会被先打开的盖住，导致无法操作。用户实际路径：

1. 双击左栏 TASK SETTINGS 摘要 → 打开「任务设置」弹窗（`App.vue` 模板 3769 行）；
2. 在弹窗里点「编辑设备参数」→ 打开「编辑设备参数」弹窗（`App.vue` 3361 行）；
3. 后者排在 DOM 更前面，而两者都是 `.modal-backdrop`、`z-index: 50`，同层级由 DOM 顺序决定上下 —— 任务设置盖住了设备参数弹窗。

同类隐患：设备设置弹窗（3640 行）、通用提示 `modal.show`（3745 行）、删除命令集确认框等，与任务设置同时出现时同样会被压住。数字输入、命令集编辑框因为用了 `.modal-backdrop--top`（z-index 60）才幸免。

## 目标 / 非目标

目标：

- 任何弹窗按“打开顺序”决定层级：后开的永远在最上面，与模板位置无关。
- 遮罩点击只关最上层；`Esc` 只关最上层，关掉后下层恢复可操作。
- 一次收口，以后新增弹窗不再需要记 z-index。

非目标：

- 不改任何弹窗的内容、尺寸、样式。
- 不改下拉菜单/数字框等弹窗内部的浮层逻辑。
- 不引入第三方 UI 库。

## 方案

选定方案 1：**统一弹层栈 + Teleport**。

- 每个弹窗用 `<Teleport to="body">` 渲染到 body 末尾；打开时追加、关闭时移除，body 子节点顺序天然等于打开顺序，同 z-index 下后开的在上。
- 维护一个 `modalStack: string[]`，弹窗打开/关闭时入栈/出栈（7 个可见性变量各加一个 `watch`）。
- 遮罩点击与全局 `Esc` 都只调用 `closeTopLayer()`：取栈顶 id，执行对应的关闭函数；非栈顶的遮罩点击被忽略。
- `z-index` 保持 50（`--top` 的 60 仍留给需要永远压住底层的临时浮层，如数字输入框）。

未选方案：

- 方案 2（逐个加 `--top` / 调 DOM 顺序）：改动最小，但每次新增弹窗或新入口都要重新判断，是打补丁。
- 方案 3（把电源设备参数内联进任务设置）：交互更短，但要重排弹窗布局，且设备参数将无法独立打开，损失现有能力。

## 设计细节

### 栈管理

```ts
const modalStack = ref<string[]>([])
const pushLayer = (id: string) => {
  if (!modalStack.value.includes(id)) modalStack.value.push(id)
}
const popLayer = (id: string) => {
  modalStack.value = modalStack.value.filter(x => x !== id)
}
```

对 7 个可见性来源各加一个 `watch`：`taskSettingsOpen`、`showDeviceEditor`、`devModalOpen`、`modal.show`、`numberDialog.show`、`autoCmdDialog.show`、`autoCmdSetDeleteAsk`。打开入栈、关闭出栈。

### 关闭调度

- 每个弹窗的关闭仍用自己的函数（`closeTaskSettings` / `cancelDeviceEditor` / `closeDevEditor` / `modal.open=false` 等），注册到一张 `closers` 表。
- `closeTopLayer()`：`const id = modalStack.value.at(-1); closers[id]?.()`。
- 遮罩：`@click.self="closeLayer('taskSettings')"`，`closeLayer(id)` 仅在 `id === 栈顶` 时执行，避免点穿下层。
- 只对**原本就点遮罩可关**的弹窗生效（目前是任务设置）；设备参数等弹窗仍只能点「取消 / 保存 / ×」关闭，避免误点丢编辑。
- 全局 Esc：`window.addEventListener('keydown')`（`onMounted` 注册、`onUnmounted` 移除），栈非空时 `preventDefault()` 并 `closeTopLayer()`；栈为空时完全不拦截，终端里 Esc 仍原样转发给设备。
- 栈顶弹窗内部的 Esc 语义（如搜索框收起、终端转发）优先：这些都在自己的 keydown 里 `stopPropagation`/`prevent`，不受全局处理影响。

### Teleport

- 把 7 个 `modal-backdrop` 各包一层 `<Teleport to="body">`（`<Transition>` 在外、Teleport 在内，或反之，以 Vue 3 支持为准：`<Teleport>` 包 `<Transition>`）。
- App.vue 的样式是全局的，Teleport 后 class 仍生效；`z-index` 不变。

## 验证

- 手工/探针：
  1. 双击摘要 → 任务设置弹窗；点「编辑设备参数」→ 设备参数弹窗显示在最上层且可编辑、可保存/取消；
  2. Esc 先关设备参数弹窗，任务设置仍在；再 Esc 关任务设置；
  3. 任务设置打开时点遮罩 → 只关任务设置；设备参数打开时点遮罩 → 只关设备参数；
  4. 任务设置里点「运行时间」数字框 → 数字框在任务设置之上，Esc 只关数字框；
  5. 终端内按 Esc 仍转发 `\x1b`（栈为空，不拦截）。
- 探针 `probe-v013.js` 扩充上述层级断言（`document.elementsFromPoint` 判断顶层元素归属），全部 PASS 后构建 exe。

## 影响面

- `SerialMateX/frontend/src/App.vue`：模板 7 处包 Teleport、脚本加栈与监听、样式不动。
- 无后端改动。
- 版本：v0.1.16。