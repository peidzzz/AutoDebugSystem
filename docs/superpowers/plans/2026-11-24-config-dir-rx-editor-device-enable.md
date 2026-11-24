# 配置目录 / RX 行内编辑 / 设备使能命令 实现计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 把四个配置文件集中到 `<exe>\config\`，给 RX MONITOR 加光标与行内编辑，在日志里标出 RX 判定命中，锁住运行中的数值框，并给每台电源设备加一条「使能命令」。

**Architecture:** Go 侧新增一个完全独立的 `configdir.go`（路径与迁移），`pwrdev.go` 扩三个字段，`task.go` 在三处接线（启动预校验、使能发送、RX 命中日志）；前端 `App.vue` 把 RX 输入从「只追加字符」改成「本地光标 + 擦尾重打」，并补三处界面。

**Tech Stack:** Go 1.27（wails v2.11.0 CLI 不可用，用 `go build`）、Vue 3 + TypeScript + Vite 6、Windows 串口。

**Spec:** `docs/superpowers/specs/2026-11-24-config-dir-rx-editor-device-enable-design.md`

## Global Constraints

- 仅 Windows；构建 exe 用 `cd SerialMateX; $env:GOFLAGS='-mod=mod'; $env:GOPROXY='https://goproxy.cn,direct'; go build -tags "desktop,production" -ldflags "-w -s -H windowsgui" -o build\bin\SerialMateX.exe .`
- 所有 Go 测试走 `powershell -NoProfile -ExecutionPolicy Bypass -File .tools\gotest.ps1 -Run all`（`%TEMP%` 下跑 test exe 会被安全软件拦）。单包排查用 `go test -c -o ..\.tools\tmp\sm.test.exe .` 后 `cmd /c ".tools\tmp\sm.test.exe -test.run TestX -test.v"`。
- `gotest.ps1 -Filter` 会把 filter 传给所有包，无匹配测试的包会让整条命令 exit 1——那是噪声，不是失败。
- 前端构建：`cd SerialMateX\frontend; $env:TEMP=$env:TMP="<ws>\.tools\tmp"; npm run build`。
- **中文文件只能用 Edit/Write 工具改**：PowerShell `Get-Content | Set-Content -Encoding UTF8` 会把中文双重编码并加 BOM。
- `SerialMateX/task.go`、`SerialMateX/main.go` 是 CRLF，**禁止 `gofmt -w`**（会产生整文件假 diff）；只对 LF 文件跑 gofmt，新文件末尾要有换行。
- 配置文件名与目录固定为：`config\pwr_dev.ini`、`config\auto_cmd.txt`、`config\task_config.ini`、`config\ui_config.ini`；日志仍在 exe 同级。
- 提交粒度：每个 Task 一次提交，消息用 `<type>(scope): 中文摘要`。

## Review Focus

1. **设备不回显时连续退格**——本地缓冲必须与「已经发出去的内容」一致，擦除数不能算大或算小，否则设备上的行会被擦掉别的字符或残留垃圾（Task 5 探针断言精确字节序列）。
2. **超长行的行中编辑**——擦除数必须被上限夹住，不能因为一行有几千字符就一次发几十万字节把串口噎住（Task 5 `applyLineEdit` 里 `Math.min(erase, MAX_LOG_LINE_CHARS)`）。
3. **`config\` 建不出来**（装在 Program Files、U 盘只读、被安全软件锁）——必须退回 exe 同级继续跑，而不是启动失败或写丢配置（Task 1 `TestConfigDirFallsBackWhenMkdirFails`）。
4. **老 ini 里使能命令填了 ASCII 而 HEX 缺省为开**——必须在点「启动」时就报错，而不是开跑后以「电源失败」中止（Task 2 `TestStartTaskRejectsBadEnableCmd`）。
5. **迁移时目标已存在或旧文件被占用**——不能覆盖 config 里的那份、不能删数据（Task 1 `TestMigrateKeepsExistingTarget`、`TestMigrateSkipsFileWithEnvOverride`）。

---

### Task 1: 配置目录与旧文件迁移

**Files:**
- Create: `SerialMateX/configdir.go`
- Create: `SerialMateX/configdir_test.go`
- Modify: `SerialMateX/pwrdev.go:172`、`SerialMateX/autocmd.go:60`、`SerialMateX/taskconfig.go:65`、`SerialMateX/uiconfig.go:33`
- Modify: `SerialMateX/main.go`（`loadStartupBackground()` 之前加一行迁移调用）

**Interfaces:**
- Consumes: 现有四个 `*Path()` 函数各自的环境变量覆盖（`SERIALMATEX_PWRDEV_DIR` / `SERIALMATEX_AUTOCMD_DIR` / `SERIALMATEX_TASKCFG_DIR` / `SERIALMATEX_UICFG_DIR`）。
- Produces:
  - `func exeDir() string`
  - `func configDir() string` —— `SERIALMATEX_CONFIG_DIR` 优先；否则 `<exe>\config`。两条分支都尝试 `os.MkdirAll`，失败退回 `<exe>`
  - `func migrateLegacyConfigs(legacyDir string) []string` —— 返回被搬动的文件名
  - `func legacyConfigNames() []string` —— 四个文件名，按 `pwr_dev.ini`、`auto_cmd.txt`、`task_config.ini`、`ui_config.ini` 顺序

- [ ] **Step 1: 写失败测试**

`SerialMateX/configdir_test.go`：

```go
func TestConfigDirEnvOverride(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SERIALMATEX_CONFIG_DIR", dir)
	if got := configDir(); got != dir {
		t.Fatalf("configDir() = %q, want %q", got, dir)
	}
	if got, want := PwrDevPath(), filepath.Join(dir, "pwr_dev.ini"); got != want {
		t.Fatalf("PwrDevPath() = %q, want %q", got, want)
	}
}

func TestConfigDirDefaultSitsUnderExe(t *testing.T) {
	t.Setenv("SERIALMATEX_CONFIG_DIR", "")
	t.Setenv("SERIALMATEX_PWRDEV_DIR", "")
	if got, want := configDir(), filepath.Join(exeDir(), "config"); got != want {
		t.Fatalf("configDir() = %q, want %q", got, want)
	}
}

// 建不出 config 目录时必须退回 exe 同级，不能让程序起不来。
func TestConfigDirFallsBackWhenMkdirFails(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "blocked")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 把 config 目录路径变成一个「文件的子路径」，MkdirAll 必然失败
	t.Setenv("SERIALMATEX_CONFIG_DIR", filepath.Join(blocker, "config"))
	if got, want := configDir(), exeDir(); got != want {
		t.Fatalf("configDir() = %q, want fallback %q", got, want)
	}
}

func TestMigrateLegacyConfigsMovesFiles(t *testing.T) {
	legacyDir := t.TempDir()
	targetDir := t.TempDir()
	t.Setenv("SERIALMATEX_CONFIG_DIR", targetDir)
	for _, name := range legacyConfigNames() {
		t.Setenv(migrateEnvFor(name), "")
		if err := os.WriteFile(filepath.Join(legacyDir, name), []byte("body-"+name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	moved := migrateLegacyConfigs(legacyDir)
	if len(moved) != 4 {
		t.Fatalf("moved = %v, want 4 files", moved)
	}
	for _, name := range legacyConfigNames() {
		got, err := os.ReadFile(filepath.Join(targetDir, name))
		if err != nil || string(got) != "body-"+name {
			t.Fatalf("%s not moved correctly: %q %v", name, got, err)
		}
		if _, err := os.Stat(filepath.Join(legacyDir, name)); !os.IsNotExist(err) {
			t.Fatalf("%s should be gone from legacy dir", name)
		}
	}
}

func TestMigrateKeepsExistingTarget(t *testing.T) {
	legacyDir, targetDir := t.TempDir(), t.TempDir()
	t.Setenv("SERIALMATEX_CONFIG_DIR", targetDir)
	t.Setenv("SERIALMATEX_PWRDEV_DIR", "")
	os.WriteFile(filepath.Join(legacyDir, "pwr_dev.ini"), []byte("old"), 0o644)
	os.WriteFile(filepath.Join(targetDir, "pwr_dev.ini"), []byte("new"), 0o644)
	migrateLegacyConfigs(legacyDir)
	got, _ := os.ReadFile(filepath.Join(targetDir, "pwr_dev.ini"))
	if string(got) != "new" {
		t.Fatalf("target overwritten: %q", got)
	}
	legacy, _ := os.ReadFile(filepath.Join(legacyDir, "pwr_dev.ini"))
	if string(legacy) != "old" {
		t.Fatalf("legacy file lost: %q", legacy)
	}
}

// 该文件设了环境变量覆盖时，不往用户指定的目录里搬东西。
func TestMigrateSkipsFileWithEnvOverride(t *testing.T) {
	legacyDir, elsewhere := t.TempDir(), t.TempDir()
	t.Setenv("SERIALMATEX_CONFIG_DIR", t.TempDir())
	t.Setenv("SERIALMATEX_PWRDEV_DIR", elsewhere)
	os.WriteFile(filepath.Join(legacyDir, "pwr_dev.ini"), []byte("old"), 0o644)
	if moved := migrateLegacyConfigs(legacyDir); len(moved) != 0 {
		t.Fatalf("moved = %v, want none", moved)
	}
	if _, err := os.Stat(filepath.Join(elsewhere, "pwr_dev.ini")); !os.IsNotExist(err) {
		t.Fatal("must not move into an env-overridden dir")
	}
	if _, err := os.Stat(filepath.Join(legacyDir, "pwr_dev.ini")); err != nil {
		t.Fatal("legacy file must stay")
	}
}
```

`migrateEnvFor(name)` 是测试里的辅助函数：`pwr_dev.ini`→`SERIALMATEX_PWRDEV_DIR`、`auto_cmd.txt`→`SERIALMATEX_AUTOCMD_DIR`、`task_config.ini`→`SERIALMATEX_TASKCFG_DIR`、`ui_config.ini`→`SERIALMATEX_UICFG_DIR`；`configdir.go` 里也需要同一张表，故导出 `func migrateEnvFor(name string) string` 由 `migrateLegacyConfigs` 与测试共用。

- [ ] **Step 2: 跑测试确认失败**

Run: `powershell -NoProfile -ExecutionPolicy Bypass -File .tools\gotest.ps1 -Run all`
Expected: 编译失败 `undefined: configDir` / `undefined: exeDir` / `undefined: migrateLegacyConfigs`

- [ ] **Step 3: 实现 `SerialMateX/configdir.go`**

```go
func exeDir() string
func configDir() string
func legacyConfigNames() []string
func migrateEnvFor(name string) string
func migrateLegacyConfigs(legacyDir string) []string
```

要点：`exeDir` 用 `os.Executable()` + `filepath.Dir`，失败退回 `os.Getwd()`；`configDir` 先读 `SERIALMATEX_CONFIG_DIR`（`strings.TrimSpace` 后非空即用），否则 `filepath.Join(exeDir(), "config")` 并 `os.MkdirAll(dir, 0o755)`，失败返回 `exeDir()`；迁移按 §6.1 的四步（env 覆盖跳过 → 同名目标跳过 → `os.Rename` → 失败则读+写+删）；四个 `*Path()` 只把目录换成 `configDir()`，环境变量分支原样保留。

- [ ] **Step 4: 跑测试确认通过**

Run: `powershell -NoProfile -ExecutionPolicy Bypass -File .tools\gotest.ps1 -Run all`
Expected: `PASSED: serial-assistant, serial-assistant/pkg/jlink, serial-assistant/pkg/updater`

- [ ] **Step 5: 在 `main()` 里调用迁移**

`SerialMateX/main.go`：在 `background := options.RGBA{...}` 之前加 `migrateLegacyConfigs(exeDir())`（返回值丢弃）。

- [ ] **Step 6: 提交**

```bash
git add SerialMateX/configdir.go SerialMateX/configdir_test.go SerialMateX/pwrdev.go SerialMateX/autocmd.go SerialMateX/taskconfig.go SerialMateX/uiconfig.go SerialMateX/main.go
git commit -m "feat(config): 配置文件集中到 exe 同级 config 目录，首次启动自动迁移"
```

---

### Task 2: 设备模型增加使能命令

**Files:**
- Modify: `SerialMateX/pwrdev.go`（结构体、解析、模板、保存）
- Modify: `SerialMateX/pwrdev_test.go`
- Modify: `SerialMateX/task.go:120-126`（启动预校验）
- Modify: `SerialMateX/task_test.go`

**Interfaces:**
- Consumes: `parseBoolText`、`newPwrDevice`、`encodeCmdPayload(text string, asHex, withEnter bool) ([]byte, error)`。
- Produces: `PwrDevice.PowerEnable string`、`PwrDevice.PowerEnableHex bool`、`PwrDevice.PowerEnableEnter bool`；`StartTask` 在使能命令无法编码时返回 `"使能命令无效：" + err.Error()`。

- [ ] **Step 1: 写失败测试**

`SerialMateX/pwrdev_test.go` 新增：

```go
func TestPwrDevEnableDefaults(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pwr_dev.ini")
	content := "[Demo]\nName=Demo\nPort=COM3\nPWR-ON=0x01\nPWR-OFF=0x00\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	devices, err := parsePwrDevFile(path)
	if err != nil || len(devices) != 1 {
		t.Fatalf("parse: %v %+v", err, devices)
	}
	if devices[0].PowerEnable != "" || !devices[0].PowerEnableHex || devices[0].PowerEnableEnter {
		t.Fatalf("defaults wrong: %+v", devices[0])
	}
}

func TestPwrDevEnableRoundTrip(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SERIALMATEX_PWRDEV_DIR", dir)
	devs := []PwrDevice{{Name: "Demo", Port: "COM3", PowerOn: "0x01", PowerOff: "0x00",
		PowerEnable: "0xAA", PowerEnableHex: true, PowerEnableEnter: false}}
	if msg := SavePwrDevices(devs); msg != "" {
		t.Fatalf("save failed: %s", msg)
	}
	path := filepath.Join(dir, "pwr_dev.ini")
	body, _ := os.ReadFile(path)
	for _, want := range []string{"PWR-ENABLE=0xAA", "PWR-ENABLE-HEX=1", "PWR-ENABLE-ENTER=0"} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("ini missing %q:\n%s", want, body)
		}
	}
	back, err := parsePwrDevFile(path)
	if err != nil || len(back) != 1 || back[0].PowerEnable != "0xAA" ||
		!back[0].PowerEnableHex || back[0].PowerEnableEnter {
		t.Fatalf("round trip wrong: %+v %v", back, err)
	}
}
```

`SerialMateX/task_test.go` 新增（注意 `writeTaskFixtures` 的四个参数是 `(t, task_config 文本, auto_cmd 文本, pwr_dev 文本)`，返回值是假电源口）：

```go
func TestStartTaskRejectsBadEnableCmd(t *testing.T) {
	writeTaskFixtures(t,
		"[Task]\nSaveLog=0\nRunCount=1\nWaitSeconds=2\n",
		"TX AT\n",
		"[DemoBoard]\nName=DemoBoard\nPort=COM7\nPWR-ON=0x01\nPWR-OFF=0x00\nPWR-ENABLE=PWR ON\nPWR-ENABLE-HEX=1\n",
	)
	app := &App{isConnected: true, connType: TypeSerial, serialPortName: "COM1"}
	msg := app.StartTask(TaskRunOptions{DeviceName: "DemoBoard"})
	if !strings.Contains(msg, "使能命令无效") {
		t.Fatalf("StartTask() = %q, want 使能命令无效", msg)
	}
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `powershell -NoProfile -ExecutionPolicy Bypass -File .tools\gotest.ps1 -Run all`
Expected: 编译失败 `devs[0].PowerEnable undefined`

- [ ] **Step 3: 改 `SerialMateX/pwrdev.go`**

- 结构体在 `PowerOffEnter` 后加 `PowerEnable string \`json:"powerEnable"\``、`PowerEnableHex bool \`json:"powerEnableHex"\``、`PowerEnableEnter bool \`json:"powerEnableEnter"\``。
- `newPwrDevice(name)` 里 `PowerEnableHex: true`（回车缺省 false）。
- 解析：键名归一化后 `case "PWRENABLE", "POWERENABLE", "使能", "使能指令", "使能命令":` → `dev.PowerEnable = value`；`case "PWRENABLEHEX", "使能HEX":` → `dev.PowerEnableHex = parseBoolText(value)`；`case "PWRENABLEENTER", "使能回车":` → `dev.PowerEnableEnter = parseBoolText(value)`。注意解析必须从 `newPwrDevice` 的默认值起步，否则分不清「缺键」和「写 0」。
- `pwrDevTemplate` 与 `SavePwrDevices` 的注释块加三行（`; PWR-ENABLE  = 使能命令，可留空`、`; PWR-ENABLE-HEX = 1/0`、`; PWR-ENABLE-ENTER = 1/0`），`[name]` 段在 `PWR-OFF-ENTER=` 之后写 `PWR-ENABLE=`、`PWR-ENABLE-HEX=`、`PWR-ENABLE-ENTER=`。
- 模板里的 `[DemoBoard]` 段加 `PWR-ENABLE=`（空）与两个开关行。

- [ ] **Step 4: 改 `SerialMateX/task.go` 启动校验**

在 `PWR-OFF 编码失败` 那段之后加：

```go
	// 使能命令同样先编码一次：HEX 缺省为开，填了 ASCII 时要在启动时就报错。
	if strings.TrimSpace(device.PowerEnable) != "" {
		if _, err := encodeCmdPayload(device.PowerEnable, device.PowerEnableHex, device.PowerEnableEnter); err != nil {
			return "使能命令无效：" + err.Error()
		}
	}
```

- [ ] **Step 5: 跑测试确认通过**

Run: `powershell -NoProfile -ExecutionPolicy Bypass -File .tools\gotest.ps1 -Run all`
Expected: 全部 PASS

- [ ] **Step 6: 提交**

```bash
git add SerialMateX/pwrdev.go SerialMateX/pwrdev_test.go SerialMateX/task.go SerialMateX/task_test.go
git commit -m "feat(pwr): 电源设备支持使能命令，启动前校验可编码"
```

---

### Task 3: 任务启动时发送一次使能命令

**Files:**
- Modify: `SerialMateX/task.go:619-621`（`t.clearRx()` 之后、上电分支之前）
- Modify: `SerialMateX/task_test.go`

**Interfaces:**
- Consumes: `sendBytes(text string, asHex, withEnter bool) error`、`appendMarkedLog(logPath, line string)`、`taskStats.addFailure(round int, kind, detail string)`、`device.PowerEnable*`（Task 2）。
- Produces: 日志行 `[PWR hh:mm:ss] 已发送使能命令`；失败时 `failMsg` 前缀 `使能失败：`。

- [ ] **Step 1: 写失败测试**

```go
func TestTaskSendsEnableOnce(t *testing.T) {
	port := writeTaskFixtures(t,
		"[Task]\nSaveLog=1\nRunCount=2\nWaitSeconds=2\nInitialState=0\n",
		"TX AT 00\n",
		"[DemoBoard]\nName=DemoBoard\nPort=COM7\nPWR-ON=0x01\nPWR-OFF=0x00\nPWR-ENABLE=0xAA\nPWR-ENABLE-HEX=1\nPWR-ENABLE-ENTER=0\n",
	)
	taskSendHook = func(string) string { return "Sent" }
	defer func() { taskSendHook = nil }()

	app := &App{isConnected: true, connType: TypeSerial, serialPortName: "COM1"}
	if msg := app.StartTask(TaskRunOptions{DeviceName: "DemoBoard"}); msg != "" {
		t.Fatalf("StartTask: %s", msg)
	}
	waitTaskDone(t, app, 20*time.Second)

	writes := port.written()
	enables := 0
	for _, w := range writes {
		if len(w) == 1 && w[0] == 0xAA {
			enables++
		}
	}
	if enables != 1 {
		t.Fatalf("enable written %d times, want 1 (writes=%v)", enables, writes)
	}
	if len(writes) == 0 || len(writes[0]) != 1 || writes[0][0] != 0xAA {
		t.Fatalf("first write = %v, want enable before power-on", writes)
	}
	if log := readTaskLog(t); !strings.Contains(log, "已发送使能命令") {
		t.Fatalf("log missing enable line:\n%s", log)
	}
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `cmd /c ".tools\tmp\sm.test.exe -test.run TestTaskSendsEnableOnce -test.v"`（先 `cd SerialMateX; go test -c -o ..\.tools\tmp\sm.test.exe .`）
Expected: FAIL，`enable written 0 times`

- [ ] **Step 3: 在 `runTask` 里插入发送**

`SerialMateX/task.go` 在 `t.clearRx()`（619 行）之后、上电分支之前：

```go
		// 使能：只发一次，且必须在上电之前（有些电源板要先收到使能才接受 ON/OFF）。
		if round == 1 && strings.TrimSpace(device.PowerEnable) != "" {
			if err := a.sendBytes(device.PowerEnable, device.PowerEnableHex, device.PowerEnableEnter); err != nil {
				failMsg = "使能失败：" + err.Error()
				stats.addFailure(round, "power", failMsg)
				t.set(func(rt *TaskRuntime) { rt.Message = failMsg })
				aborted = true
				break
			}
			t.appendMarkedLog(logPath, "[PWR "+time.Now().Format("15:04:05")+"] 已发送使能命令\n")
		}
```

- [ ] **Step 4: 跑测试确认通过**

Run: `powershell -NoProfile -ExecutionPolicy Bypass -File .tools\gotest.ps1 -Run all`
Expected: 全部 PASS（含既有 `TestTaskSendsPowerOn` 等）

- [ ] **Step 5: 提交**

```bash
git add SerialMateX/task.go SerialMateX/task_test.go
git commit -m "feat(task): 任务启动时先发一次设备使能命令"
```

---

### Task 4: 日志标注接收判定命中

**Files:**
- Modify: `SerialMateX/task.go:864-872`（RX 分支）
- Modify: `SerialMateX/task_test.go`

**Interfaces:**
- Consumes: `appendMarkedLog`、`formatCmdLogText(text string, asHex bool) string`、`t.logPath`（`t.mu` 保护）。
- Produces: 日志行 `[RX 命中 21:10:33] 命令 1（RX "OK"）`。

- [ ] **Step 1: 写失败测试**

```go
func TestTaskLogRxMatchLine(t *testing.T) {
	writeTaskFixtures(t,
		"[Task]\nSaveLog=1\nRunCount=1\nWaitSeconds=4\nCmdTest=1\n",
		"RX OK\n",
		"[DemoBoard]\nName=DemoBoard\nPort=COM7\nPWR-ON=0x01\nPWR-OFF=0x00\n",
	)
	app := &App{isConnected: true, connType: TypeSerial, serialPortName: "COM1"}
	go func() {
		time.Sleep(400 * time.Millisecond)
		app.task.feed([]byte("OK\r\n"))
	}()
	if msg := app.StartTask(TaskRunOptions{DeviceName: "DemoBoard"}); msg != "" {
		t.Fatalf("StartTask: %s", msg)
	}
	waitTaskDone(t, app, 20*time.Second)
	log := readTaskLog(t)
	if !strings.Contains(log, "[RX 命中 ") || !strings.Contains(log, `命令 1（RX "OK"）`) {
		t.Fatalf("log missing RX match line:\n%s", log)
	}
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `cmd /c ".tools\tmp\sm.test.exe -test.run TestTaskLogRxMatchLine -test.v"`
Expected: FAIL，日志里没有 `[RX 命中 `

- [ ] **Step 3: 实现**

`waitForMatch` 成功返回后（`task.go:872` 的 `}` 之后、`else` 之前）：

```go
			at := time.Now().Format("15:04:05")
			t.mu.Lock()
			logPath := t.logPath
			t.mu.Unlock()
			t.appendMarkedLog(logPath, "[RX 命中 "+at+"] 命令 "+strconv.Itoa(i+1)+
				"（RX "+formatCmdLogText(cmd.Text, false)+"）\n")
```

- [ ] **Step 4: 跑测试确认通过**

Run: `powershell -NoProfile -ExecutionPolicy Bypass -File .tools\gotest.ps1 -Run all`
Expected: 全部 PASS

- [ ] **Step 5: 提交**

```bash
git add SerialMateX/task.go SerialMateX/task_test.go
git commit -m "feat(task): 接收判定命中时在日志里留一行标记"
```

---

### Task 5: RX MONITOR 光标与行内编辑

**Files:**
- Modify: `SerialMateX/frontend/src/App.vue`：状态区（`rxLineBuffer` 附近，约 950-1000 行）、`recallRxHistory`（约 2075）、`onRxKeydown`（约 2093）、`onRxPaste`（约 2177）、`clearReceive`、`.rx-log` 模板（约 2739）、样式区（`.rx-line` 附近约 3857）

**Interfaces:**
- Consumes: `sendRaw(text: string): Promise<boolean>`、`rxEnterBytes(): string`、`rxLineBuffer`、`rxOpenIdx`、`appendLogLine`、`trimRxLine`、`taskRt`、`isConnected`、`showHex`。
- Produces: `rxCursor`、`rxInputFocused`、`applyLineEdit(next: string, nextCursor: number, kind: RxEditKind)`、`rxCaretIndex(lineText: string): number`。

- [ ] **Step 1: 加状态**

在 `rxLineBuffer` 定义之后：

```ts
type RxEditKind = 'insert' | 'backspace' | 'delete' | 'replaceAll'
const rxCursor = ref(0)
const rxInputFocused = ref(false)
```

- [ ] **Step 2: 实现唯一写入口与光标位置**

```ts
// 擦尾重打：先按 0x7F 擦掉光标之后的字符，再把新尾巴打上去。
// 这样不依赖下位机认 ESC[D，任何设备的行编辑器都成立。
const applyLineEdit = async (next: string, nextCursor: number, kind: RxEditKind) => {
  const old = rxLineBuffer.value
  let erase = old.length - rxCursor.value
  if (kind === 'backspace') erase += 1
  if (kind === 'replaceAll') erase = old.length
  erase = Math.max(0, Math.min(erase, MAX_LOG_LINE_CHARS))
  if (erase > 0) await sendRaw('\x7f'.repeat(erase))
  const tail = next.slice(kind === 'replaceAll' ? 0 : nextCursor)
  if (tail) await sendRaw(tail)
  rxLineBuffer.value = next
  rxCursor.value = kind === 'replaceAll' ? next.length : nextCursor
}

const rxCaretIndex = (lineText: string): number => {
  const behind = rxLineBuffer.value.length - rxCursor.value
  return Math.max(0, Math.min(lineText.length, lineText.length - behind))
}
```

- [ ] **Step 3: 改键映射（文本视图）**

`onRxKeydown` 开头加视图分流：`if (showHex.value) { /* 保持今天的 ESC_KEYS 行为 */ }`。文本视图下：

- `ArrowLeft` / `ArrowRight`：`rxCursor.value = Math.max(0, rxCursor.value - 1)` / `Math.min(rxLineBuffer.value.length, rxCursor.value + 1)`，`preventDefault()`，**不发字节**。
- `Home` / `End`：`0` / `rxLineBuffer.value.length`，不发字节。
- `Backspace`：`if (rxCursor.value > 0) { const c = rxCursor.value; await applyLineEdit(line.slice(0, c - 1) + line.slice(c), c - 1, 'backspace') }`，否则只 `preventDefault()`。
- `Delete`：`if (rxCursor.value < line.length) await applyLineEdit(line.slice(0, c) + line.slice(c + 1), c, 'delete')`。
- `Enter`：保存历史（现有逻辑）→ `rxLineBuffer.value = ''; rxCursor.value = 0` → `await sendRaw(rxEnterBytes())`。
- `Escape`：`rxLineBuffer.value = ''; rxCursor.value = 0` → `await sendRaw('\x1b')`。
- `↑` / `↓`：`recallRxHistory` 改为 `await applyLineEdit(history, history.length, 'replaceAll')`。
- `Ctrl+C` 无选中：清缓冲 + `rxCursor = 0` 后发 `\x03`。
- 其它 `Ctrl+字母`：发控制码后清缓冲 + `rxCursor = 0`。
- `Tab`：在光标处插入 `\t`（走 `applyLineEdit`）。
- 可打印字符：在光标处插入（走 `applyLineEdit`）。
- `PgUp` / `PgDn`：保持 `ESC_KEYS` 发送。

`onRxPaste`：改为在光标处插入粘贴文本（`applyLineEdit(line.slice(0,c) + text + line.slice(c), c + text.length, 'insert')`，只保留可打印字符）。

- [ ] **Step 4: 光标渲染**

先加 `const rxCaretOn = computed(() => rxInputFocused.value && isConnected.value && !showHex.value)`。

`.rx-log` 容器加 `@focus="rxInputFocused = true"` / `@blur="rxInputFocused = false"`；`clearReceive` 里补 `rxCursor.value = 0`。

模板里未完成行（`rxOpenIdx` 对应行）改成三段渲染（`rxCaretOn` 为 `rxInputFocused && isConnected && !showHex`）：

```vue
<template v-if="rxCaretOn && i === rxOpenIdx">
  <span>{{ line.text.slice(0, rxCaretIndex(line.text)) }}</span><span class="rx-caret" /><span>{{ line.text.slice(rxCaretIndex(line.text)) }}</span>
</template>
<template v-else>…现有 segs / text 渲染…</template>
```

`rxOpenIdx === -1` 且 `rxCaretOn` 时，在行列表之后追加一条合成行：`<div class="rx-line rx-line--input"><span class="rx-caret" /></div>`（不进 `transcript`、不参与行数上限）。

样式：

```css
.rx-line--input { min-height: 1.72em; }
.rx-caret { display: inline-block; width: 1px; height: 1.05em; vertical-align: -0.16em;
  background: var(--col-primary); animation: rx-caret-blink 1.06s steps(1, end) infinite; }
@keyframes rx-caret-blink { 0%, 50% { opacity: 1 } 50.01%, 100% { opacity: 0 } }
@media (prefers-reduced-motion: reduce) { .rx-caret { animation: none } }
```

- [ ] **Step 5: 构建并写探针**

Run: `cd SerialMateX\frontend; $env:TEMP=$env:TMP="<ws>\.tools\tmp"; npm run build`
Expected: `✓ built in`，无 TS 报错

`.tools/probe-rxedit.js`（复用 `require('./cdp-shot.js').STUB` 与 `__sent`）：

```js
// 1 光标存在且会闪
// 2 ←/→/Home/End 不产生 SendData
// 3 输入 abc → ← → X  ⇒ SENT 尾巴 = ['\x7f\x7f', 'Xbc']
// 4 abc → ←← → Backspace ⇒ SENT 尾巴 = ['\x7f\x7f', 'c']
// 5 Delete / 行中粘贴 / Enter 复位光标
```

Run: `node .tools\probe-rxedit.js http://127.0.0.1:9223 http://127.0.0.1:5201/`
Expected: `allPass: true`

- [ ] **Step 6: 提交**

```bash
git add SerialMateX/frontend/src/App.vue
git commit -m "feat(rx): 接收区支持光标与行内编辑，退格不再位移"
```

---

### Task 6: 设备弹窗增加使能命令

**Files:**
- Modify: `SerialMateX/frontend/src/App.vue`：`interface PwrDevice`（约 97）、`deviceDraft` 构造（约 134/144）、`saveDeviceEditor`（约 250）、设备弹窗模板（约 3035-3061）、`wailsjs/go/models.ts` 若有 `PwrDevice` 类则同步

**Interfaces:**
- Consumes: Task 2 的三个 JSON 字段；现有 `.draft-cell--full` / `.draft-cmd-head` / `.draft-label` / `switch` 结构。
- Produces: 弹窗从上到下的顺序为「使能命令」「上电命令」「掉电命令」，每块含内容框 + HEX 开关 + 回车开关。

- [ ] **Step 1: 扩模型**

`interface PwrDevice` 加 `powerEnable: string; powerEnableHex: boolean; powerEnableEnter: boolean`；`deviceDraft` 与「新增设备」的初值加 `powerEnable: ''`、`powerEnableHex: true`、`powerEnableEnter: false`；`saveDeviceEditor` 推送对象时带上这三个字段。

- [ ] **Step 2: 模板加一块（放在上电命令块之上）**

```vue
<div class="draft-cell draft-cell--full">
  <div class="draft-cmd-head"><span class="draft-label">使能命令</span>
    <div class="cmd-flags">…HEX / 回车 两个 switch，绑定 deviceDraft.powerEnableHex / powerEnableEnter…</div>
  </div>
  <input v-model="deviceDraft.powerEnable" class="field mono" placeholder="可留空" spellcheck="false" />
</div>
```

同时把「上电」「掉电」标签改成「上电命令」「掉电命令」。

- [ ] **Step 3: 校验与文案**

`saveDeviceEditor` 里：使能命令非空且 `powerEnableHex` 时按 `isHexTokenList` 校验（错误文案「使能命令必须是空格分隔的十六进制」）。设备弹窗底部兜底文案改成 `'pwr_dev.ini（与 exe\\config 同目录）'`。

- [ ] **Step 4: 构建 + 探针**

Run: `npm run build`（同上环境变量）
Expected: 通过

`.tools/probe-devmodal.js`：切 TASK → 打开设备弹窗 → 断言三个 `.draft-label` 文本依次为「使能命令」「上电命令」「掉电命令」、开关缺省 `HEX 开/回车关`、保存后 `SavePwrDevices` 收到含 `powerEnable` 的对象。

- [ ] **Step 5: 提交**

```bash
git add SerialMateX/frontend/src/App.vue
git commit -m "feat(ui): 设备参数支持使能命令，上电掉电改名为上电命令掉电命令"
```

---

### Task 7: 运行中锁住数值框

**Files:**
- Modify: `SerialMateX/frontend/src/App.vue`：`.chip--num` 三处（运行时间、间隔时间、运行次数）、`openNumberDialog`（约 527）、样式区 `.chip--num`

**Interfaces:**
- Consumes: `taskLocked`（`computed(() => taskRt.value.running)`，约 774）。
- Produces: 运行中三个数值按钮 `disabled`；`openNumberDialog` 在锁定态直接返回。

- [ ] **Step 1: 改三处按钮**

每个 `.chip--num` 加 `:disabled="taskLocked"`（保留原有 `@click`）。

- [ ] **Step 2: 入口兜底**

`openNumberDialog` 第一行加 `if (taskLocked.value) return;`。

- [ ] **Step 3: 样式**

```css
.chip--num:disabled { cursor: not-allowed; opacity: .45; }
```

- [ ] **Step 4: 构建 + 探针**

`.tools/probe-numlock.js`：连串口 → 切 TASK → 断言运行前三个按钮 `disabled === false` → 点启动 → 断言三个都 `true` → 点停止 → 恢复 `false`。

- [ ] **Step 5: 提交**

```bash
git add SerialMateX/frontend/src/App.vue
git commit -m "feat(ui): 任务运行中禁止修改运行时间与轮次"
```

---

### Task 8: README 依赖表与文案清扫

**Files:**
- Modify: `README.md`（新增「依赖与下载地址」一节，放在「构建」之前）
- Modify: `SerialMateX/README.md`（配置路径说明、`SERIALMATEX_CONFIG_DIR`）
- Modify: `SerialMateX/frontend/src/App.vue`（`RX_HINT` 与 4 处「与 exe 同目录」注释/提示）
- Modify: `.tools/cdp-shot.js`（桩里的 `pwr_dev.ini` 路径）

**Interfaces:**
- Consumes: Task 1 的目录约定、Task 5 的按键语义。
- Produces: 文档；无代码接口。

- [ ] **Step 1: README 加两张表**

按 spec §6.2 写「运行期」与「构建期」两张表（组件 / 版本 / 用途 / 获取地址），再补一段模块清单（`wails/v2 v2.11.0`、`go.bug.st/serial v1.6.4`、`ebitengine/purego v0.9.1`；前端 `vue ^3.2.37`、`echarts ^6`、`vue-echarts ^8`、`vite ^6`、`tailwindcss ^4`、`typescript ^5.7`、`vue-tsc ^2.2`；图标工具 `SerialMateX/tools/gensyso` + `tc-hib/winres v0.3.1`），以及 `SERIALMATEX_CONFIG_DIR` 的说明。

- [ ] **Step 2: 清扫旧文案**

- `RX_HINT`：`←/→/Home/End 移动光标；Backspace/Delete 行内编辑；PgUp/PgDn 发转义序列`。
- `App.vue` 里「与 exe 同目录」改为「与 exe\config 同目录」（4 处注释 + 1 处兜底文案）。
- `SerialMateX/README.md` 的四个文件名前面加 `config\`。
- `.tools/cdp-shot.js` 的 `pwr_dev.ini` 路径改成 `build\bin\config\pwr_dev.ini`。

- [ ] **Step 3: 确认无残留**

Run: `node -e "const s=require('fs').readFileSync('SerialMateX/frontend/src/App.vue','utf8');console.log((s.match(/与 exe 同目录/g)||[]).length)"`
Expected: `0`

- [ ] **Step 4: 提交**

```bash
git add README.md SerialMateX/README.md SerialMateX/frontend/src/App.vue .tools/cdp-shot.js
git commit -m "docs: 补依赖与下载地址表，同步配置目录与新按键说明"
```

---

### Task 9: 全量验收

**Files:** 无新文件（只跑命令、重建 exe、写账本）

**Interfaces:** 无

- [ ] **Step 1: 三个探针全跑**

```bash
node .tools\probe-rxedit.js http://127.0.0.1:9223 http://127.0.0.1:5201/
node .tools\probe-devmodal.js http://127.0.0.1:9223 http://127.0.0.1:5201/
node .tools\probe-numlock.js http://127.0.0.1:9223 http://127.0.0.1:5201/
```

Expected: 三个都是 `allPass: true`（预览链：`node .tools\serve-dist.js "<绝对路径>\SerialMateX\frontend\dist" 5201` + headless Edge `--remote-debugging-port=9223`）

- [ ] **Step 2: Go 与前端全绿**

```bash
powershell -NoProfile -ExecutionPolicy Bypass -File .tools\gotest.ps1 -Run all
cd SerialMateX\frontend; $env:TEMP=$env:TMP="<ws>\.tools\tmp"; npm run build
```

Expected: `PASSED: serial-assistant, serial-assistant/pkg/jlink, serial-assistant/pkg/updater`；`✓ built in`

- [ ] **Step 3: 重建 exe 并冒烟**

```bash
cd SerialMateX; $env:GOFLAGS='-mod=mod'; $env:GOPROXY='https://goproxy.cn,direct'
go build -tags "desktop,production" -ldflags "-w -s -H windowsgui" -o build\bin\SerialMateX.exe .
```

把 exe 复制到一个空目录（例如 `D:\smoke`），**先删除该目录里的旧 ini 与旧 `config\`**，启动后检查：`config\` 下四个文件都已生成、exe 同级没有配置文件、`task_config.ini` 含 `PWR`/`CmdTest` 之外的既有键、进程标题为 `SerialMateX`。

- [ ] **Step 4: 写账本**

`.superpowers\sdd\2026-11-16-task-power-serial\progress.md` 追加本轮（用 `[System.IO.File]::ReadAllText/WriteAllText` + `UTF8Encoding($false)`）。

- [ ] **Step 5: 提交**

```bash
git add -A
git commit -m "chore: 配置目录与 RX 行内编辑全量验收"
```

## Self-Review

- **Spec 覆盖**：§6.1→Task 1；§6.2→Task 8；§6.3→Task 5；§6.4→Task 4；§6.5→Task 7；§6.6→Task 2+3+6；§6.7→Task 8；§8 验收→Task 9。
- **接口一致**：`migrateLegacyConfigs(legacyDir string) []string`、`configDir()`、`exeDir()` 在 Task 1 定义、Task 9 使用；`PowerEnable*` 在 Task 2 定义、Task 3/6 使用；`applyLineEdit`/`rxCursor` 在 Task 5 内部自洽。
- **Review Focus 与测试对应**：5 条分别由 Task 5 探针、Task 5 `applyLineEdit` 的 clamp、Task 1 `TestConfigDirFallsBackWhenMkdirFails`、Task 2 `TestStartTaskRejectsBadEnableCmd`、Task 1 两个迁移测试覆盖。
- **篇幅**：本计划约为 spec 的 1.5 倍，代码块集中在签名与测试断言，未抄函数体。