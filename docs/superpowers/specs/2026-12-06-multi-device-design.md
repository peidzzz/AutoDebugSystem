# SerialMateX v0.1 多设备（串口 + SSH）设计

日期：2026-12-06　状态：待确认　作者：lead

## 1. 目标

1. 标题栏改为 `SerialMateX --MakeConcept`，版本从 v0.1.0 起，之后每次编译递增（0.1.1、0.1.2 …）。
2. 左侧 `SERIAL` 标签页改名 `DEVICE`，页面主体是可编辑的设备列表：每台设备有名字，可单独配置、连接、断开。
3. 设备支持两种类型：**串口**（端口、波特率、数据位、停止位、校验，行为与现在的 SERIAL 完全一致）和 **SSH**（IP、端口、用户名、密码，点连接即登录 Linux 设备）。
4. 默认窗口尺寸（1280×820）下能完整显示 4 台设备；若 4 张卡片会挤，则退为 3 张或 2 张，以实用、美观为准。
5. 选中哪台设备，RX MONITOR 就显示它的输出，并能回看该设备此前缓冲区里的全部打印；界面要能看出当前是哪台设备。
6. 任务功能保持原样：仍然只控制**一个电源**；启动后命令同时下发给多台被测设备，按各自输出判定；勾选「保存日志」时每台设备各生成一份日志；勾选「异常暂停」时，任意一台不通过就暂停在掉电之前。

## 2. 约束

- 今天的程序是单连接架构：`App.serialPort` 只有一个，`StartTask` 硬性要求 `isConnected && connType == TypeSerial`（`SerialMateX/task.go:81`），RX 数据走全局 `serial-data` 事件。
- 电源口是独立的 `pwr_dev.ini` 端口，任务期间独占，且不允许与设备串口同口（`task.go:116`）。这个约束在串口设备上仍要保留：任何一台串口设备的端口都不能与电源口相同。
- 窗口最小 1280×820，左栏 288px、右栏 288px（`SerialMateX/main.go:38-42` 的注释）。
- 现有 NETWORK（TCP/UDP）单连接保留不动；任务的被测通道只支持 DEVICE 里的串口/SSH。
- 密码目前无安全存储设施，`devices.ini` 里明文保存（与 `pwr_dev.ini` 同级同风格），文档里写明风险。
- 前端必须兼容没有设备参与、设备中途掉线、任务运行中拔线/断网等情况，不能出现整页卡死或数据串台。

## 3. 方案选择

### 3.1 SSH 交互模型（已定：A）

| 方案 | 说明 | 取舍 |
| --- | --- | --- |
| **A. 常驻 PTY shell（选用）** | `ssh.Client` + `RequestPty` + `Shell()`，登录后禁用回显、清空 PS1，命令文本直接写进同一会话 | 串口的 TX/RX 语义、Ctrl+C 等组合键、持续打印全部保留；代价是要处理提示符/登录横幅噪声与 CR→LF 转换 |
| B. 常驻无 PTY shell | 管道式 shell，输出干净 | 组合键、全屏程序不可用，与串口行为不一致 |
| C. 每条命令单独 exec | 实现最简单 | 会话状态丢、命令间打印看不到，直接违背「打印完整」的要求 |

采用 A 的具体做法：`RequestPty("xterm-256color", 40, 160, TerminalModes{ECHO: 0})`；会话起来后立即写入 `PS1=''; PS2=''; unset PROMPT_COMMAND; stty -echo 2>/dev/null`，让输出尽量接近纯设备输出。登录横幅（MOTD）无法完全消除，作为「设备真实输出」保留，判定文本要能容忍它。

### 3.2 设备列表放哪（已定：A）

用户确认：就是左栏的 Device 页，设备竖向排列，其他栏（终端区、右栏）保持不动。

| 方案 | 说明 | 取舍 |
| --- | --- | --- |
| **A. 左栏紧凑卡片（推荐）** | 288px 宽，每台一行两块：标题行（状态点 + 名称 + 编辑图标）+ 副行（`COM7 · 115200` 或 `user@192.168.1.5`）+ 右侧连接开关；4 台约 300px 高，默认尺寸天然放得下 | 与现有布局一致，终端区不动；卡片窄，信息要克制 |
| B. 中间区 2×2 卡片墙 | DEVICE 模式时用卡片墙替代终端 | 宽敞好看，但切走终端、与现有「左栏切页」交互不一致 |
| C. 左栏加宽到 360-380px | 卡片更舒展 | 挤压终端列宽，破坏 80 列 minicom 约束 |

### 3.3 任务参与的设备（已定：所有已连接设备）

用户确认：所有已连接设备自动参与。启动任务时，所有**已连接**的 DEVICE 设备自动参与；没有已连接设备则拒绝启动；界面在启动按钮旁显示「将对 N 台设备运行」。

### 3.4 每台设备保留多少打印（已定：8 MiB）

- 用户确认 8 MiB/台。后端每台设备一个环形缓冲（约 10 万行普通日志）。切到另一台再切回来、或任务暂停时逐台查看，都从该缓冲回放。
- 前端 xterm `scrollback` 提到 **20000 行**；超过缓冲的旧数据按环形覆盖，文档里写清「保留最近 8 MiB」。

## 4. 后端架构

### 4.1 设备模型（新文件 `SerialMateX/device.go`）

```go
type DeviceKind string // "serial" | "ssh"

type DeviceConfig struct {
    Name   string
    Kind   DeviceKind
    // 串口
    Port     string // COM7
    BaudRate int
    DataBits int
    StopBits int    // 1 / 15 / 2
    Parity   string
    // SSH
    Host     string
    SSHPort  int    // 默认 22
    User     string
    Password string
}
```

- `deviceSession`：`cfg`、底层通道（`serial.Port` 或 SSH 会话）、写锁、连接状态、最近错误、`rxBuffer`（环形，8 MiB）、读线程与停止信号。
- `App` 增加 `devices []*deviceSession`、`activeDevice int`、`devicesMu sync.Mutex`。启动时从 `config\devices.ini` 读取；文件不存在则生成模板（一台串口设备，参数取现有默认 115200/8/1/None）。
- 持久化：`devices.ini` 与 `pwr_dev.ini` 同目录、同风格（`[设备名]` + `Kind/Port/Baud/...`），保存时整体重写，格式可在文件里手改。
- 对外 API（绑定给前端）：
  - `GetDevices() []DeviceInfo`（名称、类型、地址摘要、是否连接、缓冲字节数、是否当前选中）
  - `SaveDevices([]DeviceConfig) error`
  - `DeviceConnect(index int) string` / `DeviceDisconnect(index int) string`
  - `DeviceSelect(index int) string`（切换当前设备，返回空串表示成功）
  - `GetDeviceBuffer(index int) []byte`（回放用；Wails 会把 `[]byte` 序列化成 base64）
- 事件：
  - `device-data`：`{ index, data }`（只发当前设备，避免无谓的前端传输；缓冲区在 Go 侧照常记录）
  - `device-state`：`{ index, connected, error }`（掉线、握手失败、任务中被拔出）

### 4.2 串口通道

沿用现有 `serial.Open` 参数与读线程写法，只是实例从 `App` 级改成每台设备一份；读循环把数据 `append` 到自己的缓冲，并在「是当前设备」时 `EventsEmit`。`SendData` 在 DEVICE 模式下路由到当前设备。

### 4.3 SSH 通道（新文件 `SerialMateX/sshdev.go`）

- 依赖：`golang.org/x/crypto/ssh`（`go.mod` 里已有 `golang.org/x/crypto v0.33.0 // indirect`，转为直接依赖）。
- 连接：`ssh.Dial("tcp", host:port, cfg)`，`User` + `ssh.Password`，`HostKeyCallback: ssh.InsecureIgnoreHostKey()`（内网台架工具，文档写明风险；后续可升级为首次记录指纹）。
- 会话：`NewSession` → `RequestPty("xterm-256color", 40, 160, {ECHO:0})` → `StdinPipe`/`StdoutPipe` → `Shell()`；启动后写入静音初始化命令（见 3.1）。
- 发送：`stdin.Write(payload)`；在传输层把 AUTO CMD 末尾的 `\r` 归一化成 `\n`（PTY 行规程下更稳），其余字节（含 `{CTRL+C}`＝0x03）原样透传。
- 接收：读循环收 `stdout`，按 UTF-8 安全切分后写缓冲；`Read` 返回错误即标记断开并广播 `device-state`。
- 断开：`session.Close()` + `client.Close()`；任务运行中断开会把该设备判为失败并按「异常暂停」规则处理。

### 4.4 任务引擎改造（`SerialMateX/task.go`）

- `TaskRunOptions` 增加 `Devices []int`（参与测试的设备下标，前端传当前所有已连接设备）。
- `StartTask` 校验：至少一台已连接设备；SSH 设备必须连接成功；电源口与任何串口设备口不得相同；其余校验不变。
- 每轮流程：上电（电源口）→ 对每台设备**并行**起一个 worker，各自跑现有的命令序列与 RX 判定（每台设备独立的 `vt`/`strip`/匹配状态）→ 全部结束或任一失败后汇总 → PING（保持全局单目标，行为不变）→ 掉电 → 间隔。
- 判定与暂停：
  - 一轮通过 = 所有参与设备的所有命令都命中；失败明细记成 `设备 <名字>：命令 N 未收到 …`。
  - 任一设备失败即取消其余 worker（按「本轮失败」结算），若勾选「异常暂停」，在**掉电之前**进入暂停；暂停期间各设备缓冲继续记录，界面可逐台查看。暂停原因文案带上失败设备名。
  - 「结束 / 跳过本轮」语义不变（`EndTask` / `SkipRound` 决定通道）。
- 日志：勾选「保存日志」时，每台设备一个 `DEBUGLOG_<时间戳>_<设备名>.log`，内容与现在单设备日志结构一致（命令、命中、PING、上下电标记），设备名做文件名安全化（去掉 `\/:*?"<>|` 和控制字符）。

### 4.5 兼容与迁移

- 旧的单串口设置不落盘，因此无需迁移；首启生成一台默认串口设备。
- NETWORK（TCP/UDP）路径不动；任务仍只接受 DEVICE 设备（与今天「必须 SERIAL」一致）。
- `serial-data` 事件废弃，前端统一改听 `device-data`。
- `pwr_dev.ini` 不变；电源设备选择仍在 TASK 页。

## 5. 前端改造（`SerialMateX/frontend/src/App.vue`）

1. `ConnectionMode` 的 `SERIAL` 改为 `DEVICE`，标签文字与逻辑同步；左栏页签仍只有 DEVICE / TASK 两个。
2. DEVICE 页：
   - 顶部一行小标题「设备」+ 总数；
   - 设备卡片列表（方案 A）：状态点（灰=未连接、绿=已连接、红=错误）、名称、副行地址、连接/断开按钮、编辑铅笔；
   - 选中卡片高亮，并调用 `DeviceSelect`；RX MONITOR 收到后清屏并回放缓冲，再接收新数据。
   - 底部「+ 添加设备」（上限 8 台，界面默认展示 4 台，超出滚动）。
3. 编辑弹窗：名称、类型分段控件（串口 / SSH）、串口字段（端口下拉、波特率典型值下拉、数据位、停止位、校验）或 SSH 字段（主机、端口、用户名、密码 + 显示/隐藏）；保存 / 删除（至少留一台）/ 取消；校验就地报错，不弹系统对话框。
4. RX MONITOR 标题栏：`RX monitor` 后加当前设备名 pill（如 `板卡A`），选中变化时更新；Hex / Plot / 搜索都作用于当前设备。
5. TASK 页：启动按钮旁显示「将对 N 台设备运行」；暂停时提示失败设备名；设备掉线时明确提示是哪台。
6. 数据通路：`EventsOn('device-data')` 只处理当前设备的包；`rAF` 批量逻辑保留；切换设备时先 `term.reset()` 再 `write(buffer)`，避免两次输出粘在一起。

## 6. 版本、构建与发布

- `Sync` 版本：`SerialMateX/main.go` 的 `const Version = "v0.1.0"`，`Title: "SerialMateX --MakeConcept"`。
- `build.ps1` 已从 `main.go` 读版本，exe 自动变为 `SerialMateX-v0.1.0.exe`；syso 由 gensyso 依据 main.go 重建，文件属性 0.1.0.0。
- 新增 `docs/releases/v0.1.0.md`，说明多设备、SSH、DEVICE 页、按设备日志与暂停行为。
- 本轮完成后提交，commit message 列明各项改动（沿用「每次编译都写详细修改内容」的约定）。

## 7. 错误处理与边界

- 连接失败：串口占用/不存在、SSH 超时/认证失败/主机不可达 → 卡片显示红色错误行，`device-state` 事件带回具体原因，不弹模态。
- 任务中掉线：该设备判失败；若开了异常暂停，暂停在下电前并提示设备名；若没开，本轮失败照常结算。
- 设备被删除：正在连接/参与任务时禁止删除；删除后下标重排，前端以设备名+稳定 id 匹配（见下）。
- 下标稳定性：给每台设备一个 `ID`（保存时生成，如 `dev-<n>`），前端所有引用都用 ID，避免增删导致串台。
- 缓冲回放上限：`8 MiB/台`；回放时先补 `\x1b[0m` 复位，避免半截 ANSI 序列污染屏幕。
- 性能：4 台设备同时高速输出时，只有当前设备触发前端渲染；其余只进缓冲，CPU 压力与今天单设备相当。

## 8. 测试

- Go 单元测试：
  - 设备配置解析/保存/规范化（串口字段夹取、SSH 端口默认 22、名称非法字符）；
  - 环形缓冲（覆盖顺序、回放内容、超限不越界）；
  - 任务并行：用假设备（实现同一 writer/feed 接口）验证「两台都命中才通过」「一台失败触发取消与其他设备失败标记」「每台日志各自成文件」；
  - SSH 传输：用进程内测试 SSH 服务器（或把 PTY/读写抽成接口做假实现）验证 CR→LF 归一化与断开传播。
- 前端探针（沿用 `.tools/`，不入库）：
  - stub `GetDevices/DeviceSelect/GetDeviceBuffer/DeviceConnect`，验证 4 张卡片在 1280×820 完整可见、无横向溢出；
  - 切换设备后终端内容等于该设备缓冲、标题 pill 更新；
  - 编辑弹窗校验（空名、非法端口、SSH 密码空）；
  - TASK 页「N 台设备」计数。
- 手工验收：2 串口 + 2 SSH 混合；运行中拔一台；暂停中逐台切换查看；保存日志后核对 4 份文件。

## 9. 已确认

1. 设备列表：左栏 Device 页，竖向排列，其他栏不动。
2. 任务参与范围：所有已连接设备自动参与。
3. 每台缓冲 8 MiB。