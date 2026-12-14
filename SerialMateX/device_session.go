package main

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/wailsapp/wails/v2/pkg/runtime"
	"go.bug.st/serial"
)

var (
	errDeviceNotFound     = errors.New("设备不存在")
	errDeviceNotConnected = errors.New("设备未连接")
)

// DeviceInfo 是 DEVICE 页要展示的一台设备的运行时信息。
type DeviceInfo struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Kind        DeviceKind `json:"kind"`
	Address     string     `json:"address"` // COM5 或 root@192.168.1.50:22
	Connected   bool       `json:"connected"`
	Connecting  bool       `json:"connecting"`
	BufferBytes int        `json:"bufferBytes"`
	Active      bool       `json:"active"` // 是否参与当前运行中的任务
	Detail      string     `json:"detail"` // 卡片第三行：串口是 波特率/停止位/校验位，SSH 是登录密码
	Error       string     `json:"error"`  // 最近一次连接失败的原因，连上后清空
	CmdSet      string     `json:"cmdSet"` // 这台设备任务用的命令集（空 = 使用「默认」集合）
}

// openDeviceTransport 打开一台设备的字节流。串口直接返回 serial.Port；
// SSH 在 task 5 里换成常驻 shell（同样是 io.ReadWriteCloser）。
// 定义成变量是为了单元测试能塞进 net.Pipe。
var openDeviceTransport = func(cfg DeviceConfig) (io.ReadWriteCloser, error) {
	if cfg.Kind == DeviceSSH {
		return openSSHTransport(cfg)
	}
	port, err := serial.Open(cfg.Port, buildSerialMode(cfg.BaudRate, cfg.DataBits, cfg.StopBits, cfg.Parity))
	if err != nil {
		if serialPortBusy(err) {
			// 这种错最常见：串口助手/minicom/另一个 SerialMateX 还占着口，
			// 直接把“被占用”说清楚，比原生的 Access is denied 好懂。
			return nil, fmt.Errorf("串口 %s 被占用：可能被其他程序（串口助手 / minicom / 另一个 SerialMateX）打开着", cfg.Port)
		}
		return nil, fmt.Errorf("打开串口 %s 失败：%v", cfg.Port, err)
	}
	_ = port.SetDTR(true)
	_ = port.SetRTS(true)
	return port, nil
}

// serialPortBusy 判断打开串口失败是不是“口被别的程序占了”。
// Windows 上是 ERROR_ACCESS_DENIED（Access is denied / 拒绝访问）；
// 有些驱动/适配器会返回 ERROR_SHARING_VIOLATION 或 “busy / in use”。
func serialPortBusy(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, key := range []string{"access is denied", "拒绝访问", "sharing violation", "正在使用", "busy", "in use", "已被占用"} {
		if strings.Contains(msg, key) {
			return true
		}
	}
	return false
}

// deviceSession 是一台被测设备的连接与接收状态。
// 它与 App.serialPort 完全独立：SERIAL 页那条连接保持原样，设备页的每台设备各有一条。
type deviceSession struct {
	cfg DeviceConfig

	mu         sync.Mutex
	rwc        io.ReadWriteCloser
	connected  bool
	connecting bool
	closing    bool // 用户主动断开：读循环收到错误时不要当成故障
	lastErr    string
	// gen 是连接的“代号”：每次连接/断开都 +1。旧的读循环只在自己这一代还小时才允许
	// 改会话状态，避免断开后立刻重连时，旧循环把新连接清掉（表现为端口开一两秒就没了）。
	gen uint64

	ring *rxRing
	rx   *rxChan

	// appCursor 记录远端程序是否打开了「应用光标键模式」(DECCKM)。
	// minicom / ncurses 全屏界面会发 ESC [ ? 1 h 打开它，这时方向键的正确字节是
	// SS3 形式（ESC O A）；发 CSI 形式（ESC [ A）时 ncurses 认不出，会把开头的
	// ESC 当成单独按下的 ESC —— 在 minicom 里 ESC 就是退出当前菜单，
	// 于是 AUTO CMD 的 {DOWN} 看起来像“退出指令”。modeTail 用来跨读块拼接半截序列。
	appCursor bool
	modeTail  []byte

	idx int // 在 App.devices 里的下标，事件里用它标识设备

	// sendHook 是给“兼容旧串口连接”的合成会话用的：写数据直接走旧路径。
	sendHook func(string) error
}

func newDeviceSession(cfg DeviceConfig, idx int) *deviceSession {
	return &deviceSession{cfg: cfg, ring: newRxRing(rxRingCapacity), rx: &rxChan{}, idx: idx}
}

// trackTerminalModes 从接收字节里跟踪 DECCKM（应用光标键模式）开关。
// 调用方需持有 s.mu。
func (s *deviceSession) trackTerminalModes(data []byte) {
	if len(data) == 0 {
		return
	}
	scan := append(s.modeTail, data...)
	setSeq := []byte("\x1b[?1h")
	resetSeq := []byte("\x1b[?1l")
	for i := 0; i+len(setSeq) <= len(scan); i++ {
		switch {
		case bytes.HasPrefix(scan[i:], setSeq):
			s.appCursor = true
			i += len(setSeq) - 1
		case bytes.HasPrefix(scan[i:], resetSeq):
			s.appCursor = false
			i += len(resetSeq) - 1
		}
	}
	keep := len(setSeq) - 1
	if len(scan) > keep {
		s.modeTail = append(s.modeTail[:0], scan[len(scan)-keep:]...)
		return
	}
	s.modeTail = append(s.modeTail[:0], scan...)
}

// appCursorKeys 报告远端程序当前是否处于应用光标键模式（方向键要发 SS3 形式）。
func (s *deviceSession) appCursorKeys() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.appCursor
}

// id 返回稳定的设备 ID。
func (s *deviceSession) id() string { return s.cfg.ID }

// info 生成界面需要的快照。
func (s *deviceSession) info() DeviceInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	return DeviceInfo{
		ID:          s.cfg.ID,
		Name:        s.cfg.Name,
		Kind:        s.cfg.Kind,
		Address:     deviceAddress(s.cfg),
		Connected:   s.connected,
		Connecting:  s.connecting,
		BufferBytes: s.ring.Len(),
		Active:      s.connected,
		Detail:      deviceDetail(s.cfg),
		Error:       s.lastErr,
		CmdSet:      deviceCmdSetName(s.cfg),
	}
}

// deviceCmdSetName 返回设备实际使用的命令集名：没配就用「默认」集合。
// 这里刻意不跟随 AUTO CMD 当前集合——否则切到别的设备时，这台设备的命令会跟着变。
func deviceCmdSetName(cfg DeviceConfig) string {
	if set := strings.TrimSpace(cfg.CmdSet); set != "" {
		return set
	}
	return autoCmdDefaultSetName
}

// deviceAddress 把连接参数写成一行地址，DEVICE 卡片上直接显示。
func deviceAddress(cfg DeviceConfig) string {
	if cfg.Kind == DeviceSSH {
		return fmt.Sprintf("%s@%s:%d", cfg.User, cfg.Host, cfg.SSHPort)
	}
	return cfg.Port
}

// deviceDetail 是设备卡片的第三行：串口显示帧格式，SSH 显示登录密码（本地工具，按需求明文显示）。
func deviceDetail(cfg DeviceConfig) string {
	if cfg.Kind == DeviceSSH {
		if cfg.Password == "" {
			return "密码 未设置"
		}
		return "密码 " + cfg.Password
	}
	return fmt.Sprintf("%d · 停止位 %s · 校验 %s", cfg.BaudRate, stopBitsLabel(cfg.StopBits), parityLabel(cfg.Parity))
}

func stopBitsLabel(stop int) string {
	switch stop {
	case 15:
		return "1.5"
	case 2:
		return "2"
	default:
		return "1"
	}
}

func parityLabel(p string) string {
	switch strings.ToUpper(p) {
	case "O":
		return "奇"
	case "E":
		return "偶"
	case "M":
		return "Mark"
	case "S":
		return "Space"
	default:
		return "无"
	}
}

// sameDeviceConn 判断两份配置的连接参数是否一致：只改名字 / 顺序不需要重连。
func sameDeviceConn(a, b DeviceConfig) bool {
	return a.Kind == b.Kind &&
		a.Port == b.Port &&
		a.BaudRate == b.BaudRate &&
		a.DataBits == b.DataBits &&
		a.StopBits == b.StopBits &&
		a.Parity == b.Parity &&
		a.Host == b.Host &&
		a.SSHPort == b.SSHPort &&
		a.User == b.User &&
		a.Password == b.Password
}

// syncDeviceSessions 按 devices.ini 重建/更新会话列表：
// 保留同一 ID 的已有会话（连接不断），关掉被删掉的设备，补上新设备。
func (a *App) syncDeviceSessions() {
	cfgs := a.GetDeviceConfigs()

	a.devMu.Lock()
	defer a.devMu.Unlock()

	existing := make(map[string]*deviceSession, len(a.devices))
	for _, s := range a.devices {
		existing[s.id()] = s
	}

	next := make([]*deviceSession, 0, len(cfgs))
	for _, cfg := range cfgs {
		s, ok := existing[cfg.ID]
		if !ok {
			s = newDeviceSession(cfg, 0)
		} else {
			s.mu.Lock()
			if !sameDeviceConn(s.cfg, cfg) {
				// 连接参数变了：断开旧连接，等用户重新连（缓冲保留，避免误清历史）
				if s.connected || s.connecting {
					s.closing = true
					s.gen++
					if s.rwc != nil {
						_ = s.rwc.Close()
					}
					s.connected = false
					s.connecting = false
					s.rwc = nil
				}
			}
			s.cfg = cfg
			s.mu.Unlock()
		}
		s.idx = len(next)
		next = append(next, s)
	}

	// 被删掉的设备：断开并移出列表
	kept := make(map[*deviceSession]bool, len(next))
	for _, s := range next {
		kept[s] = true
	}
	for _, s := range a.devices {
		if !kept[s] {
			s.mu.Lock()
			s.closing = true
			s.gen++
			if s.rwc != nil {
				_ = s.rwc.Close()
			}
			s.connected, s.connecting, s.rwc = false, false, nil
			s.mu.Unlock()
		}
	}

	a.devices = next
	if a.selectedDevice != "" {
		found := false
		for _, s := range next {
			if s.id() == a.selectedDevice {
				found = true
				break
			}
		}
		if !found {
			a.selectedDevice = ""
		}
	}
}

// findDevice 按 ID 找会话；调用方需保证 a.devMu 已经加锁或传入副本。
func (a *App) findDevice(id string) *deviceSession {
	for _, s := range a.devices {
		if s.id() == id {
			return s
		}
	}
	return nil
}

// DeviceConnect 连接一台设备。返回 "Success" 或 "Error: ..."，与 OpenSerial 保持一致。
func (a *App) DeviceConnect(id string) string {
	a.devMu.Lock()
	s := a.findDevice(id)
	a.devMu.Unlock()
	if s == nil {
		return "Error: " + errDeviceNotFound.Error()
	}

	s.mu.Lock()
	if s.connected {
		s.mu.Unlock()
		return "Already connected"
	}
	if s.connecting {
		s.mu.Unlock()
		return "Error: 设备正在连接"
	}
	s.connecting = true
	s.closing = false
	s.lastErr = ""
	s.gen++
	gen := s.gen
	cfg := s.cfg
	s.mu.Unlock()

	go a.deviceOpenAsync(s, cfg, gen)
	return "Connecting"
}

// deviceOpenAsync 异步打开设备：SSH 登录可能几百毫秒，不能阻塞界面线程。
func (a *App) deviceOpenAsync(s *deviceSession, cfg DeviceConfig, gen uint64) {
	rwc, err := openDeviceTransport(cfg)

	s.mu.Lock()
	if s.gen != gen {
		// 打开期间用户又点了断开/重连：这次结果作废，把已经打开的句柄关掉，别泄漏串口
		s.mu.Unlock()
		if rwc != nil {
			_ = rwc.Close()
		}
		return
	}
	s.connecting = false
	if err != nil {
		s.lastErr = err.Error()
		s.mu.Unlock()
		a.emitDeviceState(s, false, err.Error())
		return
	}
	// 打开期间用户可能已经点了断开 / 设备被删除
	if s.closing {
		s.mu.Unlock()
		_ = rwc.Close()
		return
	}
	s.rwc = rwc
	s.connected = true
	s.lastErr = ""
	s.ring.Reset()
	s.rx.clear()
	s.appCursor = false
	s.modeTail = s.modeTail[:0]
	s.mu.Unlock()

	a.emitDeviceState(s, true, "")
	go a.deviceReadLoop(s, gen, rwc)
}

// deviceReadLoop 持续读取设备输出：写环形缓冲、喂 RX 上下文、推事件、交给任务引擎。
func (a *App) deviceReadLoop(s *deviceSession, gen uint64, rwc io.ReadWriteCloser) {
	buf := make([]byte, 4096)
	for {
		n, err := rwc.Read(buf)
		if n > 0 {
			a.deviceData(s, buf[:n])
		}
		if err != nil {
			s.mu.Lock()
			if s.gen != gen || s.rwc != rwc {
				// 这一代连接已经被断开/替换：不能动会话状态，更不能碰新连接的句柄
				s.mu.Unlock()
				return
			}
			graceful := s.closing
			s.connected = false
			s.rwc = nil
			s.appCursor = false
			s.modeTail = s.modeTail[:0]
			if !graceful {
				s.lastErr = err.Error()
			}
			s.mu.Unlock()

			if !graceful && !errors.Is(err, io.EOF) {
				a.emitDeviceState(s, false, "设备连接断开: "+err.Error())
			} else {
				a.emitDeviceState(s, false, "")
			}
			return
		}
	}
}

// deviceData 处理一批设备输出。plain 是去掉控制序列后的文本，供任务判定与日志使用。
func (a *App) deviceData(s *deviceSession, data []byte) {
	s.mu.Lock()
	s.ring.Write(data)
	s.trackTerminalModes(data)
	s.mu.Unlock()

	plain := s.rx.feed(data)

	if a.ctx != nil {
		runtime.EventsEmit(a.ctx, "device-data", map[string]interface{}{
			"index": s.idx,
			"id":    s.id(),
			"data":  data, // Wails 会把 []byte 编成 base64 字符串
		})
	}

	a.task.feedDevice(s.id(), plain)
}

// DeviceDisconnect 断开一台设备。
func (a *App) DeviceDisconnect(id string) string {
	a.devMu.Lock()
	s := a.findDevice(id)
	a.devMu.Unlock()
	if s == nil {
		return "Error: " + errDeviceNotFound.Error()
	}

	s.mu.Lock()
	s.closing = true
	s.gen++ // 让这一代的旧读循环彻底失效
	rwc := s.rwc
	s.rwc = nil
	s.connected = false
	s.connecting = false
	s.mu.Unlock()

	if rwc != nil {
		_ = rwc.Close()
	}
	a.emitDeviceState(s, false, "")
	return "Success"
}

// DeviceSelect 选中一台设备，之后 RX MONITOR 显示它的输出。
func (a *App) DeviceSelect(id string) string {
	a.devMu.Lock()
	defer a.devMu.Unlock()
	if id != "" && a.findDevice(id) == nil {
		return "Error: " + errDeviceNotFound.Error()
	}
	a.selectedDevice = id
	return "Success"
}

// GetSelectedDevice 返回当前选中的设备 ID（空串表示未选）。
func (a *App) GetSelectedDevice() string {
	a.devMu.Lock()
	defer a.devMu.Unlock()
	return a.selectedDevice
}

// GetDevices 返回设备运行时列表。
func (a *App) GetDevices() []DeviceInfo {
	a.devMu.Lock()
	sessions := make([]*deviceSession, len(a.devices))
	copy(sessions, a.devices)
	a.devMu.Unlock()

	out := make([]DeviceInfo, 0, len(sessions))
	for _, s := range sessions {
		out = append(out, s.info())
	}
	return out
}

// GetDeviceBuffer 返回一台设备 8 MiB 缓冲区的快照，Base64 编码
// （原始字节可能不是合法 UTF-8，用字符串直接传会丢字节）。
func (a *App) GetDeviceBuffer(id string) string {
	a.devMu.Lock()
	s := a.findDevice(id)
	a.devMu.Unlock()
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return base64.StdEncoding.EncodeToString(s.ring.Bytes())
}

// ClearDeviceBuffer 清空一台设备的接收缓冲与 RX 上下文。
func (a *App) ClearDeviceBuffer(id string) bool {
	a.devMu.Lock()
	s := a.findDevice(id)
	a.devMu.Unlock()
	if s == nil {
		return false
	}
	s.mu.Lock()
	s.ring.Reset()
	s.mu.Unlock()
	s.rx.clear()
	return true
}

// sendText 直接向设备写一段数据（任务 TX 用）。
func (s *deviceSession) sendText(data string) error {
	if s.sendHook != nil {
		return s.sendHook(data)
	}
	s.mu.Lock()
	rwc := s.rwc
	connected := s.connected
	s.mu.Unlock()
	if !connected || rwc == nil {
		return errDeviceNotConnected
	}
	_, err := rwc.Write([]byte(data))
	return err
}

// DeviceSend 向一台设备写数据（手动输入 / 任务的 TX 都走这里）。
func (a *App) DeviceSend(id, text string) string {
	a.devMu.Lock()
	s := a.findDevice(id)
	a.devMu.Unlock()
	if s == nil {
		return "Error: " + errDeviceNotFound.Error()
	}

	s.mu.Lock()
	rwc := s.rwc
	connected := s.connected
	s.mu.Unlock()
	if !connected || rwc == nil {
		return "Error: " + errDeviceNotConnected.Error()
	}
	if _, err := rwc.Write([]byte(text)); err != nil {
		return fmt.Sprintf("Error: %v", err)
	}
	// 与 SendData 保持一致：界面统一用 "Sent" 判断发送成功。
	return "Sent"
}

// emitDeviceState 把连接状态变化推给界面。
func (a *App) emitDeviceState(s *deviceSession, connected bool, errMsg string) {
	if a.ctx == nil {
		return
	}
	runtime.EventsEmit(a.ctx, "device-state", map[string]interface{}{
		"index":     s.idx,
		"id":        s.id(),
		"connected": connected,
		"error":     errMsg,
	})
}
