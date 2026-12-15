# AutoDebugSystem

一套用于**嵌入式板卡自动调试 / 老化测试**的工具集，由两个互相配合的部分组成：

| 目录 | 内容 | 运行位置 |
| --- | --- | --- |
| `USBto2xUARTtool/` | **下位机固件**：`F103-Bootloader`（串口升级引导）+ `Kernel`（三路虚拟串口 + 命令行） | STM32F103C8/CB |
| `SerialMateX/` | **上位机软件**：串口调试、AUTO CMD 命令序列、TASK 自动轮次测试 | Windows 桌面（需 WebView2 运行时） |

两者配合使用：上位机通过 USB 虚拟串口连下位机，用 `AUTO CMD` 里的 TX/RX 命令驱动被测设备，用 `TASK` 页按“上电 / 运行 / 掉电 / 间隔”循环跑 N 轮，并记录调试日志与功耗数据。

---

## 一、下位机固件 `USBto2xUARTtool`

面向 STM32F103（GCC + Makefile 工程，CubeMX 生成骨架），分两个可独立烧录的固件：

### 1.1 F103-Bootloader —— 串口升级引导

* 上电后 **3 秒倒计时**，期间按任意键进入命令行，否则跳转到 APP；
* 命令行（UART1，115200 8N1）基于 letter-shell：

  | 命令 | 说明 |
  | --- | --- |
  | `ymodem-ota k` | 通过 YModem 接收 `*.bin`，写入 APP 槽并校验（升级 Kernel） |
  | `ymodem-ota b` | 自升级：把 Bootloader 镜像收到 APP 槽，校验后 5 秒确认，再从 RAM 拷贝覆盖自身 |
  | `run latest` | 校验并启动 APP |
  | `run bukup` | 单 APP 槽版本的说明性命令（无备份镜像可切） |
  | `bootinfo` | 打印 Flash 容量、分区、标志记录、向量表与 CRC 校验结果 |

* 等待传输 40 秒（每秒打印 `.` 并发送 `C`），可用 `Ctrl+C` 打断；
* **掉电安全**：只有“接收完成 + CRC 校验通过 + 向量表合法”后才写标志页，标志页用追加式记录（32 条），写入时先写日志页再落盘，掉电不会变砖。

Flash 布局（要求 128 KB 版本，64 KB 的 C8T6 只能放下单槽的裁剪配置）：

```
0x08000000 - 0x080057FF   Bootloader      22 KB
0x08005800 - 0x08005BFF   标志页           1 KB
0x08005C00 - 0x0800FFFF   APP 槽          41 KB
```

### 1.2 Kernel —— 三路虚拟串口 + 命令行

* USB Composite Device，电脑上同时出现 **3 个 COM 口**：
  * 口 1 / 口 2：与板载 UART2 / UART3 双向透传（波特率可被上位机改写）；
  * 口 3：letter-shell 命令行（替代原来的 UART1 交互）；
* 上电会先**主动断开/重连一次 D+ 线**，保证主机能重新枚举（板上有硬上拉电阻时的必要动作）；
* 命令行命令：

  | 命令 | 说明 |
  | --- | --- |
  | `pin pb5 in` / `pin pb5 out` | 配置 GPIO 为输入 / 输出 |
  | `pin read pb5` | 读电平（输入、输出模式都能读） |
  | `pin write pb5 1` | 输出高 / 低（**非输出模式会报错**） |
  | `pin pa13 out force` | 允许操作 SWD 引脚（默认拒绝，避免自锁） |
  | `led 5` | 设置 LED 闪烁频率（0 = 常亮） |

* 启动时会向 UART1 打印 `[app] ...` 跟踪信息，便于排查“跳转后没反应”。

> 详细说明、烧录命令、验证步骤见 [`USBto2xUARTtool/README.md`](USBto2xUARTtool/README.md)。

---

## 二、上位机 `SerialMateX`

基于 **Wails v2 + Go + Vue 3** 的桌面工具（前端为单文件 `frontend/src/App.vue`），窗口标题为 `SerialMateX --MakeConcept`，左侧配置、中间收发、右侧命令面板：

* **左侧栏**：固定三块，没有 DEVICE / TASK / NETWORK 标签——顶部是 **TASK SETTINGS**（摘要态 + 双击弹出设置窗口；摘要左列是保存日志 / 初始状态 / 异常暂停，右列是运行时间 / 间隔时间 / 运行次数），中间是 **DEVICE SETTINGS**（列表固定 3 台高度、设备少也不缩，更多在框内滚动，选中只做轻微染色、不上下位移，`Hex 显示` / `自动滚屏` 横向一行且字号比正文略小），底部是 **TASK STATUS**（当前轮次 / 正常次数 / 电源状态 / 当前命令 / 下一动作）；**当前命令**跟着当前选中的设备走——多台设备同一命令集并行时各跑各的进度，切到哪台就显示那台跑到第几条；异常暂停时这一行直接换成失败原因（如 `设备「Device-2」：命令 3（RX "V1.0"）在运行时间内没收到匹配数据，已暂停（电源保持）`），不再另起横幅；
* **DEVICE**（左侧中段）：竖向列出 `devices.ini` 里的设备。每台可选**串口**（端口 / 波特率 / 数据位 / 停止位 / 校验位）或 **SSH**（IP / 端口 / 用户名 / 密码，登录后是常驻的 Linux 交互 shell），并可单独指定任务用的**命令集**；开关只连/断这一台，双击卡片改名字、参数与命令集；选中哪台，RX MONITOR 就显示哪台的输出，并把它缓冲区里的历史整体回放（每台 8 MiB）；标题栏里带当前设备名的 pill；收发数据只走设备会话，程序不再提供独立的网络连接；
* **RX MONITOR**：终端视图（xterm.js，回滚 50000 行，能正确显示 `minicom`/`top` 这类全屏程序与 `grep --color` 的颜色；全屏程序退出后，进去之前的输出仍留在回滚里，不会像以前那样一退 minicom 就「清场」）。直接键入即发送：`Enter` 跟随右上角 `EOL` 设置、方向键 / `PgUp` / `PgDn` / `Esc` 原样转发转义序列（由下位机解释）、`Ctrl+C` 无选区时发 `0x03`、有选区时复制、`Ctrl+Shift+C` 复制选区、`Ctrl+V` 粘贴并按行发送；标题栏的放大镜用来搜接收日志——输入即跳到第一处命中（全部命中高亮），`Enter` / `Shift+Enter` 前后翻，`Esc` 收起；标题栏右侧的「标记 / 干净」开关控制是否显示 TX / 命中 / 使能这些标记行——**默认干净**（只留设备原始输出），切换后状态写进 `task_config.ini` 的 `ShowNotes`，重启后保持；
* **弹窗**：所有弹窗按打开顺序叠放（后开的永远在上），可以从 TASK SETTINGS 里再打开「编辑设备参数」并正常操作；`Esc` 或点击遮罩只关最上面一层，关完下层恢复可操作；
* **窗口**：启动与最小尺寸均为 1280×820——终端至少要 80 列才能正确显示 `minicom` 这类全屏程序，再窄就会折行；
* **TX EDITOR**：单行输入、回车发送、`↑/↓` 历史，底部细长按钮展开 / 收起；
* **AUTO CMD**（右侧栏）：
  * 每条命令带 **TX / RX 标志**（TX 绿色、RX 红色）与 **0~99 的间隔秒数**；
  * 支持功能键标记：`{ENTER}` `{LF}` `{TAB}` `{ESC}` `{UP}` `{DOWN}` `{LEFT}` `{RIGHT}` `{HOME}` `{END}` `{PGUP}` `{PGDN}` `{DEL}` `{INS}` `{BS}` `{SPACE}` `{0xNN}`，末尾未写回车会自动补 `\r`；方向键与 `{HOME}`/`{END}` 会跟随远端终端当前的光标键模式（`DECCKM`）自动选择 `CSI` / `SS3` 序列，在 `minicom` 这类全屏程序里也能正常上下移动，而不会像按了 `Esc` 一样退出菜单；
  * **RX 可写多段期望**：用 `{AND}` 连接，例 `RX Width x2{AND}Speed 8GT/s 00` —— 各段在运行时间内都出现过即算命中，顺序不限；
  * `新增`（选中时插到该条上方）/ `删除` / `导入`（读 `.txt` 覆盖列表），内容实时写入 `auto_cmd.txt`；
* **每台设备用不同命令集**：DEVICE 的设备弹窗里直接选「命令集」（下拉就是 AUTO CMD 现有的全部集合）；左栏点到哪台设备、或者刚编辑完某台设备的参数，AUTO CMD 都会立刻切到那台的集合，任务执行时每台已连接设备也按自己的集合跑（同一设备内按顺序、设备之间并行）；运行中不切集合，避免打断正在执行的命令；没选过命令集的老设备固定使用「默认」集合，**不会**因为切到别的设备而跟着变；
  * 底部 `启动` / `停止`：运行时按钮外围有顺时针匀速流光，停止时为呼吸灯；
* **TASK SETTINGS**（左侧顶块，双击弹出独立设置窗口，运行中锁定）：
  * 摘要态：供电设备、供电串口、保存日志、初始状态、异常暂停、运行时间、间隔时间、运行次数；开关、标签与数值同一字号，8 项平铺成 2 列；
  * 设置窗口：供电设备（来自 `pwr_dev.ini`，可在弹窗里增删改：设备名 / COM 口 / PWR-ON / PWR-OFF 十六进制序列）、`保存日志` / `初始状态` / `异常暂停` 三个开关、`运行时间` / `间隔时间` / `运行次数`（点击数字弹窗修改，实时写 `task_config.ini`），点「完成」关闭；
  * 启动后按“上电 → 逐条执行命令（RX 等匹配、TX 发送、按数字延时）→ 运行时间到掉电 → 等待间隔时间 → 下一轮”循环，共跑 `运行次数` 轮；
  * 任务会同时驱动 DEVICE 页里**所有已连接的设备**（每台独立判定）：只要有一台没通过且勾了 `异常暂停`，就停下保留现场，暂停原因里带设备名；
  * **TASK STATUS** 实时显示：当前轮次、正常次数、电源状态、当前命令（按选中设备）、`N 秒后上电/掉电`；
  * `保存日志` 会把上电/掉电标识（`*` 包围）与被测设备串口内容写入 `DEBUGLOG_YYYY-MM-DD_HH-MM-SS.log`（多台设备时每台各写 `DEBUGLOG_<时间戳>_<设备名>.log`，任务总结也写在各自的日志末尾），写入即关闭，文件不被独占；
* **一键换肤**（标题右侧图层图标）：内置 6 套外观，默认 `Bench`：

| 皮肤 | 风格 |
| --- | --- |
| `Bench` | 纸感台面、仪器绿强调（默认，与旧版配色一致） |
| `Aurora` | 极光、紫青粉流动渐变 |
| `Cyberpunk` | 赛博朋克、霓虹青与洋红、网格背景 |
| `Soft UI Evolution` | 新拟物、双柔影浮起 |
| `Pink` | 粉樱、玫红强调、柔光背景 |
| `Mono` | 黑白单色、点阵底 |

  皮肤只改变外观（颜色、圆角、阴影、背景装饰），交互与功能完全不变；选择结果存在 `localStorage` 的 `serialmatex.skin`，下次启动自动恢复。

> 界面布局、配置文件格式、任务执行流程详见 [`SerialMateX/README.md`](SerialMateX/README.md)。
>
> 本项目基于开源项目 [TheWinds071/serial-mate](https://github.com/TheWinds071/serial-mate)（基线提交 `6d45ea5`）二次开发。

---

## 三、目录结构

```
AutoDebugSystem/
├── USBto2xUARTtool/              # 下位机固件
│   ├── F103-Bootloader/          #   串口升级引导（CubeMX + Makefile + letter-shell）
│   ├── Kernel/                   #   主程序（3 路虚拟串口 + shell + pin 命令）
│   ├── tools/                    #   烧录 / 串口 / YModem 辅助脚本（PowerShell）
│   └── dist/                     #   已编译的 Bootloader / APP 镜像
└── SerialMateX/                  # 上位机（Wails + Go + Vue3）
    ├── frontend/                 #   前端（Vue3 单文件）
    ├── pkg/                      #   J-Link 等底层封装
    └── *.go                      #   app.go / task.go / autocmd.go / pwrdev.go ...
```

`dist/` 下是可直接烧写的成品（`bootloader-*.bin`、`app-*.bin`、`flag.bin`）；`tools/` 里的 `flash.ps1`（OpenOCD/DAPLink 烧录）、`ymodem_send.ps1`（串口发镜像）在另一台电脑上同样可用（需要 PowerShell）。

---

## 四、依赖与下载地址

### 4.1 运行 `SerialMateX.exe` 需要

| 组件 | 版本 / 要求 | 用途 | 获取地址 |
| --- | --- | --- | --- |
| Windows | 10 / 11（x64） | 运行环境 | 系统自带 |
| Microsoft Edge WebView2 Runtime | Evergreen（常青版） | 承载界面（Wails 必备） | <https://developer.microsoft.com/microsoft-edge/webview2/> |
| 上位机本体 | `SerialMateX-v<版本>.exe`（如 `SerialMateX-v0.1.16.exe`） | 单文件，无需安装 | 本仓库 Releases 页 |
| 供电设备串口驱动 | 视被测板而定（如 CH340 / CP210x / FTDI） | 上下电串口 | 芯片厂商官网 |

> 首次启动会在 exe 同级创建 `config\`（`pwr_dev.ini` / `auto_cmd.txt` / `task_config.ini` / `ui_config.ini`）与日志目录；旧版本放在 exe 根目录的这四个文件会在首次启动时自动搬进 `config\`（若 `config\` 里已有同名文件，则以新目录里的为准，旧文件保留不动）。

### 4.2 从源码构建上位机需要

| 组件 | 版本 / 要求 | 用途 | 获取地址 |
| --- | --- | --- | --- |
| Go | ≥ 1.23（当前用 1.27 实测） | 编译后端 | <https://go.dev/dl/> |
| Node.js | ≥ 18（当前用 24 实测） | 编译前端 | <https://nodejs.org/zh-cn/download> |
| Wails v2 CLI（可选） | v2.11.0 | 手动打包 / `wails generate module`；`build.ps1` 走 `go build`，不需要它 | `go install github.com/wailsapp/wails/v2/cmd/wails@v2.11.0` |
| WebView2 运行时 | 同上 | 本地调试也要 | <https://developer.microsoft.com/microsoft-edge/webview2/> |
| Inno Setup（可选） | 6.x | 生成安装包 | <https://jrsoftware.org/isdl.php> |
| `arm-none-eabi-gcc` + `make`（可选） | 任意较新版本 | 只编译下位机固件时用 | <https://developer.arm.com/downloads/-/arm-gnu-toolchain-downloads> |

Go 模块（`SerialMateX/go.mod`）：

| 模块 | 版本 | 用途 |
| --- | --- | --- |
| `github.com/wailsapp/wails/v2` | v2.11.0 | 桌面壳 / 前端桥 |
| `go.bug.st/serial` | v1.6.4 | 串口读写 |
| `github.com/ebitengine/purego` | v0.9.1 | 动态调用系统库（Windows API） |
| `github.com/tc-hib/winres` | v0.3.1 | 生成 exe 图标 / 版本资源（仅 `tools/gensyso` 用） |

前端依赖（`SerialMateX/frontend/package.json`）：`vue ^3.2`、`echarts ^6`、`vue-echarts ^8`（运行期），`vite ^6`、`@vitejs/plugin-vue ^5`、`tailwindcss ^4`、`typescript ^5.7`、`vue-tsc ^2.2`（构建期）。

> `SERIALMATEX_CONFIG_DIR` 可指定配置文件目录（便携部署时把 `config\` 整个放在别处）；四个 `SERIALMATEX_PWRDEV_DIR` / `_AUTOCMD_DIR` / `_TASKCFG_DIR` / `_UICFG_DIR` 可各自覆盖单个文件的目录。

---

## 五、编译

### 5.1 下位机（任意平台）

需要 `arm-none-eabi-gcc` 与 `make`：

```bash
cd USBto2xUARTtool/F103-Bootloader && make -j4     # 产出 build/F103-Bootloader.bin / .hex / .elf
cd ../Kernel && make -j4                            # 产出 build/USBto2xUARTtool.bin / .hex / .elf
```

* Bootloader 链接在 `0x08000000`（22 KB 区），APP 链接在 `0x08005C00`（41 KB 区），两者的 `.ld` 与 `boot.h` 常量一一对应；
* 修改分区后三处必须同步：`F103-Bootloader/Core/Inc/boot.h`、两个 `*_FLASH.ld`、`Kernel/Core/Src/system_stm32f1xx.c` 的 `VECT_TAB_OFFSET`。

### 5.2 上位机

需要 Go ≥ 1.23、Node ≥ 18（不再强制要求 Wails CLI）：

```powershell
# 前端 + exe 一起编；产物名带版本号，版本号取自 main.go 的 const Version
powershell -NoProfile -ExecutionPolicy Bypass -File SerialMateX\build.ps1
# 产出 SerialMateX\build\bin\SerialMateX-v0.1.15.exe
```

* 只改了 Go 侧、前端 `dist` 已是最新时，加 `-SkipFrontend` 跳过 `npm run build`；
* 图标 / 清单 / 版本资源由仓库里已提交的 `SerialMateX-res.syso` 提供；Go 1.27 下 `wails build` 会报 `internal error: package "bytes" without types was imported`，所以脚本直接调 `go build -tags desktop,production -ldflags "-w -s -H windowsgui"`（照抄 `wails build` 的生产构建参数）。**别省掉这些参数**：不带标签编出来的 exe 只会弹一句「Wails applications will not build without the correct build tags」；
* 有可用的 Wails CLI 时也可以 `cd SerialMateX && wails build`，但产出是 `build/bin/SerialMateX.exe`，文件名不带版本号；
* 改版本号只改 `SerialMateX/main.go` 的 `const Version`，exe 文件名随之变化；资源管理器里看到的文件版本（`0.1.7.0`）由 syso 提供，`build.ps1` 每次编译都会先跑 `tools/gensyso` 重新读 main.go 生成 syso，不用手改；
* 首次构建会自动 `npm install` 与 `vue-tsc` 类型检查；改了 Go 侧导出方法后先 `wails generate module` 重新生成 `frontend/wailsjs/**` 绑定；
* 只发布 Windows 版：`.github/workflows/build-release.yml` 只保留 `windows-latest` 一个 job，macOS / Linux 的安装包与 `packaging/` 已移除。

---

## 六、烧录与联调

1. `bootloader-*.bin` 烧到 `0x08000000`（ST-Link / OpenOCD / DAPLink）；
2. APP 可用 `ymodem-ota k` 经串口升级，或直接把 `app-*.bin` 烧到 `0x08005C00`（同时用 `flag.bin` 写入标志页，或用 `tools/flash.ps1`）；
3. 打开上位机 `SerialMateX`，在 `SERIAL` 页连下位机的第 3 个 COM 口，先发 `help` 确认命令行正常；
4. 切到 `TASK` 页配置设备与参数，`AUTO CMD` 里写好命令序列，点右下角 `启动` 开始自动测试。

> 已知限制：`保存功耗` 已从界面移除、`当前电流` 行已删除，后端采样接口保留，后续接入采样后可再恢复。
