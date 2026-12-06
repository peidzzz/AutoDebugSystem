package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"serial-assistant/pkg/jlink"   // 引入刚才创建的包
	"serial-assistant/pkg/updater" // 引入更新模块

	"github.com/wailsapp/wails/v2/pkg/runtime"
	"go.bug.st/serial"
)

// ConnectionType 定义连接类型
type ConnectionType string

const (
	TypeSerial    ConnectionType = "SERIAL"
	TypeTcpClient ConnectionType = "TCP_CLIENT"
	TypeTcpServer ConnectionType = "TCP_SERVER"
	TypeUdp       ConnectionType = "UDP"
	TypeJLink     ConnectionType = "JLINK" // 新增 JLink 类型
)

// App struct
type App struct {
	ctx          context.Context
	mutex        sync.Mutex
	connType     ConnectionType
	isConnected  bool
	readStopChan chan struct{}
	// connGen 每次成功建立连接都 +1。旧的读循环读到错误时用它判断自己是不是已经过期的那个，
	// 过期就只退出、不去 Close 新连接（否则断开再连，旧循环隔一两秒会把新端口关掉）。
	connGen uint64

	// 设备页：每台被测设备一条独立连接（串口或 SSH），与上面的 SERIAL 连接互不影响
	devMu        sync.Mutex
	devices      []*deviceSession
	selectedDevice string

	// 串口资源
	serialPort     serial.Port
	serialPortName string

	// 电源串口（只写不读，任务运行期间打开）
	pwrPort io.WriteCloser
	pwrMu   sync.Mutex

	// 网络资源
	netConn     net.Conn       // 用于 TCP Client, active TCP Server conn
	netListener net.Listener   // 用于 TCP Server
	udpConn     net.PacketConn // 用于 UDP
	udpRemote   net.Addr       // UDP 远程地址 (用于发送)

	// RTT 资源
	jlinkConn *jlink.JLinkWrapper

	// 任务执行引擎（TASK / AUTO CMD 的自动化测试）
	task taskEngine

	// 串口收到的数据先在这里攒着，由 rxFlusher 每 20ms 合并成一条事件发给界面
	rxMu      sync.Mutex
	rxPending []byte
}

// NewApp creates a new App application struct
func NewApp() *App {
	return &App{}
}

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	// 启动时就确保 exe\config 目录存在配置文件，用户可以直接编辑它们
	a.ensurePwrDevFile()
	a.ensureTaskCfgFile()
	a.ensureAutoCmdFile()
	ensureDevicesFile()
	a.syncDeviceSessions()
}

// emitTaskTx 把任务刚发出的一条 TX 命令推给界面，RX MONITOR 据此另起一行高亮显示。
// 日志与事件用同一个字符串、同一个时间戳（由任务侧取一次传入）；
// 没有 Wails 上下文时（比如单元测试）只记日志、不推事件。
func (a *App) emitTaskTx(at, text string) {
	if a.ctx == nil {
		return
	}
	runtime.EventsEmit(a.ctx, "task-tx", map[string]string{
		"text": text,
		"time": at,
	})
}

// emitTaskNote 把任务侧的会话标记（
// 命中、使能）推给界面，终端里显示成一行带色注释。
// 与 emitTaskTx 同款：没有 Wails 上下文时（单元测试）静默返回。
func (a *App) emitTaskNote(at, text string) {
	if a.ctx == nil {
		return
	}
	runtime.EventsEmit(a.ctx, "task-note", map[string]string{
		"text": text,
		"time": at,
	})
}

// 1. 获取串口列表
func (a *App) GetSerialPorts() ([]string, error) {
	ports, err := serial.GetPortsList()
	if err != nil {
		return nil, err
	}
	if len(ports) == 0 {
		return []string{}, nil
	}
	return ports, nil
}

// --- 连接逻辑封装 ---

// buildSerialMode 把界面上的串口参数映射成 go.bug.st/serial 的模式。
// 校验位与停止位的映射集中在这里，SERIAL 口与电源口共用同一份规则。
func buildSerialMode(baudRate, dataBits, stopBits int, parityName string) *serial.Mode {
	var parity serial.Parity
	switch parityName {
	case "None":
		parity = serial.NoParity
	case "Odd":
		parity = serial.OddParity
	case "Even":
		parity = serial.EvenParity
	case "Mark":
		parity = serial.MarkParity
	case "Space":
		parity = serial.SpaceParity
	default:
		parity = serial.NoParity
	}

	var stop serial.StopBits
	switch stopBits {
	case 1:
		stop = serial.OneStopBit
	case 15:
		stop = serial.OnePointFiveStopBits
	case 2:
		stop = serial.TwoStopBits
	default:
		stop = serial.OneStopBit
	}

	return &serial.Mode{
		BaudRate: baudRate,
		DataBits: dataBits,
		Parity:   parity,
		StopBits: stop,
	}
}

// OpenSerial 打开串口
func (a *App) OpenSerial(portName string, baudRate int, dataBits int, stopBits int, parityName string) string {
	a.mutex.Lock()
	defer a.mutex.Unlock()

	if a.isConnected {
		return "Already connected"
	}

	mode := buildSerialMode(baudRate, dataBits, stopBits, parityName)

	port, err := serial.Open(portName, mode)
	if err != nil {
		return fmt.Sprintf("Error: %v", err)
	}

	port.SetMode(mode)
	port.SetDTR(true)
	port.SetRTS(true)

	a.serialPort = port
	// 记下端口名：启动任务时用它拒绝“电源口与 SERIAL 口是同一个口”
	a.serialPortName = portName
	a.connType = TypeSerial
	a.startReadLoop(port) // 启动通用读取循环

	return "Success"
}

// OpenJLink 连接 RTT
func (a *App) OpenJLink(chip string, speed int, iface string) string {
	a.mutex.Lock()
	defer a.mutex.Unlock()

	if a.isConnected {
		return "Already connected"
	}

	// 定义日志回调函数，将日志发送到前端 RX Monitor
	logCallback := func(message string) {
		// 将日志消息作为字符串发送到前端
		logData := []byte(message + "\n")
		runtime.EventsEmit(a.ctx, "serial-data", logData)
	}

	// 1. 加载驱动
	jl, err := jlink.NewJLinkWrapper(logCallback)
	if err != nil {
		return err.Error()
	}

	// 2. 连接芯片
	err = jl.Connect(chip, speed, iface)
	if err != nil {
		// 连接失败需要释放资源
		jl.Close()
		return err.Error()
	}

	a.jlinkConn = jl
	a.connType = TypeJLink
	a.isConnected = true
	a.readStopChan = make(chan struct{})

	// 3. 启动 RTT 专用读取循环 (因为它的 API 不是 io.Reader 风格，而是轮询)
	go a.jlinkReadLoop()

	return "Success"
}

// jlinkReadLoop 专用的 RTT 轮询循环
func (a *App) jlinkReadLoop() {
	ticker := time.NewTicker(10 * time.Millisecond) // 10ms 轮询一次
	defer ticker.Stop()

	consecutiveErrors := 0
	// 连续错误次数阈值：允许少量偶发错误，避免瞬时故障导致断连
	// 但在持续错误时及时断开连接，防止无效轮询占用资源
	const maxConsecutiveErrors = 10

	for {
		select {
		case <-a.readStopChan:
			return
		case <-ticker.C:
			// 检查连接是否还在 (需要加锁读取 jlinkConn，或者假设 stopChan 会处理)
			// 注意：这里为了性能，简单处理，如果 closed 会置为 nil，所以要小心
			a.mutex.Lock()
			jl := a.jlinkConn
			a.mutex.Unlock()

			if jl == nil {
				return
			}

			data, err := jl.ReadRTT()
			if err != nil {
				consecutiveErrors++

				// 检测是否是偏移量错误（STM32 复位导致）
				errMsg := err.Error()
				if consecutiveErrors == 1 && (strings.Contains(errMsg, "offset out of bounds") ||
					strings.Contains(errMsg, "偏移量超出范围")) {
					runtime.EventsEmit(a.ctx, "sys-msg", "[RTT] 检测到目标设备可能已复位，尝试重新连接...")
					// 尝试重新初始化 RTT
					if reinitErr := jl.ReinitSoftRTT(); reinitErr == nil {
						runtime.EventsEmit(a.ctx, "sys-msg", "[RTT] RTT 重新初始化成功")
						consecutiveErrors = 0
						continue
					} else {
						runtime.EventsEmit(a.ctx, "sys-msg", fmt.Sprintf("[RTT] RTT 重新初始化失败: %v", reinitErr))
					}
				}

				// 增加容错机制：只有连续多次错误才关闭连接
				// 这样可以避免偶发错误导致断连，同时确保持续错误时能及时断开
				if consecutiveErrors >= maxConsecutiveErrors {
					runtime.EventsEmit(a.ctx, "serial-error", fmt.Sprintf("[RTT] 错误 (连续 %d 次): %v", consecutiveErrors, err))
					a.Close()
					return
				}
				// 首次或少量错误时，仅记录日志，继续尝试
				if consecutiveErrors == 1 {
					runtime.EventsEmit(a.ctx, "sys-msg", fmt.Sprintf("[RTT] 读取警告: %v", err))
				}
				continue
			}

			// 成功读取，重置错误计数
			consecutiveErrors = 0

			if len(data) > 0 {
				runtime.EventsEmit(a.ctx, "serial-data", data)
			}
		}
	}
}

// OpenTcpClient 连接 TCP 服务端
func (a *App) OpenTcpClient(ip string, port string) string {
	a.mutex.Lock()
	defer a.mutex.Unlock()

	if a.isConnected {
		return "Already connected"
	}

	address := net.JoinHostPort(ip, port)
	conn, err := net.DialTimeout("tcp", address, 3*time.Second)
	if err != nil {
		return fmt.Sprintf("Connect error: %v", err)
	}

	a.netConn = conn
	a.connType = TypeTcpClient
	a.startReadLoop(conn)

	return "Success"
}

// OpenTcpServer 开启 TCP 服务端
func (a *App) OpenTcpServer(port string) string {
	a.mutex.Lock()
	defer a.mutex.Unlock()

	if a.isConnected {
		return "Already connected"
	}

	listener, err := net.Listen("tcp", ":"+port)
	if err != nil {
		return fmt.Sprintf("Listen error: %v", err)
	}

	a.netListener = listener
	a.connType = TypeTcpServer
	a.isConnected = true
	a.readStopChan = make(chan struct{})

	go func() {
		for {
			select {
			case <-a.readStopChan:
				return
			default:
				conn, err := listener.Accept()
				if err != nil {
					return
				}

				a.mutex.Lock()
				if a.netConn != nil {
					a.netConn.Close()
				}
				a.netConn = conn
				a.mutex.Unlock()

				runtime.EventsEmit(a.ctx, "sys-msg", fmt.Sprintf("Client connected: %s", conn.RemoteAddr().String()))
				go a.handleTcpConnection(conn)
			}
		}
	}()

	return "Success"
}

func (a *App) handleTcpConnection(conn net.Conn) {
	buff := make([]byte, 4096)
	for {
		n, err := conn.Read(buff)
		if err != nil {
			a.mutex.Lock()
			if a.netConn == conn {
				a.netConn = nil
			}
			a.mutex.Unlock()
			return
		}
		if n > 0 {
			dataToSend := make([]byte, n)
			copy(dataToSend, buff[:n])
			runtime.EventsEmit(a.ctx, "serial-data", dataToSend)
		}
	}
}

// OpenUdp 开启 UDP
func (a *App) OpenUdp(localPort string, remoteIp string, remotePort string) string {
	a.mutex.Lock()
	defer a.mutex.Unlock()

	if a.isConnected {
		return "Already connected"
	}

	lAddrStr := ":" + localPort
	conn, err := net.ListenPacket("udp", lAddrStr)
	if err != nil {
		return fmt.Sprintf("UDP Listen error: %v", err)
	}

	var rAddr net.Addr
	if remoteIp != "" && remotePort != "" {
		rAddr, err = net.ResolveUDPAddr("udp", net.JoinHostPort(remoteIp, remotePort))
		if err != nil {
			conn.Close()
			return fmt.Sprintf("Remote Addr error: %v", err)
		}
	}

	a.udpConn = conn
	a.udpRemote = rAddr
	a.connType = TypeUdp
	a.isConnected = true
	a.readStopChan = make(chan struct{})

	go func() {
		buff := make([]byte, 4096)
		for {
			select {
			case <-a.readStopChan:
				return
			default:
				conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
				n, addr, err := conn.ReadFrom(buff)
				if err != nil {
					if nerr, ok := err.(net.Error); ok && nerr.Timeout() {
						continue
					}
					if a.isConnected {
						runtime.EventsEmit(a.ctx, "serial-error", err.Error())
					}
					return
				}

				a.mutex.Lock()
				if a.udpRemote == nil {
					a.udpRemote = addr
					runtime.EventsEmit(a.ctx, "sys-msg", fmt.Sprintf("Remote set to: %s", addr.String()))
				}
				a.mutex.Unlock()

				if n > 0 {
					dataToSend := make([]byte, n)
					copy(dataToSend, buff[:n])
					runtime.EventsEmit(a.ctx, "serial-data", dataToSend)
				}
			}
		}
	}()

	return "Success"
}

// --- 通用方法 ---

// 串口收到的数据不再一包一条事件：设备狂吐时 WebView 的消息队列会被撑爆，
// 界面表现为「停止接收」。这里先攒着，rxFlusher 每 20ms 合并发一次。
const rxFlushInterval = 20 * time.Millisecond

// rxEmitHook 是测试注入点：替换真正的 runtime.EventsEmit。
var rxEmitHook func([]byte)

// queueRxData 把一批串口字节接到待发送缓冲后面。
func (a *App) queueRxData(b []byte) {
	a.rxMu.Lock()
	a.rxPending = append(a.rxPending, b...)
	a.rxMu.Unlock()
}

// flushRxData 把攒下的字节合并成一条事件发出去；没有数据时什么也不做。
func (a *App) flushRxData() {
	a.rxMu.Lock()
	if len(a.rxPending) == 0 {
		a.rxMu.Unlock()
		return
	}
	data := a.rxPending
	a.rxPending = nil
	a.rxMu.Unlock()

	if rxEmitHook != nil {
		rxEmitHook(data)
		return
	}
	runtime.EventsEmit(a.ctx, "serial-data", data)
}

// rxFlusher 周期性把攒下的串口数据发给界面；连接关闭时把余下的发完再退出。
func (a *App) rxFlusher(stop chan struct{}) {
	ticker := time.NewTicker(rxFlushInterval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			a.flushRxData()
			return
		case <-ticker.C:
			a.flushRxData()
		}
	}
}

func (a *App) startReadLoop(reader io.Reader) {
	a.isConnected = true
	a.connGen++
	gen := a.connGen
	a.readStopChan = make(chan struct{})

	go a.rxFlusher(a.readStopChan)

	go func() {
		buff := make([]byte, 4096)
		for {
			select {
			case <-a.readStopChan:
				return
			default:
				n, err := reader.Read(buff)
				if err != nil {
					// 这个循环可能已经是上一代连接（用户断开后又连上了新的）：
					// 此时既不能报错，更不能 Close，否则会把新端口关掉。
					a.mutex.Lock()
					stale := a.connGen != gen || !a.isConnected
					a.mutex.Unlock()

					if !stale {
						fmt.Printf("Read Error: %v\n", err)
						runtime.EventsEmit(a.ctx, "serial-error", err.Error())
						a.Close()
					}
					return
				}
				if n == 0 {
					continue
				}

				dataToSend := make([]byte, n)
				copy(dataToSend, buff[:n])
				// 任务引擎需要同一份数据做 RX 匹配 / 日志 / 电流采样。
				a.task.feed(dataToSend)
				a.queueRxData(dataToSend)
			}
		}
	}()
}

// Close 关闭连接
func (a *App) Close() string {
	a.mutex.Lock()
	defer a.mutex.Unlock()

	if !a.isConnected {
		return "Not connected"
	}

	a.isConnected = false
	if a.readStopChan != nil {
		close(a.readStopChan)
	}

	var err error

	switch a.connType {
	case TypeSerial:
		if a.serialPort != nil {
			err = a.serialPort.Close()
			a.serialPort = nil
		}
		// 断开后清空端口名，避免换了连接方式后还拿旧端口做同口校验。
		a.serialPortName = ""
	case TypeJLink:
		if a.jlinkConn != nil {
			a.jlinkConn.Close()
			a.jlinkConn = nil
		}
	case TypeTcpClient:
		if a.netConn != nil {
			err = a.netConn.Close()
			a.netConn = nil
		}
	case TypeTcpServer:
		if a.netListener != nil {
			err = a.netListener.Close()
			a.netListener = nil
		}
		if a.netConn != nil {
			a.netConn.Close()
			a.netConn = nil
		}
	case TypeUdp:
		if a.udpConn != nil {
			err = a.udpConn.Close()
			a.udpConn = nil
			a.udpRemote = nil
		}
	}

	if err != nil {
		return fmt.Sprintf("Error closing: %v", err)
	}
	return "Success"
}

// SendData 发送数据
func (a *App) SendData(data string) string {
	a.mutex.Lock()
	defer a.mutex.Unlock()

	if !a.isConnected {
		return "Error: Not connected"
	}

	payload := []byte(data)
	var err error

	switch a.connType {
	case TypeSerial:
		if a.serialPort != nil {
			_, err = a.serialPort.Write(payload)
		}
	case TypeJLink:
		if a.jlinkConn != nil {
			_, err = a.jlinkConn.WriteRTT(payload)
		}
	case TypeTcpClient, TypeTcpServer:
		if a.netConn != nil {
			_, err = a.netConn.Write(payload)
		} else if a.connType == TypeTcpServer {
			return "Error: No client connected"
		}
	case TypeUdp:
		if a.udpConn != nil && a.udpRemote != nil {
			_, err = a.udpConn.WriteTo(payload, a.udpRemote)
		} else {
			return "Error: No remote address set"
		}
	}

	if err != nil {
		return fmt.Sprintf("Send error: %v", err)
	}
	return "Sent"
}

// --- Update Methods ---

// GetVersion returns the current application version
func (a *App) GetVersion() string {
	return Version
}

// CheckForUpdates checks if a new version is available
func (a *App) CheckForUpdates() (updater.UpdateInfo, error) {
	info, err := updater.CheckForUpdates(Version)
	if err != nil {
		return updater.UpdateInfo{}, err
	}
	return *info, nil
}

// DownloadAndInstallUpdate downloads and installs the update
func (a *App) DownloadAndInstallUpdate(downloadURL string) error {
	// Download with progress reporting
	tempFile, err := updater.DownloadUpdate(downloadURL, func(downloaded, total int64) {
		// Emit progress event to frontend
		progress := float64(downloaded) / float64(total) * 100
		runtime.EventsEmit(a.ctx, "update-progress", map[string]interface{}{
			"downloaded": downloaded,
			"total":      total,
			"progress":   progress,
		})
	})
	if err != nil {
		return fmt.Errorf("download failed: %w", err)
	}

	// Install the update
	if err := updater.InstallUpdate(tempFile); err != nil {
		return fmt.Errorf("installation failed: %w", err)
	}

	// Clean up temp file
	os.Remove(tempFile)

	// Close all connections before restart
	a.Close()

	// Schedule restart after 1 second delay
	if err := updater.RestartApplication(1); err != nil {
		return fmt.Errorf("failed to schedule restart: %w", err)
	}

	// Quit the application (new instance will start after delay)
	// Note: runtime.Quit() will terminate the application, so code after this won't execute
	runtime.Quit(a.ctx)

	return nil // Unreachable, but kept for API consistency
}

// QuitApp quits the application (user can manually restart it)
func (a *App) QuitApp() {
	// Close all connections first
	a.Close()

	// Quit the application
	runtime.Quit(a.ctx)
}

// SaveUIBackground 把当前皮肤的底色写进 ui_config.ini，下次启动时 main.go 先铺这个色，
// 避免 WebView2 画出第一帧前闪一下默认底色。写不进去（目录只读等）只返回错误文案，
// 调用方前端是静默忽略的。
func (a *App) SaveUIBackground(hex string) string {
	return saveUIBackground(hex)
}
