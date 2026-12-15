package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// legacySessionID 是 taskSessions 为“旧 SERIAL 页连接”合成的会话 ID。
const legacySessionID = "legacy-serial"

// notifyNote 把会话标记推给界面；测试里 noteHook 会接住它。
// 日志落盘由调用方负责（多设备时一条标记要写进每台设备的日志）。
func (a *App) notifyNote(at, text string) {
	if noteHook != nil {
		noteHook(at, text)
		return
	}
	a.emitTaskNote(at, text)
}

// taskSessions 返回当前已连接的设备（按界面顺序）。
// 兼容旧路径：没配设备但 SERIAL 页连着串口时，合成一个“串口”会话，
// 让旧行为（直接连串口跑任务）和既有测试继续可用。
func (a *App) taskSessions() []*deviceSession {
	a.devMu.Lock()
	sessions := make([]*deviceSession, 0, len(a.devices))
	for _, s := range a.devices {
		s.mu.Lock()
		ok := s.connected
		s.mu.Unlock()
		if ok {
			sessions = append(sessions, s)
		}
	}
	a.devMu.Unlock()

	if len(sessions) == 0 && a.isConnected && a.connType == TypeSerial {
		name := strings.TrimSpace(a.serialPortName)
		if name == "" {
			name = "串口"
		}
		legacy := &deviceSession{
			cfg:       DeviceConfig{ID: legacySessionID, Name: name, Kind: DeviceSerial, Port: a.serialPortName},
			connected: true,
			ring:      newRxRing(rxRingCapacity),
			rx:        &a.task.rx, // 旧读串口路径喂的是引擎的默认接收上下文
		}
		legacy.sendHook = func(text string) error {
			res := a.taskSend(text)
			if strings.HasPrefix(res, "Error") || strings.HasPrefix(res, "Send") {
				return fmt.Errorf("%s", res)
			}
			return nil
		}
		sessions = append(sessions, legacy)
	}
	return sessions
}

// sanitizeLogName 把设备名变成安全的文件名片段。
func sanitizeLogName(name string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(name) {
		switch {
		case r == '/' || r == '\\' || r == ':' || r == '*' || r == '?' ||
			r == '"' || r == '<' || r == '>' || r == '|' || r < 0x20:
			b.WriteRune('_')
		case unicode.IsSpace(r):
			b.WriteRune('_')
		default:
			b.WriteRune(r)
		}
	}
	out := strings.Trim(b.String(), "_. ")
	if out == "" {
		return "device"
	}
	return out
}

// deviceCmdResult 是一台设备跑完本轮命令后的结果。
type deviceCmdResult struct {
	id       string
	name     string
	complete bool
	reason   string
}

// runCommandsEverywhere 让所有设备并行执行各自那份命令。
// 每台设备的命令来自 cmdsByDevice（设备选了命令集就用那套，否则用当前集合），
// 任何一台失败就取消其余设备（它们会尽快返回），只有第一台失败带原因。
func (a *App) runCommandsEverywhere(sessions []*deviceSession, cmdsByDevice map[string][]AutoCmd, deadline time.Time) (complete bool, failReason, failedID string) {
	if len(sessions) == 0 {
		return true, "", ""
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	results := make(chan deviceCmdResult, len(sessions))
	var wg sync.WaitGroup
	for _, s := range sessions {
		wg.Add(1)
		go func(s *deviceSession) {
			defer wg.Done()
			ok, reason := a.runCommandsOn(s, cmdsByDevice[s.id()], deadline, ctx)
			results <- deviceCmdResult{id: s.id(), name: s.info().Name, complete: ok, reason: reason}
		}(s)
	}
	go func() {
		wg.Wait()
		close(results)
	}()

	complete, failReason, failedID = true, "", ""
	var failures []deviceCmdResult
	for r := range results {
		if r.complete {
			continue
		}
		if complete {
			complete = false
			cancel() // 其他设备不再继续往下发命令
		}
		failures = append(failures, r)
	}
	if len(failures) == 0 {
		return true, "", ""
	}
	// 报告哪一台：优先“自己真的没通过”的，其次按设备顺序取第一台。
	// 同一时刻超时（或一台失败导致其余被取消）时，结果到达顺序是随机的，
	// 直接取第一个会让提示里的设备名来回跳。
	pick := failures[0]
	for _, f := range failures {
		if isCancelledReason(pick.reason) && !isCancelledReason(f.reason) {
			pick = f
		}
	}
	for _, f := range failures {
		if isCancelledReason(f.reason) {
			continue
		}
		if isCancelledReason(pick.reason) || failureOrder(sessions, f.id) < failureOrder(sessions, pick.id) {
			pick = f
		}
	}
	failReason = "设备「" + pick.name + "」：" + pick.reason
	failedID = pick.id
	return complete, failReason, failedID
}

// isCancelledReason 判断失败原因是不是“被别的设备取消”，这种原因不该被当成主因。
func isCancelledReason(reason string) bool {
	return strings.Contains(reason, "已取消")
}

// failureOrder 返回设备在列表里的下标；找不到时给一个很大的值。
func failureOrder(sessions []*deviceSession, id string) int {
	for i, s := range sessions {
		if s.id() == id {
			return i
		}
	}
	return len(sessions) + 1
}

// runCommandsOn 在 deadline 之前给一台设备依次执行命令。
// complete 为 false 时 reason 说明卡在哪一步（日志里的 [CMD] 行靠它定位）。
func (a *App) runCommandsOn(s *deviceSession, cmds []AutoCmd, deadline time.Time, ctx context.Context) (bool, string) {
	t := &a.task
	log := t.deviceLog(s.id())

	// txSinceClear 记录“上次清空接收上下文之后是否发过 TX”。
	// 设备对 TX 的应答可能在 RX 步骤开始之前就已到达（无延时立刻回复时必然如此），
	// 这时 RX 不能再清缓冲，否则会把已到达的应答清掉——表现为
	// RX MONITOR 里看得到数据，RX 判定却永远不命中。
	txSinceClear := false

	for i, cmd := range cmds {
		if t.stopped() {
			return false, fmt.Sprintf("命令 %d 未执行：任务已停止", i+1)
		}
		if ctx.Err() != nil {
			return false, fmt.Sprintf("命令 %d 未执行：其他设备未通过，已取消", i+1)
		}
		if !time.Now().Before(deadline) {
			return false, fmt.Sprintf("运行时间内没轮到命令 %d（%s %q）", i+1, cmd.Type, cmd.Text)
		}

		t.setCmd(s.id(), func(p *DeviceProgress) {
			p.CmdIndex = i
			p.CmdPhase = "exec"
			p.CmdCountdown = 0
		})
		t.set(func(rt *TaskRuntime) { rt.Phase = "commands" })

		if strings.EqualFold(cmd.Type, "RX") {
			// 前面发过 TX：缓冲里留着的就是这条 TX 的应答（含延时期间到达的），直接判定；
			// 没有前置 TX（RX 开头或连续 RX）：清空缓冲，避免上一轮/上一条的旧数据立刻命中。
			if !txSinceClear {
				s.rx.clear()
			}
			txSinceClear = false
			parts := splitRxExpectations(cmd.Text)
			matched := false
			var missing []string
			switch {
			case len(parts) == 0:
				matched = true
			case len(parts) == 1 && !hasAndSeparator(cmd.Text):
				matched = t.waitForMatchCtx(s.rx, cmd.Text, deadline, ctx)
			default:
				matched, missing = t.waitForMatchAllCtx(s.rx, parts, deadline, ctx)
			}
			if !matched {
				if t.stopped() {
					return false, fmt.Sprintf("命令 %d 未执行完：任务已停止", i+1)
				}
				if ctx.Err() != nil {
					return false, fmt.Sprintf("命令 %d 未执行完：其他设备未通过，已取消", i+1)
				}
				// 失败时把「判定缓冲里到底有没有数据」说清楚：
				// 只报“没收到匹配数据”时，RX MONITOR 里明明有输出会让人以为是丢判定，
				// 其实常见的是收到了数据但不是期望的内容（例如设备停在 Bootloader 命令行）。
				got := s.rx.text()
				at := time.Now().Format("15:04:05")
				log.appendMarked(rxMissLogLine(at, i+1, cmd.Type, cmd.Text, got, missing) + "\n")
				hint := rxMissHint(got)
				if missing != nil {
					return false, fmt.Sprintf("命令 %d（%s %q）在运行时间内缺少 %d 段：%s%s",
						i+1, cmd.Type, cmd.Text, len(missing), quoteMissingParts(missing), hint)
				}
				return false, fmt.Sprintf("命令 %d（%s %q）在运行时间内没收到匹配数据%s", i+1, cmd.Type, cmd.Text, hint)
			}
			at := time.Now().Format("15:04:05")
			line := "[RX 命中 " + at + "] 命令 " + strconv.Itoa(i+1) +
				"（RX \"" + formatCmdLogText(cmd.Text, false) + "\"）"
			log.appendMarked(line + "\n")
			a.notifyNote(at, line)
		} else {
			// 发送之前清空：这条命令的应答（哪怕零延时立刻回来）一定落在清空之后，
			// 后续 RX 步骤能完整看到；若放到 RX 开始时再清，快应答会被清掉。
			s.rx.clear()
			txSinceClear = true
			// 方向键按远端终端当前模式展开：minicom 等全屏程序开着 DECCKM，
			// 必须发 SS3（ESC O B），发 CSI 会被 ncurses 当成单独 ESC 而退出菜单。
			payload, encErr := encodeCmdPayloadMode(cmd.Text, cmd.Hex, cmd.Enter, s.appCursorKeys())
			if encErr != nil {
				t.set(func(rt *TaskRuntime) { rt.Message = fmt.Sprintf("第 %d 条命令编码失败：%v", i+1, encErr) })
				return false, fmt.Sprintf("命令 %d（%s %q）编码失败：%v", i+1, cmd.Type, cmd.Text, encErr)
			}
			if err := s.sendText(string(payload)); err != nil {
				t.set(func(rt *TaskRuntime) { rt.Message = "发送失败：" + err.Error() })
				return false, fmt.Sprintf("命令 %d（%s %q）发送失败：%v", i+1, cmd.Type, cmd.Text, err)
			}
			logText := formatCmdLogText(cmd.Text, cmd.Hex)
			at := time.Now().Format("15:04:05")
			log.appendMarked("[TX " + at + "] " + logText + "\n")
			a.emitTaskTx(at, logText)
		}

		if cmd.Number > 0 {
			until := time.Now().Add(time.Duration(cmd.Number) * time.Second)
			t.setCmd(s.id(), func(p *DeviceProgress) { p.CmdPhase = "wait"; p.CmdCountdown = cmd.Number })
			for {
				remaining := int(time.Until(until).Seconds() + 0.999)
				if remaining < 0 {
					remaining = 0
				}
				t.setCmd(s.id(), func(p *DeviceProgress) { p.CmdCountdown = remaining })
				if remaining == 0 || !time.Now().Before(deadline) {
					break
				}
				select {
				case <-ctx.Done():
					return false, fmt.Sprintf("命令 %d 未执行完：其他设备未通过，已取消", i+1)
				default:
				}
				if !t.sleep(100 * time.Millisecond) {
					return false, fmt.Sprintf("命令 %d 未执行完：任务已停止", i+1)
				}
			}
			if !time.Now().Before(deadline) {
				return false, fmt.Sprintf("运行时间在命令 %d 之后用完，剩余命令未执行", i+1)
			}
		}
	}

	t.setCmd(s.id(), func(p *DeviceProgress) { p.CmdIndex = -1; p.CmdPhase = ""; p.CmdCountdown = 0 })
	return true, ""
}

// rxMissHint 是 RX 判定失败时附在失败原因后面的一句短提示：
// 区分“根本没收到数据”和“收到了数据但不是期望的内容”。
func rxMissHint(got string) string {
	if strings.TrimSpace(got) == "" {
		return "（判定缓冲为空：这段时间没有收到任何数据）"
	}
	return fmt.Sprintf("（判定缓冲已收到 %d 个字符，但未包含全部期望文本）", utf8.RuneCountInString(got))
}

// rxMissLogLine 生成 RX 判定失败时写进设备日志的一行，附上判定缓冲里实际收到的内容预览。
// 只看 TASK STATUS 的短原因不够定位时，这行能直接看出设备当时在说什么。
func rxMissLogLine(at string, index int, typ, text, got string, missing []string) string {
	var b strings.Builder
	b.WriteString("[RX 未命中 " + at + "] 命令 " + strconv.Itoa(index) +
		"（" + typ + " \"" + formatCmdLogText(text, false) + "\"）")
	if len(missing) > 0 {
		b.WriteString("，缺少：" + quoteMissingParts(missing))
	}
	if strings.TrimSpace(got) == "" {
		b.WriteString("：判定缓冲为空，这段时间没有收到任何数据")
		return b.String()
	}
	b.WriteString(fmt.Sprintf("：判定缓冲已收到 %d 个字符，但未包含全部期望文本；实际内容：%s",
		utf8.RuneCountInString(got), rxPreview(got, 240)))
	return b.String()
}

// rxPreview 把判定缓冲文本压成适合写进一行日志的预览：
// 换行写成 ⏎、回车丢掉、制表符变空格、其它控制字符写成 �；
// 超过 max 个字符时保留开头和结尾各一半，中间用 … 省略。
func rxPreview(s string, max int) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\r':
			// vt 已经按回车定位过光标，预览里不再保留这个排版字符
		case r == '\n':
			b.WriteRune('⏎')
		case r == '\t':
			b.WriteRune(' ')
		case r < 0x20 || r == 0x7f:
			b.WriteRune('�')
		default:
			b.WriteRune(r)
		}
	}
	runes := []rune(b.String())
	if max > 0 && len(runes) > max {
		half := max / 2
		return "…" + string(runes[:half]) + " … " + string(runes[len(runes)-half:]) + "…"
	}
	return string(runes)
}

// waitForMatchCtx 是 waitForMatchOn 的可取消版本：其他设备失败后立即返回。
func (t *taskEngine) waitForMatchCtx(rx *rxChan, needle string, until time.Time, ctx context.Context) bool {
	for {
		if needle == "" || strings.Contains(rx.text(), needle) {
			return true
		}
		if !time.Now().Before(until) || t.stopped() {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// waitForMatchAllCtx 是 waitForMatchAllOn 的可取消版本。
func (t *taskEngine) waitForMatchAllCtx(rx *rxChan, parts []string, until time.Time, ctx context.Context) (bool, []string) {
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
		if !time.Now().Before(until) || t.stopped() || ctx.Err() != nil {
			missing := make([]string, 0, len(parts))
			for i, part := range parts {
				if !seen[i] {
					missing = append(missing, part)
				}
			}
			return false, missing
		}
		select {
		case <-ctx.Done():
			return false, nil
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// runTask 是任务主循环：所有已连接设备并行执行各自那份命令，
// 电源只有一块——上电 / 掉电各一次，任一台失败按「异常暂停」设置决定是否暂停。
func (a *App) runTask(cfg TaskConfig, cmdsByDevice map[string][]AutoCmd, device PwrDevice, opts TaskRunOptions) {
	// 电源口在 StartTask 里打开，这里保证任务无论从哪条路径结束都会关闭它。
	defer a.closePwrDevice()

	t := &a.task
	dir := taskLogDir()
	stamp := time.Now().Format("2006-01-02_15-04-05")
	sessions := a.taskSessions()
	multi := len(sessions) > 1

	// 单设备时日志就是这一台设备的日志（与旧版一致）；多设备时每台一份。
	logs := make(map[string]*deviceLogWriter, len(sessions))
	allLogs := make([]*deviceLogWriter, 0, len(sessions))
	if cfg.SaveLog {
		_ = os.MkdirAll(dir, 0o755)
		for _, s := range sessions {
			path := filepath.Join(dir, "DEBUGLOG_"+stamp+".log")
			if multi {
				path = filepath.Join(dir, "DEBUGLOG_"+stamp+"_"+sanitizeLogName(s.info().Name)+".log")
			}
			appendFile(path, "")
			w := &deviceLogWriter{path: path}
			logs[s.id()] = w
			allLogs = append(allLogs, w)
		}
	}
	t.setDeviceLogs(logs)
	defer t.clearDeviceLogs()
	// 没有设备（理论上到不了这里）也要有个地方写全局行
	fallbackLog := &deviceLogWriter{}
	logAll := func(line string) {
		if len(allLogs) == 0 {
			fallbackLog.appendMarked(line)
			return
		}
		for _, w := range allLogs {
			w.appendMarked(line)
		}
	}

	csvPath := ""
	// 当前版本“保存功耗”恒为关（界面已置灰），这里再兜一层，避免旧配置把 CSV 打开
	if cfg.SavePower && savePowerEnabled {
		csvPath = filepath.Join(dir, "CURRENT_"+stamp+".csv")
		_ = os.MkdirAll(dir, 0o755)
		appendFile(csvPath, "")
	}

	mainLog := ""
	if len(allLogs) > 0 {
		mainLog = allLogs[0].path
	}
	t.mu.Lock()
	t.logPath, t.csvPath = mainLog, csvPath
	t.rt.LogPath, t.rt.CsvPath = mainLog, csvPath
	t.mu.Unlock()

	aborted := false
	failMsg := ""
	endMsg := ""
	var stopCsv func()
	stats := &taskStats{pingEnabled: cfg.PingEnable, cmdEnabled: cfg.CmdTest}

	for round := 1; round <= cfg.RunCount; round++ {
		stats.roundsTotal++
		t.set(func(rt *TaskRuntime) {
			rt.Round = round
			rt.CmdIndex = -1
			rt.CmdPhase = ""
			rt.CmdCountdown = 0
			rt.DeviceProgress = map[string]DeviceProgress{}
			rt.Phase = "running"
			rt.Message = ""
			rt.PingState = ""
			rt.Countdown = cfg.WaitSeconds
			rt.CountdownTo = "powerOff"
		})
		for _, s := range sessions {
			s.rx.clear()
		}

		// 使能：只发一次，且必须在第一次上电之前（有些电源板要先收到使能才接受 ON/OFF）。
		if round == 1 && strings.TrimSpace(device.PowerEnable) != "" {
			if err := a.sendBytes(device.PowerEnable, device.PowerEnableHex, device.PowerEnableEnter); err != nil {
				failMsg = "使能失败：" + err.Error()
				stats.addFailure(round, "power", failMsg)
				t.set(func(rt *TaskRuntime) { rt.Message = failMsg })
				aborted = true
				break
			}
			atEnable := time.Now().Format("15:04:05")
			enableLine := "[PWR " + atEnable + "] 已发送使能命令"
			logAll(enableLine + "\n")
			a.notifyNote(atEnable, enableLine)
		}

		// 上电：第一轮若“初始状态”为开，则不发 ON 命令，直接进入运行。
		powerTitle := "第 " + strconv.Itoa(round) + " 次上电"
		if round == 1 && cfg.InitialState {
			t.set(func(rt *TaskRuntime) { rt.PowerOn = true })
			logAll(taskLogBanner(powerTitle, device.Name))
		} else if err := a.sendBytes(device.PowerOn, device.PowerOnHex, device.PowerOnEnter); err != nil {
			failMsg = "上电失败：" + err.Error()
			stats.addFailure(round, "power", failMsg)
			t.set(func(rt *TaskRuntime) { rt.Message = failMsg })
			aborted = true
			break
		} else {
			t.set(func(rt *TaskRuntime) { rt.PowerOn = true })
			logAll(taskLogBanner(powerTitle, device.Name))
		}

		if csvPath != "" {
			stopCsv = t.startCsvSampler(csvPath)
		}

		// 运行时间窗口：命令跑完也继续等满，时间到才掉电。
		deadline := time.Now().Add(time.Duration(cfg.WaitSeconds) * time.Second)
		stopTick := t.startDeadlineTicker(deadline)
		// 命令测试关掉时本轮只有上下电：不发送、不等待 AUTO CMD，complete 恒为 true
		complete, failReason := true, ""
		if cfg.CmdTest {
			complete, failReason, _ = a.runCommandsEverywhere(sessions, cmdsByDevice, deadline)
		}
		stopTick()

		// 命令没跑完时先留一行 [CMD]，写清第几轮、卡在哪台设备、哪条命令。
		if cfg.CmdTest && !complete {
			logAll(cmdLogLine(time.Now().Format("15:04:05"), round, failReason))
		}
		if cfg.CmdTest && hasDeviceCmds(cmdsByDevice) {
			stats.cmdsTotal++
			if complete {
				stats.cmdsNormal++
			} else {
				stats.addFailure(round, "cmd", failReason)
			}
		}

		if !t.countdown(deadline, "running", "powerOff") {
			t.set(func(rt *TaskRuntime) { rt.PowerOn = false })
			_ = a.sendBytes(device.PowerOff, device.PowerOffHex, device.PowerOffEnter)
			aborted = true
			break
		}

		// PING 检测：命令跑完并且运行时间到时才做（掉电之前，设备还在上电状态）。
		pingFailed := false
		pingRecv := 0
		if cfg.PingEnable && complete && !t.stopped() {
			var pingErr error
			pingRecv, pingErr = a.runPingCheck(cfg.PingIP)
			cancelled := t.stopped()
			passed := !cancelled && pingErr == nil && pingPassed(pingRecv)
			pingFailed = !passed

			stats.pingsTotal++
			switch {
			case passed:
				stats.pingsNormal++
			case cancelled:
				stats.addFailure(round, "ping", pingCancelDetail(cfg.PingIP))
			case pingErr != nil:
				stats.addFailure(round, "ping", pingFailDetailErr(cfg.PingIP, pingRecv, pingErr))
			default:
				stats.addFailure(round, "ping", pingFailDetail(cfg.PingIP, pingRecv))
			}
			at := time.Now().Format("15:04:05")
			switch {
			case cancelled:
				logAll(pingCancelLine(at, cfg.PingIP))
			case pingErr != nil:
				logAll(pingLogLineErr(at, cfg.PingIP, pingErr))
			default:
				logAll(pingLogLine(at, cfg.PingIP, pingRecv, passed))
			}
			t.set(func(rt *TaskRuntime) {
				if passed {
					rt.PingState = "ok"
				} else {
					rt.PingState = "fail"
				}
			})
		}

		// 异常暂停：等界面给出决定。停止（stopCh）也按“结束任务”处理。
		endRequested := false
		skipRound := false
		if (!complete || pingFailed) && cfg.AbnormalPause && !t.stopped() {
			if !complete {
				t.set(func(rt *TaskRuntime) {
					rt.Paused = true
					rt.Phase = "paused"
					rt.PausedReason = "abnormal"
					rt.Message = failReason + "，已暂停（电源保持）"
				})
			} else {
				t.set(func(rt *TaskRuntime) {
					rt.Paused = true
					rt.Phase = "paused"
					rt.PausedReason = "ping"
					rt.Message = fmt.Sprintf("PING %s 未通过（回包 %d/%d），已暂停（电源保持）", cfg.PingIP, pingRecv, pingPacketCount)
				})
			}
			var action string
			select {
			case action = <-t.decision:
			case <-t.stopCh:
				action = "end"
			}
			t.set(func(rt *TaskRuntime) {
				rt.Paused = false
				rt.PausedReason = ""
				rt.Message = ""
			})
			if action == "end" {
				endRequested = true
			}
			skipRound = action == "skip"
		}

		// 掉电。写不出去说明电源口已经不可用，再跑下一轮没有意义，直接中止。
		offErr := a.sendBytes(device.PowerOff, device.PowerOffHex, device.PowerOffEnter)
		t.set(func(rt *TaskRuntime) { rt.PowerOn = false })
		if offErr != nil {
			failMsg = "掉电失败：" + offErr.Error()
			stats.addFailure(round, "power", failMsg)
			t.set(func(rt *TaskRuntime) { rt.Message = failMsg })
		}
		logAll(taskLogBanner("第 "+strconv.Itoa(round)+" 次测试停止", device.Name))
		if stopCsv != nil {
			stopCsv()
			stopCsv = nil
		}
		if complete && !pingFailed && offErr == nil {
			stats.roundsNormal++
			t.set(func(rt *TaskRuntime) { rt.NormalCount++ })
		}
		if offErr != nil {
			aborted = true
			break
		}
		if endRequested {
			aborted = true
			endMsg = "已手动结束"
			break
		}
		if skipRound && round == cfg.RunCount {
			endMsg = "已跳过最后一轮，任务结束"
			break
		}

		if round == cfg.RunCount || t.stopped() {
			if t.stopped() {
				aborted = true
			}
			break
		}

		// 间隔时间：TASK STATUS 显示“N 秒后上电”。
		if !t.countdown(time.Now().Add(time.Duration(cfg.DelaySeconds)*time.Second), "interval", "powerOn") {
			aborted = true
			break
		}
	}

	if stopCsv != nil {
		stopCsv()
	}

	msg := "任务完成"
	if aborted {
		msg = "任务已停止"
	}
	finalMsg := msg
	switch {
	case failMsg != "":
		finalMsg = failMsg
	case endMsg != "":
		finalMsg = endMsg
	}
	// 统计块写在最后：日志是用户唯一的复盘入口，不能少这一块。
	// 先落盘再置 Running=false —— 顺序反过来时，读设备线程可能在这两步之间
	// 把设备吐出的尾巴数据写进日志，总结就不再是最后一段了。
	summary := formatTaskSummary(stats, finalMsg, time.Now())
	for _, w := range allLogs {
		if multi {
			w.seal("\n[任务总结] " + summary)
		} else {
			w.seal(summary)
		}
	}

	t.set(func(rt *TaskRuntime) {
		rt.Message = finalMsg
		rt.Running = false
		rt.Paused = false
		rt.PausedReason = ""
		rt.Phase = "done"
		rt.PowerOn = false
		rt.Countdown = 0
		rt.CountdownTo = ""
		rt.CmdIndex = -1
		rt.CmdPhase = ""
		rt.CmdCountdown = 0
		rt.PingState = ""
	})
}
