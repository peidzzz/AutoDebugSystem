package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 任务执行引擎：按 AutoCmd 列表驱动一轮轮“上电 → 跑命令 → 运行时间 → 掉电 → 间隔”，
// 同时把被测设备的 COM 输出写进日志、把电流采样写进 CSV，并把状态实时推给界面。
//
// 设计要点：
//   - 单 goroutine 顺序执行，用 deadline 驱动倒计时，不额外开定时器（CSV 采样除外）；
//   - 日志 / CSV 每次写入都是「打开 → 追加 → 关闭」，不持有文件句柄，
//     其它程序可以随时打开查看，满足“记录过程中不占用该日志文件”；
//   - 状态放在 taskEngine.rt 里，由 GetTaskRuntime() 供界面轮询。

// TaskRunOptions 是界面点“启动”时传进来的参数。
type TaskRunOptions struct {
	DeviceName string `json:"deviceName"` // 电源设备名（pwr_dev.ini 里的 [Name]）
	EOL        string `json:"eol"`        // TX 命令追加的换行："" / "\n" / "\r" / "\r\n"
}

// TaskRuntime 是任务运行的实时状态快照（TASK STATUS 面板用）。
type TaskRuntime struct {
	Running      bool   `json:"running"`      // 是否正在跑
	Paused       bool   `json:"paused"`       // 是否因异常暂停
	PausedReason string `json:"pausedReason"` // 暂停原因："abnormal" 命令没跑完 / "ping" PING 未通过；空串表示没暂停
	Round        int    `json:"round"`        // 当前轮次（从 1 开始，未运行 0）
	RunCount     int    `json:"runCount"`     // 总轮次
	NormalCount  int    `json:"normalCount"`  // 正常完成轮次
	PowerOn      bool   `json:"powerOn"`      // 电源状态
	Current      string `json:"current"`      // 当前电流（已格式化，"" 表示 NULL）
	Phase        string `json:"phase"`        // idling / running / commands / interval / paused / done
	Countdown    int    `json:"countdown"`    // 阶段倒计时剩余秒
	CountdownTo  string `json:"countdownTo"`  // powerOn / powerOff / ""
	CmdIndex     int    `json:"cmdIndex"`     // 当前命令下标，-1 表示不在命令阶段
	CmdPhase     string `json:"cmdPhase"`     // exec / wait / ""
	CmdCountdown int    `json:"cmdCountdown"` // 当前命令数字的倒计时剩余秒
	// DeviceProgress 是每台设备各自的命令进度（按设备 ID）。
	// 多设备并行时各跑各的，界面按当前选中的设备取自己那条；
	// 上面的 CmdIndex/CmdPhase/CmdCountdown 只保留“最后一次写入”，仅为兼容旧字段。
	DeviceProgress map[string]DeviceProgress `json:"deviceProgress"`
	LogPath      string `json:"logPath"`      // 本次日志文件路径（未开日志为空）
	CsvPath      string `json:"csvPath"`      // 本次功耗文件路径（未开功耗为空）
	PingState    string `json:"pingState"`    // PING 状态："" 未检测 / running 检测中 / ok 通过 / fail 未通过
	Message      string `json:"message"`      // 结束原因等提示
}

// DeviceProgress 是单台设备的命令进度。
type DeviceProgress struct {
	CmdIndex     int    `json:"cmdIndex"`     // 当前命令下标，-1 表示这台设备不在命令阶段
	CmdPhase     string `json:"cmdPhase"`     // exec / wait / ""
	CmdCountdown int    `json:"cmdCountdown"` // 当前命令数字的倒计时剩余秒
}

// taskEngine 持有运行状态与串口送来的数据。
type taskEngine struct {
	mu        sync.Mutex
	logMu     sync.Mutex // 串行化任务日志的写入（任务 goroutine 与读串口 goroutine 并发写）
	logSealed bool       // 总结写完就封口，之后的 RX 尾巴不会再追加到总结后面（logMu 保护）
	rt        TaskRuntime
	stopCh    chan struct{}
	decision  chan string // 异常暂停时的决定："end" 结束任务 / "skip" 跳过本轮
	rx        rxChan      // 默认接收上下文（单设备 / 旧路径与测试用）
	curVal    float64
	hasCurr   bool
	csvCnt    int
	devLogsMu sync.Mutex
	devLogs   map[string]*deviceLogWriter // 任务运行中各设备的日志（任务启动时登记）
	logPath   string
	csvPath   string
}

// --- 提供给前端的接口 ---

// StartTask 启动任务；返回空串表示成功，否则是给界面显示的失败原因。
func (a *App) StartTask(opts TaskRunOptions) string {
	t := &a.task
	t.mu.Lock()
	if t.rt.Running {
		t.mu.Unlock()
		return "任务已在运行中"
	}
	t.mu.Unlock()

	if len(a.taskSessions()) == 0 {
		return "没有已连接的设备，请先在 DEVICE 页连接"
	}

	cfg := a.GetTaskConfig()
	sessions := a.taskSessions()
	// 每台设备可以各自选一套命令集合（devices.ini 的 CmdSet）；没选就跟随 AUTO CMD 当前集合。
	cmdsByDevice, err := a.deviceTaskCmds(sessions)
	if err != nil {
		return err.Error()
	}
	anyCmds := hasDeviceCmds(cmdsByDevice)
	// PING 开启时允许空命令列表：那就是「只做连通性检查」的任务，
	// 正常次数就等于 PING 通过的轮数。命令测试关闭时也需要命令走到这里，
	// 因为「不测命令 + 不测 PING」的任务跑起来什么也做不了，应当直接拒绝。
	if !anyCmds && !cfg.PingEnable {
		return "AUTO CMD 里还没有命令"
	}

	// PING 地址在启动时先校验一次，免得跑到一半才发现打不到目标。
	if cfg.PingEnable && !validIPv4(cfg.PingIP) {
		return "PING 目标地址无效：" + cfg.PingIP
	}

	device, ok := a.findPwrDevice(opts.DeviceName)
	if !ok {
		return "没有找到电源设备：" + opts.DeviceName
	}

	// 电源指令走设备自己的 COM 口，所以必须配端口，而且不能和已连接的串口设备是同一个。
	// 只查“已连接”的串口设备：配置里存在但没连的串口不会占用 COM 口，不该拦住任务。
	if strings.TrimSpace(device.Port) == "" {
		return "设备 " + device.Name + " 没有配置 COM 端口"
	}
	// 旧路径（没配设备、直接用 SERIAL 页那条连接）先按原来的文案提示。
	if a.isConnected && a.connType == TypeSerial && strings.TrimSpace(a.serialPortName) != "" &&
		strings.EqualFold(a.serialPortName, device.Port) {
		return "电源端口 " + device.Port + " 不能与 SERIAL 端口 " + a.serialPortName + " 相同"
	}
	for _, sess := range a.taskSessions() {
		if sess.id() == legacySessionID {
			continue // 上面已经按 SERIAL 文案处理过
		}
		if name, conflict := powerPortConflict(sess, device.Port); conflict {
			return "电源端口 " + device.Port + " 不能与设备「" + name + "」的串口相同"
		}
	}

	// 上电 / 掉电先各编码一次：非法内容在启动时就报出来，而不是跑到一半才失败。
	if _, err := encodeCmdPayload(device.PowerOn, device.PowerOnHex, device.PowerOnEnter); err != nil {
		return "PWR-ON 编码失败：" + err.Error()
	}
	if _, err := encodeCmdPayload(device.PowerOff, device.PowerOffHex, device.PowerOffEnter); err != nil {
		return "PWR-OFF 编码失败：" + err.Error()
	}
	// 使能命令同样先编码一次：HEX 缺省为开，填了 ASCII 时要在启动时就报错。
	if strings.TrimSpace(device.PowerEnable) != "" {
		if _, err := encodeCmdPayload(device.PowerEnable, device.PowerEnableHex, device.PowerEnableEnter); err != nil {
			return "使能命令无效：" + err.Error()
		}
	}

	// {AND} 只对接收判定有意义：TX 命令里出现多半是写错了位置，启动前就拦下来。
	// 关闭命令测试时也拦：配置本身是错的，早点暴露比开跑后才发现好。
	// 多设备各用各的命令集，提示里带上设备名，免得不知道是哪一份配置错了。
	for _, s := range sessions {
		for i, cmd := range cmdsByDevice[s.id()] {
			if !strings.EqualFold(cmd.Type, "RX") && hasAndSeparator(cmd.Text) {
				where := ""
				if len(sessions) > 1 {
					where = "设备「" + s.info().Name + "」的"
				}
				return fmt.Sprintf("%s命令 %d 里出现了 {AND}，它只能用在接收判定（RX）命令里", where, i+1)
			}
		}
	}

	// 打开电源口；失败时立刻返回，不留下半启动的任务。
	if err := a.openPwrDevice(device); err != nil {
		return "打开电源端口 " + device.Port + " 失败：" + err.Error()
	}

	t.reset(cfg)
	go a.runTask(cfg, cmdsByDevice, device, opts)
	return ""
}

// hasDeviceCmds 判断至少有一台设备本轮有命令要跑（命令集可能只配了部分设备）。
func hasDeviceCmds(cmdsByDevice map[string][]AutoCmd) bool {
	for _, list := range cmdsByDevice {
		if len(list) > 0 {
			return true
		}
	}
	return false
}

// filterAutoCmds 丢掉空命令：否则会多发一个空回车，看起来像“多跑了一条命令”。
func filterAutoCmds(cmds []AutoCmd) []AutoCmd {
	filtered := make([]AutoCmd, 0, len(cmds))
	for _, c := range cmds {
		if strings.TrimSpace(c.Text) != "" {
			filtered = append(filtered, c)
		}
	}
	return filtered
}

// deviceTaskCmds 解析每台已连接设备本轮要执行的命令列表：
// 设备配了命令集（devices.ini 的 CmdSet）就读那套文件，没配就用「默认」集合。
// 注意这里不能跟随 AUTO CMD 当前集合：否则把 A 设备切到 B 设备时，A 的命令会变成 B 的。
func (a *App) deviceTaskCmds(sessions []*deviceSession) (map[string][]AutoCmd, error) {
	root := autoCmdRoot()
	out := make(map[string][]AutoCmd, len(sessions))
	for _, s := range sessions {
		set := strings.TrimSpace(s.cfg.CmdSet)
		if set == "" {
			set = autoCmdDefaultSetName
		}
		data, err := os.ReadFile(autoCmdSetPath(root, set))
		if err != nil {
			return nil, fmt.Errorf("设备「%s」的命令集「%s」读取失败：%v", s.info().Name, set, err)
		}
		out[s.id()] = filterAutoCmds(parseAutoCmdsText(string(data)))
	}
	return out, nil
}

// powerPortConflict 判断某个已连接设备是否占用了电源口。
// 只有串口设备会占用 COM 口；SSH 设备与电源口无关。配置里存在但没连接的串口不占用，
// 所以这里只接收 taskSessions() 的结果（已连接），不去查 GetDeviceConfigs()。
func powerPortConflict(sess *deviceSession, port string) (string, bool) {
	if sess == nil || sess.cfg.Kind != DeviceSerial {
		return "", false
	}
	if !strings.EqualFold(strings.TrimSpace(sess.cfg.Port), strings.TrimSpace(port)) {
		return "", false
	}
	return sess.cfg.Name, true
}

// StopTask 请求停止。异常暂停时任务 goroutine 正卡在等待决定上，所以走与 EndTask
// 相同的收尾路径（投 "end"），否则它会一直等下去、界面也会留下一个永远跑不完的任务。
func (a *App) StopTask() string {
	t := &a.task
	t.mu.Lock()
	running := t.rt.Running
	paused := t.rt.Paused
	decision := t.decision
	t.mu.Unlock()
	if !running {
		return "任务未在运行"
	}
	if paused && decision != nil {
		select {
		case decision <- "end":
			// 投递成功也顺手关掉 stopCh：万一 runTask 刚好在这几微秒里结束了暂停，
			// 这次“停止”依然会生效。
			t.closeStop()
			return ""
		default:
		}
		// 通道里已经有一个决定（连点了两下），或者暂停刚好结束：
		// 退回普通停止路径，关掉 stopCh 两边都能兜住，这次点击不会丢。
	}
	t.closeStop()
	return ""
}

// EndTask 结束整个任务：异常暂停中先掉电，然后不再跑下一轮。
func (a *App) EndTask() string {
	if !a.postPauseDecision("end") {
		return "当前不在异常暂停状态"
	}
	// 投递成功也关掉 stopCh：暂停恰好结束的极小窗口里，这次“结束”同样要生效。
	a.task.closeStop()
	return ""
}

// SkipRound 跳过本轮：掉电、照常走间隔倒计时，然后继续下一轮，但这一轮不计正常次数。
// 这里不能像 EndTask 那样顺手关 stopCh：runTask 在间隔前会检查 stopped()，
// 关掉就会把“跳过”退化成“结束任务”。
func (a *App) SkipRound() string {
	if !a.postPauseDecision("skip") {
		return "当前不在异常暂停状态"
	}
	return ""
}

// ResumeTask 是 SkipRound 的兼容别名：旧界面的「继续」按钮还在调它。
func (a *App) ResumeTask() string {
	if !a.postPauseDecision("skip") {
		return "当前没有暂停"
	}
	return ""
}

// postPauseDecision 在“异常暂停”中投递一次决定。通道容量只有 1：
// 连点两次时以最后一次为准（先丢掉还没被取走的旧决定），任务 goroutine 不会卡住。
func (a *App) postPauseDecision(action string) bool {
	t := &a.task
	t.mu.Lock()
	paused := t.rt.Running && t.rt.Paused
	decision := t.decision
	t.mu.Unlock()
	if !paused || decision == nil {
		return false
	}
	select {
	case decision <- action:
		return true
	default:
	}
	select {
	case <-decision:
	default:
	}
	select {
	case decision <- action:
		return true
	default:
		return false
	}
}

// closeStop 关闭 stopCh（已关闭则跳过）。暂停决定投递成功后也调用它，
// 保证“结束 / 停止”在暂停刚好结束的极小窗口里同样生效。
func (t *taskEngine) closeStop() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.stopCh == nil {
		return
	}
	select {
	case <-t.stopCh:
	default:
		close(t.stopCh)
	}
}

// GetTaskRuntime 返回状态快照（界面每 200ms 轮询一次）。
func (a *App) GetTaskRuntime() TaskRuntime {
	t := &a.task
	t.mu.Lock()
	defer t.mu.Unlock()
	rt := t.rt
	// 快照必须深拷贝：DeviceProgress 是 map，直接返回会在 JSON 序列化时
	// 和任务 goroutine 的写入撞上（data race）。
	if len(t.rt.DeviceProgress) > 0 {
		rt.DeviceProgress = make(map[string]DeviceProgress, len(t.rt.DeviceProgress))
		for id, p := range t.rt.DeviceProgress {
			rt.DeviceProgress[id] = p
		}
	}
	return rt
}

// --- 内部实现 ---

func (t *taskEngine) reset(cfg TaskConfig) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.rt = TaskRuntime{
		Running:     true,
		RunCount:    cfg.RunCount,
		CmdIndex:    -1,
		DeviceProgress: map[string]DeviceProgress{},
		Phase:       "running",
		LogPath:     t.logPath,
		CsvPath:     t.csvPath,
		CountdownTo: "powerOff",
		Current:     "",
	}
	t.rx.clear()
	t.curVal = 0
	t.hasCurr = false
	t.csvCnt = 0
	t.stopCh = make(chan struct{})
	t.decision = make(chan string, 1)
	t.logMu.Lock()
	t.logSealed = false
	t.logMu.Unlock()
}

func (t *taskEngine) set(fn func(rt *TaskRuntime)) {
	t.mu.Lock()
	fn(&t.rt)
	t.mu.Unlock()
}

// setCmd 更新某台设备自己的命令进度，并把全局三个 Cmd 字段镜像成“最后一次写入”。
// 多设备并行时每台设备只写自己那条；界面按选中设备读 DeviceProgress，
// 不会再出现“切到哪台都显示最后动过那台”的问题。
func (t *taskEngine) setCmd(id string, fn func(p *DeviceProgress)) {
	t.mu.Lock()
	if t.rt.DeviceProgress == nil {
		t.rt.DeviceProgress = map[string]DeviceProgress{}
	}
	p := t.rt.DeviceProgress[id]
	fn(&p)
	t.rt.DeviceProgress[id] = p
	t.rt.CmdIndex, t.rt.CmdPhase, t.rt.CmdCountdown = p.CmdIndex, p.CmdPhase, p.CmdCountdown
	t.mu.Unlock()
}

func (t *taskEngine) stopped() bool {
	select {
	case <-t.stopCh:
		return true
	default:
		return false
	}
}

// sleep 等待 d，期间可被停止打断；返回 true 表示正常等完。
func (t *taskEngine) sleep(d time.Duration) bool {
	if d <= 0 {
		return !t.stopped()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-t.stopCh:
		return false
	case <-timer.C:
		return true
	}
}

// clearRx 清空接收缓冲：RX 只认“开始等待之后”到达的数据。
func (t *taskEngine) clearRx() {
	t.rx.clear()
}

// startDeadlineTicker 在运行窗口内持续刷新“N 秒后掉电”，
// 这样命令还在执行时 TASK STATUS 也能看到掉电倒计时（返回的函数用于停止刷新）。
func (t *taskEngine) startDeadlineTicker(deadline time.Time) func() {
	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.stopCh:
				return
			case <-ticker.C:
				remaining := int(time.Until(deadline).Seconds() + 0.999)
				if remaining < 0 {
					remaining = 0
				}
				t.set(func(rt *TaskRuntime) {
					if rt.Phase == "paused" {
						return
					}
					rt.Countdown = remaining
					rt.CountdownTo = "powerOff"
				})
			}
		}
	}()
	var once sync.Once
	return func() { once.Do(func() { close(done) }) }
}

// countdown 以 1 秒粒度刷新阶段倒计时，直到到点或停止。
func (t *taskEngine) countdown(until time.Time, phase, to string) bool {
	last := -1
	for {
		remaining := int(time.Until(until).Seconds() + 0.999)
		if remaining < 0 {
			remaining = 0
		}
		if remaining != last {
			last = remaining
			t.set(func(rt *TaskRuntime) {
				rt.Phase = phase
				rt.Countdown = remaining
				rt.CountdownTo = to
			})
		}
		if remaining == 0 {
			return true
		}
		if !t.sleep(100 * time.Millisecond) {
			return false
		}
	}
}

// waitForMatch 在 until 之前等待 RX 数据里出现 needle（needle 为空视为立刻匹配）。
func (t *taskEngine) waitForMatch(needle string, until time.Time) bool {
	return t.waitForMatchOn(&t.rx, needle, until)
}

// waitForMatchOn 在指定设备的接收上下文里等待 needle。
func (t *taskEngine) waitForMatchOn(rx *rxChan, needle string, until time.Time) bool {
	for {
		buf := rx.text()
		if needle == "" || strings.Contains(buf, needle) {
			return true
		}
		if !time.Now().Before(until) {
			return false
		}
		if !t.sleep(50 * time.Millisecond) {
			return false
		}
	}
}

// waitForMatchAll 等待多段期望全部出现过（顺序不限，命中即记）。
// 每段一旦命中就永久算命中：终端只保留最近 vtMaxRunes 个字符，大段输出会把
// 早出现的段落挤出窗口，若每次都重新过滤就会误报缺失。
// 返回的 missing 只含"从未出现过"的段；任务被停止时返回 false, nil。
func (t *taskEngine) waitForMatchAll(parts []string, until time.Time) (bool, []string) {
	return t.waitForMatchAllOn(&t.rx, parts, until)
}

// waitForMatchAllOn 在指定设备的接收上下文里等待多段期望。
func (t *taskEngine) waitForMatchAllOn(rx *rxChan, parts []string, until time.Time) (bool, []string) {
	seen := make([]bool, len(parts))
	for {
		buf := rx.text()
		all := true
		for i, part := range parts {
			if seen[i] {
				continue
			}
			if strings.Contains(buf, part) {
				seen[i] = true
				continue
			}
			all = false
		}
		if all {
			return true, nil
		}
		if !time.Now().Before(until) {
			missing := make([]string, 0, len(parts))
			for i, part := range parts {
				if !seen[i] {
					missing = append(missing, part)
				}
			}
			return false, missing
		}
		if !t.sleep(50 * time.Millisecond) {
			return false, nil
		}
	}
}

// quoteMissingParts 把缺失段拼成 "A"、"B"，供 [CMD] 行使用。
func quoteMissingParts(parts []string) string {
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		out = append(out, strconv.Quote(part))
	}
	return strings.Join(out, "、")
}

// feed 由读串口线程调用，喂入被测设备数据（同时用于 RX 匹配、日志、电流解析）。
func (t *taskEngine) feed(data []byte) {
	t.feedOn(&t.rx, data)
}

// feedOn 把数据喂进指定设备的接收上下文；日志与电流解析仍走引擎的全局状态。
func (t *taskEngine) feedOn(rx *rxChan, data []byte) {
	t.mu.Lock()
	if !t.rt.Running {
		t.mu.Unlock()
		return
	}
	t.mu.Unlock()

	// RX 匹配用「屏幕文本」：控制序列已被吞掉、退格按列走，
	// 所以 grep --color 包在目标词两端的转义不会破坏匹配。
	// 日志与电流解析共用同一份「去掉控制序列」的文本：串口分片会把 ESC 序列劈开，
	// 所以清洗状态必须保存在 rxChan 里，不能按块各自清一遍。
	plain := rx.feed(data)

	t.mu.Lock()
	t.rt.Current, t.curVal, t.hasCurr = parseCurrentChunk(plain, t.curVal, t.hasCurr)
	logPath := t.logPath
	t.mu.Unlock()

	if logPath != "" {
		// 日志保留 \r \n \b 等排版字符（append-only，不改写历史）
		t.appendTaskLog(logPath, plain)
	}
}

// appendFile 打开 → 追加 → 关闭，不长期占用文件。
func appendFile(path, text string) {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	_, _ = f.WriteString(text)
	_ = f.Close()
}

// appendTaskLog 是任务日志的统一写入口：日志按“打开 → 追加 → 关闭”写，
// 任务 goroutine（横幅 / TX 行）和读串口 goroutine（RX 数据）会并发写同一个文件，
// 必须用 logMu 串行化，否则两段内容会交错。
func (t *taskEngine) appendTaskLog(logPath, text string) {
	if logPath == "" {
		return
	}
	t.logMu.Lock()
	defer t.logMu.Unlock()
	if t.logSealed {
		return
	}
	appendFile(logPath, text)
}

// sealTaskLog 把总结写成日志的最后一段并封口：之后的 RX 数据不再追加，
// 否则设备在收尾瞬间吐出的字节会排到「任务总结」后面（feed 在读锁里看过 Running
// 之后才写文件，只靠 Running=false 挡不住这段尾巴）。
func (t *taskEngine) sealTaskLog(logPath, text string) {
	if logPath == "" {
		return
	}
	t.logMu.Lock()
	defer t.logMu.Unlock()
	if t.logSealed {
		return
	}
	t.logSealed = true
	appendFile(logPath, text)
}

// appendMarkedLog 写一行带标记的日志（line 含末尾换行）：日志里的 RX 数据可能不带换行
// （甚至什么都还没写），不加前置换行就会把这一行粘在上一段 RX 字节后面。
// “看最后一个字节 + 追加”必须在同一把锁里完成，否则 RX 数据可能插在中间，
// 前置换行就白算了（会得到 ...\nOK[TX ...] 这种粘在一起的日志）。
func (t *taskEngine) appendMarkedLog(logPath, line string) {
	if logPath == "" {
		return
	}
	t.logMu.Lock()
	defer t.logMu.Unlock()
	if t.logSealed {
		return
	}
	prefix := ""
	if last, ok := lastFileByte(logPath); ok && last != '\n' {
		prefix = "\n"
	}
	appendFile(logPath, prefix+line)
}

// appendTxLog 把任务发出的一条 TX 命令记进日志：[TX 15:04:05] 正文。
// at 由调用方统一取一次时间，保证日志行和 task-tx 事件的时间一致。
func (t *taskEngine) appendTxLog(logPath, at, text string) {
	t.appendMarkedLog(logPath, "[TX "+at+"] "+text+"\n")
}

// cmdLogLine 是「这一轮命令没跑完」的日志行，写清第几轮、失败在哪一步。
func cmdLogLine(at string, round int, reason string) string {
	return "[CMD " + at + "] 第 " + strconv.Itoa(round) + " 次测试未完成：" + reason + "\n"
}

// lastFileByte 读文件的最后一个字节，用来判断日志是否已经以换行结尾。
func lastFileByte(path string) (byte, bool) {
	f, err := os.Open(path)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	if _, err := f.Seek(-1, io.SeekEnd); err != nil {
		return 0, false
	}
	var b [1]byte
	if _, err := f.Read(b[:]); err != nil {
		return 0, false
	}
	return b[0], true
}

// csvAppend 每 0.5 秒写一个采样点：英文逗号分隔，每 50 个换行。
func (t *taskEngine) csvAppend(path, value string) {
	t.csvCnt++
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	idx := t.csvCnt - 1
	switch {
	case idx == 0:
		_, _ = f.WriteString(value)
	case idx%50 == 0:
		_, _ = f.WriteString("\n" + value)
	default:
		_, _ = f.WriteString("," + value)
	}
	_ = f.Close()
}

// startCsvSampler 在“已上电”期间每 0.5 秒记录一次电流；返回停止函数。
func (t *taskEngine) startCsvSampler(path string) func() {
	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				t.mu.Lock()
				powered := t.rt.PowerOn
				value := t.rt.Current
				t.mu.Unlock()
				if !powered {
					continue
				}
				if value == "" {
					value = "NULL"
				}
				t.csvAppend(path, value)
			}
		}
	}()
	return func() { close(done) }
}

// parseCurrentChunk 从一段数据里挑出电流值（形如 "12.3" / "12.3A" / "12.3 A"），没有则保持原值。
func parseCurrentChunk(chunk string, last float64, has bool) (string, float64, bool) {
	fields := strings.Fields(chunk)
	for i := len(fields) - 1; i >= 0; i-- {
		field := strings.TrimSuffix(strings.TrimSuffix(fields[i], "A"), "a")
		if field == "" {
			continue
		}
		if v, err := strconv.ParseFloat(field, 64); err == nil {
			return formatCurrent(v, true), v, true
		}
	}
	return formatCurrent(last, has), last, has
}

// formatCurrent 按“两位整数 + 一位小数”格式化；无数据返回空串（界面显示 NULL）。
func formatCurrent(v float64, has bool) string {
	if !has {
		return ""
	}
	tenths := int(v*10 + 0.5)
	return fmt.Sprintf("%02d.%d", tenths/10, tenths%10)
}

// runPingCheck 在「命令跑完、运行时间到」之后探测一次目标地址，返回成功回包数。
// 期间 TASK STATUS 显示 Phase="ping"；用户点停止会取消 ctx，让 ping.exe 立刻退出。
func (a *App) runPingCheck(ip string) (int, error) {
	t := &a.task
	t.set(func(rt *TaskRuntime) {
		rt.Phase = "ping"
		rt.PingState = "running"
		rt.Message = "正在 PING " + ip + "…"
		rt.Countdown = 0
		rt.CountdownTo = ""
		rt.CmdIndex = -1
		rt.CmdPhase = ""
		rt.CmdCountdown = 0
	})

	ctx, cancel := context.WithTimeout(context.Background(), pingTimeout)
	defer cancel()
	done := make(chan struct{})
	go func() {
		select {
		case <-t.stopCh:
			cancel()
		case <-done:
		}
	}()

	recv, err := pingProbe(ctx, ip)
	close(done)
	t.set(func(rt *TaskRuntime) { rt.Message = "" })
	return recv, err
}

// taskLogBanner 生成带 * 框的起始 / 停止标识，便于在日志里一眼定位。
func taskLogBanner(title, device string) string {
	star := strings.Repeat("*", 60)
	return "\n" + star + "\n" +
		"* " + title + "\n" +
		"* 电源设备：" + device + "\n" +
		"* 时间：" + time.Now().Format("2006-01-02 15:04:05") + "\n" +
		star + "\n"
}

// taskLogDir 返回日志 / CSV 目录（默认 exe 同目录，可用 SERIALMATEX_LOGDIR 覆盖）。
func taskLogDir() string {
	if dir := os.Getenv("SERIALMATEX_LOGDIR"); dir != "" {
		return dir
	}
	exePath, err := os.Executable()
	if err != nil {
		return "."
	}
	return filepath.Dir(exePath)
}

// findPwrDevice 在 pwr_dev.ini 里按名字找设备。
func (a *App) findPwrDevice(name string) (PwrDevice, bool) {
	for _, dev := range a.GetPwrDevices() {
		if dev.Name == name {
			return dev, true
		}
	}
	return PwrDevice{}, false
}

// sendBytes 把电源指令按设备配置（HEX / 回车）编码后写到电源口。
func (a *App) sendBytes(text string, asHex, withEnter bool) error {
	payload, err := encodeCmdPayload(text, asHex, withEnter)
	if err != nil {
		return err
	}
	return a.writePwrPort(payload)
}

// taskSendHook 只给测试用：替换真正的发送实现，便于断言发出的字节。
var taskSendHook func(string) string

// noteHook 只给测试用：接住会话标记（命中 / 使能），避免依赖 Wails 上下文。
// 为 nil 时走 a.emitTaskNote 推给界面。
var noteHook func(at, text string)

// note 写一行会话标记：既进日志文件，也推事件给界面（终端里显示成带色注释行）。
func (a *App) note(logPath, at, text string) {
	a.task.appendMarkedLog(logPath, text+"\n")
	if noteHook != nil {
		noteHook(at, text)
		return
	}
	a.emitTaskNote(at, text)
}

// savePowerEnabled 控制“保存功耗”是否可用。
// 当前版本按需求把它固定在“关”：界面置灰，CSV 采样也不会启动。
const savePowerEnabled = false

// taskSend 发一段原始数据（测试时可被 taskSendHook 拦下）。
func (a *App) taskSend(data string) string {
	if taskSendHook != nil {
		return taskSendHook(data)
	}
	return a.SendData(data)
}

// parseHexBytes 解析空格分隔的十六进制字节串。
func parseHexBytes(text string) ([]byte, error) {
	fields := strings.Fields(strings.TrimSpace(text))
	if len(fields) == 0 {
		return nil, fmt.Errorf("内容为空")
	}
	out := make([]byte, 0, len(fields))
	for _, f := range fields {
		clean := strings.TrimPrefix(strings.TrimPrefix(f, "0x"), "0X")
		if clean == "" || len(clean) > 2 {
			return nil, fmt.Errorf("非法字节 %q", f)
		}
		v, err := strconv.ParseUint(clean, 16, 8)
		if err != nil {
			return nil, fmt.Errorf("非法字节 %q", f)
		}
		out = append(out, byte(v))
	}
	return out, nil
}
