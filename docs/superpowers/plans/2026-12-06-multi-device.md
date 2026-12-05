# SerialMateX 多设备（串口 + SSH）实现计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 把单串口程序改造成「一台电源 + 最多 8 台设备（串口或 SSH）」的多设备调试工具，DEVICE 页管理设备，任务对所有已连接设备并行下发与判定，每台设备各自保留 8 MiB 打印。

**Architecture:** 新增设备层（`DeviceConfig` + `deviceSession` + `rxRing`），串口与 SSH 各自实现同一个读/写会话接口；任务引擎从「单 rxChan」改成「每台设备一个 rxChan + 一条 worker 并行跑现有命令序列」；前端把 SERIAL 页改名为 DEVICE，卡片列表负责连接/选中，RX MONITOR 只渲染当前设备，切换时回放后端缓冲。

**Tech Stack:** Go 1.27 / Wails v2 / go.bug.st/serial / golang.org/x/crypto/ssh / Vue 3 + xterm.js

**Spec:** `docs/superpowers/specs/2026-12-06-multi-device-design.md`

## Global Constraints

- 标题栏 `SerialMateX --MakeConcept`，版本从 `v0.1.0` 起，之后每次编译递增（0.1.1、0.1.2 …）。
- 只改左栏 DEVICE 页与任务相关逻辑；终端区、右栏（TASK / AUTO CMD）布局不动。
- 默认窗口 1280×820 下 4 张设备卡片完整可见；设备竖向排列。
- 所有**已连接**设备自动参与任务；没有已连接设备时拒绝启动。
- 每台设备缓冲 8 MiB（环形），xterm scrollback 20000 行。
- 设备以稳定 ID 标识（`dev-<n>`），增删设备后前端不得串台。
- 密码明文存 `config\devices.ini`（与 `pwr_dev.ini` 同级），文档写明风险。
- 不新增除 `golang.org/x/crypto/ssh` 之外的依赖。
- 每个 `.ps1` 必须带 UTF-8 BOM（PS 5.1 会把无 BOM UTF-8 当 ANSI，中文注释导致语法错误）。
- 每轮完成必须：全量测试绿 → 前端构建 → `build.ps1` 出带版本号的 exe → 写 `docs/releases/v<版本>.md` → 详细 commit。

## Review Focus

- 设备增删/重排后，前端仍按 ID 找到对应会话，不会把 A 的输出画到 B 上（Task 2、Task 7 各一条测试）。
- SSH 会话中途断开：读线程、任务 worker、界面状态三者都收敛，不卡死、不误判为「通过」（Task 5、Task 6）。
- 多设备同时高速输出：只有当前设备触发前端渲染，其余只进缓冲，界面不「停止接收」（Task 4）。
- 任务暂停时切换设备查看、再结束任务：暂停不被打断，缓冲不丢（Task 6、Task 7）。
- 设备名含 `\ / : * ? " < > |` 或超长时，日志文件名合法且不互相覆盖（Task 6）。

---

### Task 1: 抽出可多实例的 `rxChan`（接收判定上下文）

**Files:**
- Create: `SerialMateX/task_rx.go`
- Modify: `SerialMateX/task.go:52-67`（taskEngine 字段）、`:317-324`（clearRx）、`:382-446`（waitForMatch / waitForMatchAll）、`:448-478`（feed）
- Test: `SerialMateX/task_rxchan_test.go`（新建）

**Interfaces:**
- Consumes: 现有 `vtText`、`vtStripper`（`SerialMateX/vttext.go`），`t.sleep` / `t.stopped`（`task.go`）。
- Produces:
  - `type rxChan struct { mu sync.Mutex; vt vtText; strip vtStripper }`
  - `func (r *rxChan) feed(data []byte)`：写 vt 与 strip；`func (r *rxChan) clear()`
  - `func (r *rxChan) text() string`：取 vt 当前文本快照（匹配用）
  - `func (t *taskEngine) waitForMatchOn(rx *rxChan, needle string, until time.Time) bool`
  - `func (t *taskEngine) waitForMatchAllOn(rx *rxChan, parts []string, until time.Time) (bool, []string)`
  - `taskEngine` 增加字段 `rx rxChan`；原 `feed` / `clearRx` / `waitForMatch*` 改为用 `t.rx` 的薄封装（既有测试一行不改）。

- [ ] **Step 1: 写失败测试**（`task_rxchan_test.go`）

```go
func TestRxChanInstancesAreIndependent(t *testing.T) {
    a, b := &rxChan{}, &rxChan{}
    a.feed([]byte("READY\r\n"))
    b.feed([]byte("BUSY\r\n"))
    if got := a.text(); !strings.Contains(got, "READY") || strings.Contains(got, "BUSY") {
        t.Fatalf("rxChan a 串台: %q", got)
    }
    b.clear()
    if strings.TrimSpace(b.text()) != "" {
        t.Fatalf("clear 没清干净: %q", b.text())
    }
}
```

- [ ] **Step 2: 运行，确认失败**：`go test -run TestRxChanInstancesAreIndependent -count=1 .`，期望 `undefined: rxChan`。
- [ ] **Step 3: 实现 `task_rx.go`**：把 `vt`/`strip` 与匹配逻辑搬进 `rxChan`；`taskEngine.feed` 改为 `t.rx.feed(data)` 并保留原有日志追加逻辑，`clearRx()` 改为 `t.rx.clear()`。
- [ ] **Step 4: 跑既有匹配测试**：`go test -run 'TestWaitForMatchAll|TestVtText|TestTaskRxAnd' -count=1 .`，期望全 PASS（这一步保证重构无行为变化）。
- [ ] **Step 5: Commit**：`git commit -m "refactor(task): 接收判定上下文抽成可多实例的 rxChan"`

---

### Task 2: 设备配置模型与 `devices.ini` 持久化

**Files:**
- Create: `SerialMateX/device.go`、`SerialMateX/device_test.go`
- Modify: `SerialMateX/app.go:32-62`（App 字段）、`:69-75`（startup 里 ensureDevicesFile）

**Interfaces:**
- Consumes: `configDir()`（`SerialMateX/configdir.go`），`buildSerialMode`/`normalizeParity`/`normalizeStopBits`（`app.go:119`、`pwrdev.go`）。
- Produces:
  - `type DeviceKind string`；`const DeviceSerial DeviceKind = "serial"`，`DeviceSSH DeviceKind = "ssh"`
  - `type DeviceConfig struct { ID, Name string; Kind DeviceKind; Port string; BaudRate, DataBits, StopBits int; Parity string; Host string; SSHPort int; User, Password string }`（json 小写）
  - `type DeviceInfo struct { ID, Name, Kind, Address string; Connected bool; BufferBytes int; Active bool }`
  - `func (c DeviceConfig) withDefaults() DeviceConfig`
  - `func normalizeDeviceKind(s string) DeviceKind`
  - `func sanitizeDeviceFileName(name string) string`
  - `func DevicesPath() (string, error)`（环境变量 `SERIALMATEX_DEVICES_DIR` 优先）
  - `func (a *App) GetDevices() []DeviceInfo`
  - `func (a *App) SaveDevices(list []DeviceConfig) error`
  - `func (a *App) ensureDevicesFile()`（首启生成一台串口设备，ID `dev-1`）

- [ ] **Step 1: 写失败测试**

```go
func TestDevicesRoundTripAndDefaults(t *testing.T) {
    dir := t.TempDir(); t.Setenv("SERIALMATEX_DEVICES_DIR", dir)
    app := &App{}
    list := []DeviceConfig{
        {Name: "主板", Kind: DeviceSerial, Port: "COM7"},
        {Name: "Linux 板", Kind: DeviceSSH, Host: "192.168.1.20", User: "root"},
    }
    if err := app.SaveDevices(list); err != nil { t.Fatal(err) }
    got := app.GetDevices()
    if len(got) != 2 || got[0].BaudRate != 115200 || got[1].SSHPort != 22 { t.Fatalf("%+v", got) }
    if got[0].ID == "" || got[0].ID == got[1].ID { t.Fatalf("ID 不稳定: %+v", got) }
}
```

- [ ] **Step 2: 运行确认失败**（`undefined: App.SaveDevices`）。
- [ ] **Step 3: 实现** `device.go`：ini 用 `[名称]` 段 + `ID= / Kind= / Port= / Baud= / DataBits= / StopBits= / Parity= / Host= / SSHPort= / User= / Password=`；读时套 `withDefaults()`（波特率 115200、8 数据位、1 停止位、None 校验、SSHPort 22、Kind 缺省 serial）；保存时整体重写；`ensureDevicesFile` 在 `startup` 里调用（`app.go:74` 后），模板内容为一台 `[设备 1]`、`Kind=serial`、`Port=` 留空、115200/8/1/None，`Active` 缺省第一台。
- [ ] **Step 4: 补两条测试**：`TestDeviceNameSanitizeKeepsFileNameSafe`（`sanitizeDeviceFileName("板卡:A/B*?")` 不含非法字符）、`TestSaveDevicesRejectsEmptyName`。
- [ ] **Step 5: 跑测试** `go test -run 'TestDevices|TestDeviceName|TestSaveDevices' -count=1 .`，全 PASS。Commit：`git commit -m "feat(device): 设备配置模型与 devices.ini 持久化"`

---

### Task 3: 环形打印缓冲 `rxRing`

**Files:**
- Create: `SerialMateX/rxring.go`、`SerialMateX/rxring_test.go`；Modify: `SerialMateX/device.go`（`deviceSession` 增加 `buf *rxRing`）

**Interfaces:**
- Produces:
  - `type rxRing struct { mu sync.Mutex; data []byte; cap int }`
  - `func newRxRing(capacity int) *rxRing`（默认 `8 << 20`）
  - `func (r *rxRing) append(p []byte)`：满了从头部丢，保证最后 8 MiB 连续
  - `func (r *rxRing) snapshot() []byte`：返回副本
  - `const rxRingCapacity = 8 << 20`

- [ ] **Step 1: 写失败测试**

```go
func TestRxRingKeepsLatestBytes(t *testing.T) {
    r := newRxRing(8)
    r.append([]byte("0123456789"))
    if got := string(r.snapshot()); got != "23456789" { t.Fatalf("应保留最后 8 字节: %q", got) }
    r.append([]byte("ab"))
    if got := string(r.snapshot()); got != "456789ab" { t.Fatalf("%q", got) }
}
```

- [ ] **Step 2: 运行确认失败**；**Step 3: 实现**（用 `cap` 命名会与内建冲突，字段名用 `limit`）；**Step 4: 跑测试** `go test -run TestRxRing -count=1 .` PASS。
- [ ] **Step 5: Commit**：`git commit -m "feat(device): 每台设备 8MiB 环形打印缓冲"`

---

### Task 4: 设备会话与串口通道

**Files:**
- Create: `SerialMateX/devsession.go`、`SerialMateX/devsession_test.go`
- Modify: `SerialMateX/app.go:32-62`（App 增加 `devicesMu`、`devices []*deviceSession`、`activeDevice int`）、`:157-183`（OpenSerial 旁新增设备级打开）、`:591-630`（SendData 在 DEVICE 模式路由到当前设备）、`:535-589`（Close 关闭当前设备）

**Interfaces:**
- Consumes: Task 2/3 的类型；`serial.Open`、`buildSerialMode`。
- Produces:
  - `type deviceSession struct { mu sync.Mutex; cfg DeviceConfig; connected bool; lastErr string; port serial.Port; reader io.Reader; writer io.Writer; buf *rxRing; stop chan struct{} }`
  - `var serialDeviceOpenHook func(cfg DeviceConfig) (io.ReadWriteCloser, error)`（测试注入）
  - `func (a *App) openDeviceLocked(idx int) error`、`func (a *App) closeDeviceLocked(idx int)`
  - `func (a *App) deviceReadLoop(idx int, r io.Reader)`
  - `func (a *App) activeSession() *deviceSession`
  - `const TypeDevice ConnectionType = "DEVICE"`（`app.go:20-30` 的常量组里追加；`DeviceConnect` 成功后 `a.connType = TypeDevice`，`Close`/`SendData` 增加该分支）
  - `func (a *App) DeviceConnect(index int) string`、`DeviceDisconnect(index int) string`、`DeviceSelect(index int) string`、`GetDeviceBuffer(index int) []byte`
  - 事件：`device-data` 载荷 `map[string]any{"index": i, "data": []byte}`（沿用 20ms 合并节奏）；`device-state` 载荷 `{"index","connected","error"}`

- [ ] **Step 1: 写失败测试**（用假 transport 记录写入字节，并把读侧接到 `io.Pipe`）

```go
func TestDeviceConnectRoutesWriteAndBuffersRead(t *testing.T) {
    dir := t.TempDir(); t.Setenv("SERIALMATEX_DEVICES_DIR", dir)
    var w *io.PipeWriter
    serialDeviceOpenHook = func(DeviceConfig) (io.ReadWriteCloser, error) {
        pr, pw := io.Pipe(); w = pw
        return readWriteCloser{r: pr, w: pw}, nil
    }
    defer func() { serialDeviceOpenHook = nil }()
    app := &App{}
    _ = app.SaveDevices([]DeviceConfig{{Name: "A", Kind: DeviceSerial, Port: "COM9"}})
    if msg := app.DeviceConnect(0); msg != "" { t.Fatal(msg) }
    go w.Write([]byte("hello"))
    waitFor(t, 2*time.Second, func() bool { return strings.Contains(string(app.GetDeviceBuffer(0)), "hello") })
    if got := app.SendData("AT"); got != "Sent" { t.Fatalf("%s", got) }
}
```

- [ ] **Step 2: 运行确认失败**；**Step 3: 实现**串口会话（打开失败写 `lastErr`、读错误标记断开并推 `device-state`、写走 `port.Write`，`SendData` 在 `connType` 为空且 DEVICE 模式时路由到当前设备）。
- [ ] **Step 4: 补测试**：`TestDeviceConnectFailureReportsReason`（hook 返回 error → `DeviceConnect` 返回非空、`GetDevices()[0].Connected == false`）、`TestDeviceSelectOnlyEmitsForActive`（记录事件，非当前设备不推 `device-data`）。
- [ ] **Step 5: 全包测试** `go test -count=1 .`（此时应全绿，含既有 task 测试）。Commit：`git commit -m "feat(device): 设备会话与串口通道，按当前设备路由收发"`

---

### Task 5: SSH 常驻 PTY 通道

**Files:**
- Create: `SerialMateX/sshdev.go`、`SerialMateX/sshdev_test.go`
- Modify: `SerialMateX/go.mod`（`golang.org/x/crypto` 从 indirect 转直接）

**Interfaces:**
- Consumes: `DeviceConfig`（Task 2），Task 4 的 `serialDeviceOpenHook` 旁新增 `sshDeviceOpenHook func(DeviceConfig) (io.ReadWriteCloser, error)`。
- Produces:
  - `type sshTransport struct { client *ssh.Client; session *ssh.Session; stdin io.WriteCloser; stdout io.Reader }`
  - `func (s *sshTransport) Read(p []byte) (int, error)` / `Write(p []byte) (int, error)` / `Close() error`
  - `func dialSSHDevice(cfg DeviceConfig) (io.ReadWriteCloser, error)`：密码认证 + `RequestPty("xterm-256color", 40, 160, {ECHO:0})` + `Shell()`，随后写入 `PS1=''; PS2=''; unset PROMPT_COMMAND; stty -echo 2>/dev/null\n`
  - `func normalizeSSHPayload(p []byte) []byte`：末尾 `\r` 换成 `\n`，其余字节原样

- [ ] **Step 1: 写失败测试**（纯函数先行）

```go
func TestNormalizeSSHPayload(t *testing.T) {
    cases := map[string]string{"AT+RST\r": "AT+RST\n", "AT\r\n": "AT\r\n", "\x03": "\x03", "A": "A"}
    for in, want := range cases {
        if got := string(normalizeSSHPayload([]byte(in))); got != want {
            t.Fatalf("%q → %q，期望 %q", in, got, want)
        }
    }
}
```

- [ ] **Step 2: 运行确认失败**；**Step 3: 实现** `normalizeSSHPayload` 与 `dialSSHDevice`（`ssh.Dial` 超时 8s；`ssh.InsecureIgnoreHostKey()` 并写注释说明内网台架用途）。
- [ ] **Step 4: 进程内 SSH 服务器测试**：用 `ssh.NewServerConn` + `ssh.NewChannel` 起一个只回显的假服务器，断言 `dialSSHDevice` 连接成功、`Write("AT\r")` 后 `Read` 能读到 `AT\n` 的回显。若搭服务器成本过高，改为断言 `dialSSHDevice` 对不可达地址在 8s 内返回错误（超时收敛），并在 Task 6 的手工验收里覆盖回显。
- [ ] **Step 5: 接入设备会话**：`DeviceConnect` 按 `Kind` 选 `serialDeviceOpenHook` / `sshDeviceOpenHook`；SSH 写前过 `normalizeSSHPayload`。跑 `go test -count=1 .` 全绿。Commit：`git commit -m "feat(device): SSH 常驻 PTY 会话，CR 归一化为 LF"`

---

### Task 6: 任务引擎支持多设备并行

**Files:**
- Modify: `SerialMateX/task.go:24-28`（TaskRunOptions 增加 `DeviceIDs []string`）、`:72-150`（StartTask 选设备）、`:631-918`（runTask 多 worker）、`:922-1022`（runCommands 改为按设备）
- Test: `SerialMateX/task_multi_test.go`（新建）

**Interfaces:**
- Consumes: Task 1 `rxChan`、Task 2 `DeviceConfig`、Task 4 `deviceSession`。
- Produces:
  - `type deviceRun struct { id, name string; sess *deviceSession; rx *rxChan; logPath string }`
  - `func (a *App) resolveTaskDevices(ids []string) ([]*deviceRun, string)`：空 ids = 所有已连接设备；返回空串表示成功
  - `func (a *App) runCommandsOn(r *deviceRun, cmds []AutoCmd, deadline time.Time, cancel <-chan struct{}) (bool, string)`
  - `func (a *App) deviceSend(r *deviceRun, text string) string`
  - `func (t *taskEngine) feedDevice(idx int, data []byte)`：路由到对应 `deviceRun.rx` 并追加该设备日志；`feed([]byte)` 保留为 `feedDevice(0, …)`（Task 1 的封装）
  - 每设备日志：`DEBUGLOG_<时间戳>_<sanitizeDeviceFileName(name)>.log`

- [ ] **Step 1: 写失败测试**（两台假设备，一台回显、一台不回显）

```go
func TestTaskMultiDeviceAllMustPass(t *testing.T) {
    app, runs := newMultiDeviceApp(t, 2) // 两台已连接假设备
    runErr := make(chan string, 1)
    go func() { runErr <- app.runTaskForTest(runs, "ready") }()
    // 只给 0 号设备回数据
    go func() { for i := 0; i < 20; i++ { app.task.feedDevice(0, []byte("ready\r\n")); time.Sleep(50 * time.Millisecond) } }()
    msg := <-runErr
    if !strings.Contains(msg, runs[1].name) { t.Fatalf("失败信息应点名设备 2: %s", msg) }
}
```

（`runTaskForTest` 是测试辅助：直接调 `runCommandsOn` 的两台设备并发版本，不碰电源口。）

- [ ] **Step 2: 运行确认失败**。
- [ ] **Step 3: 实现**：`runTask` 接到 `runs []*deviceRun`；每轮为每台设备起 goroutine 跑 `runCommandsOn`，`cancel` 在本轮任一设备失败时关闭；`runCommands` 保留为单设备封装（用 `t.rx`），既有的 task 测试不动；`feedDevice(idx, data)` 供读线程与测试使用；每设备日志在启动时创建、结束时写同一个总结块。
- [ ] **Step 4: 补测试**：`TestTaskMultiDevicePausesWithDeviceName`（`AbnormalPause=1`，一台失败 → `Paused` 且 `PausedReason` 含设备名，`EndTask` 能结束）、`TestTaskMultiDeviceWritesOneLogPerDevice`（两台设备，其中一台名字含 `A/B*?`，断言两个 `DEBUGLOG_*_*.log`、文件名已做安全化且互不覆盖）、`TestTaskMultiDeviceDisconnectFailsRound`（运行中把一台 `connected` 置 false 并关 `stop` → 该轮按失败结算，worker 在 2 秒内退出）。
- [ ] **Step 5: 全包测试** `go test -count=1 .`，全绿。Commit：`git commit -m "feat(task): 命令并行下发到所有已连接设备，按设备判定与记录"`

---

### Task 7: 前端 DEVICE 页

**Files:**
- Modify: `SerialMateX/frontend/src/App.vue:57-90`（`ConnectionMode`、`modeTabs`、`switchMode`）、`:96-160`（串口参数状态，保留给编辑弹窗）、`:2046-2090`（连接逻辑）、`:2679-2795`（SERIAL 模板整段替换）、`:2936`（底部连接按钮在 DEVICE 页隐藏）、`:1950-1999`（事件监听改 `device-data` / `device-state`）
- Modify: `SerialMateX/frontend/wailsjs/go/main/App.js`、`App.d.ts`、`models.ts`（新绑定）

**Interfaces:**
- Consumes: `GetDevices`、`SaveDevices`、`DeviceConnect`、`DeviceDisconnect`、`DeviceSelect`、`GetDeviceBuffer`（Task 2/4）。
- Produces（前端内部）：
  - `devices = ref<DeviceInfo[]>([])`、`activeDeviceIndex = ref(0)`
  - `loadDevices()`、`onDeviceSelect(i)`、`toggleDevice(i)`、`saveDeviceEdit()`、`openDeviceEditor(i)`、`closeDeviceEditor()`
  - `replayActiveDevice()`：`Close?` 不碰连接，`term.reset()` 后 `term.write(new Uint8Array(buf))`

- [ ] **Step 1: 改模式与事件**：`'SERIAL'` → `'DEVICE'`（`modeTabs` 标签写 `DEVICE`）；`EventsOn('device-data')` 只在该设备是当前设备时进 `incomingDataQueue`；`device-state` 更新 `devices[i].connected`。
- [ ] **Step 2: 设备列表 UI**：DEVICE 页竖向卡片（状态点、名称、`COM7 · 115200` / `user@ip` 副行、连接开关、编辑铅笔），底部「+ 添加设备」（上限 8，默认尺寸下 4 张完整可见）；选中调用 `DeviceSelect` 后 `replayActiveDevice()`。
- [ ] **Step 3: 编辑弹窗**：名称 + 类型分段（串口 / SSH）+ 对应字段（串口复用现有端口/波特率/数据位/停止位/校验控件；SSH 为主机/端口/用户名/密码）；**双击卡片也能打开编辑弹窗**；保存走 `SaveDevices`；删除至少保留一台；空名/非法端口就地报错。
- [ ] **Step 4: 与既有连接逻辑解耦**：DEVICE 页隐藏底部「连接」按钮与旧端口控件；`isConnected` 改为「当前设备已连接」；NETWORK 页保持原样。
- [ ] **Step 5: 绑定补齐**：`App.js`/`App.d.ts` 增加六个方法；`models.ts` 增加 `main.DeviceInfo` / `main.DeviceConfig` 类。
- [ ] **Step 6: 构建**：`$env:TEMP="…\SerialMateX\build\tmp"; cd SerialMateX\frontend; npm run build`，vue-tsc 无错。Commit：`git commit -m "feat(ui): SERIAL 页改为 DEVICE 设备列表，按设备连接与切换 RX 输出"`

---

### Task 8: RX 当前设备提示、任务「N 台设备」与暂停文案

**Files:**
- Modify: `SerialMateX/frontend/src/App.vue:2827` 附近（RX 标题栏 pill）、`:2990-3010`（任务启动按钮旁文案）、任务暂停显示逻辑（`taskRuntime.pausedReason`）

**Interfaces:**
- Consumes: `devices`、`activeDeviceIndex`（Task 7）、`TaskRuntime`。
- Produces: `activeDeviceName = computed(...)`；任务按钮旁 `<span v-if="connectedDeviceCount">{{ connectedDeviceCount }} 台设备</span>`。

- [ ] **Step 1: 写前端探针**（`.tools/probe-device.js`，复用 `.tools/cdp-shot.js` 的 STUB，注入 4 台设备、`DeviceSelect`/`GetDeviceBuffer` 假实现）。
- [ ] **Step 2: 断言**：4 张卡片在 1400×950 与 1280×820 下完整可见且无溢出；点击第 3 台后 pill 文本变化、终端内容等于该设备 buffer；`DeviceConnect` 被调用；任务页显示「4 台设备」；删除第 1 台后再点原第 2 台，终端内容仍是它自己的 buffer（按 ID 而非下标匹配）。
- [ ] **Step 3: 实现 pill 与计数**（样式沿用现有 `count-pill`，不新增栏）。
- [ ] **Step 4: 跑探针** `node .tools\probe-device.js http://127.0.0.1:9230 http://127.0.0.1:5206/`，allPass。Commit：`git commit -m "feat(ui): RX 标题栏显示当前设备，任务按钮显示参与设备数"`

---

### Task 9: 版本 0.1.0、文档、构建与验收

**Files:**
- Modify: `SerialMateX/main.go:12`（`v0.1.0`）、`:35`（Title）、`README.md`、`SerialMateX/README.md`、`docs/site/index.html`
- Create: `docs/releases/v0.1.0.md`

- [ ] **Step 1: 升版本与标题**：`const Version = "v0.1.0"`；`Title: "SerialMateX --MakeConcept"`。
- [ ] **Step 2: 文档**：根 README 增加「多设备」章节（DEVICE 页、SSH 配置、任务并行、每设备日志、8 MiB 缓冲）；`SerialMateX/README.md` 同步；`docs/releases/v0.1.0.md` 写新增/改进/使用提示。
- [ ] **Step 3: 全量测试**：`powershell.exe -NoProfile -ExecutionPolicy Bypass -File .tools\gotest.ps1 -Run all` → 三个包 PASSED。
- [ ] **Step 4: 构建**：`powershell.exe -NoProfile -ExecutionPolicy Bypass -File SerialMateX\build.ps1` → `SerialMateX/build/bin/SerialMateX-v0.1.0.exe`，属性 0.1.0.0；二进制含 `--MakeConcept`。
- [ ] **Step 5: 手工验收**（至少）：2 串口 + 2 SSH 混合连接；运行中拔一台看暂停文案；暂停中逐台切换看历史打印；保存日志后确认 4 份 `DEBUGLOG_*_*.log`。
- [ ] **Step 6: 详细 commit**：message 逐条列出（设备层、SSH、任务并行、DEVICE 页、版本号）；`git commit -m "feat: 多设备（串口 + SSH）与 DEVICE 页，版本 v0.1.0"` 后按项目习惯补正文。