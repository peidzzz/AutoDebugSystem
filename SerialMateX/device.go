package main

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// DeviceKind 是一台被测设备的连接方式。
type DeviceKind string

const (
	DeviceSerial DeviceKind = "serial" // 直连串口（与原来的 SERIAL 连接同一套参数）
	DeviceSSH    DeviceKind = "ssh"    // SSH 登录到 Linux 设备，常驻一个 shell
)

const (
	devicesFileName = "devices.ini"

	defaultDeviceBaud    = 115200
	defaultDeviceSSHPort = 22
)

// deviceIDPattern 用来生成稳定的设备 ID（dev-1、dev-2…）。
// 前端拿它当列表 key，设备改名、增删、调整顺序时都不会串台。
var deviceIDPattern = regexp.MustCompile(`^dev-(\d+)$`)

// DeviceConfig 是 devices.ini 里的一台被测设备。
// 串口与 SSH 的参数放在同一个结构里：UI 上是一张卡片，编辑窗口按 Kind 显示不同字段。
// StopBits 用内部值表示：1 = 1 位、15 = 1.5 位、2 = 2 位（与串口映射一致）。
type DeviceConfig struct {
	ID       string     `json:"id"`
	Name     string     `json:"name"`
	Kind     DeviceKind `json:"kind"`
	Port     string     `json:"port"`
	BaudRate int        `json:"baudRate"`
	DataBits int        `json:"dataBits"`
	StopBits int        `json:"stopBits"`
	Parity   string     `json:"parity"`
	Host     string     `json:"host"`
	SSHPort  int        `json:"sshPort"`
	User     string     `json:"user"`
	Password string     `json:"password"`
	// CmdSet 是这台设备任务时使用的命令集合名；空字符串表示跟随 AUTO CMD 当前集合。
	CmdSet string `json:"cmdSet"`
}

// devicesTemplate 是 devices.ini 不存在时自动生成的模板（全部注释掉，等用户在界面上添加）。
const devicesTemplate = `; SerialMateX 被测设备列表
; 每台设备一个 [段]，段名就是设备 ID（dev-1、dev-2…，由软件自动分配，界面不显示）。
;   Name     = 设备名称（显示在 DEVICE 页和日志文件名里）
;   Kind     = serial（串口）或 ssh（Linux 设备）
;   Port     = 串口设备：COM 端口，如 COM5
;   BAUD / DATA / STOP / PARITY = 串口参数，缺省 115200 / 8 / 1 / None
;   Host     = SSH：设备 IP 或主机名
;   SSHPORT  = SSH 端口，缺省 22
;   USER     = SSH 用户名
;   PASSWORD = SSH 密码（明文保存在本文件，仅限本机使用）
;   CMDSET   = 这台设备任务时用哪套命令（auto_cmds 里的名字）；留空则跟随 AUTO CMD 当前集合
;
; 修改后重新打开软件即可生效；界面上「编辑设备」保存时也会写回本文件。

; [dev-1]
; Name=主控板
; Kind=serial
; Port=COM5
; BAUD=115200
; DATA=8
; STOP=1
; PARITY=None

; [dev-2]
; Name=Linux 网关
; Kind=ssh
; Host=192.168.1.50
; SSHPORT=22
; USER=root
; PASSWORD=
`

// withDefaults 补齐缺省值：手写 ini 只填 Name 也能用。
func (d DeviceConfig) withDefaults() DeviceConfig {
	if d.Kind != DeviceSSH {
		d.Kind = DeviceSerial
	}
	if d.BaudRate <= 0 {
		d.BaudRate = defaultDeviceBaud
	}
	d.DataBits = normalizeDataBits(d.DataBits)
	d.StopBits = normalizeStopBits(d.StopBits)
	d.Parity = normalizeParity(d.Parity)
	if d.SSHPort <= 0 || d.SSHPort > 65535 {
		d.SSHPort = defaultDeviceSSHPort
	}
	d.Name = strings.TrimSpace(d.Name)
	d.Port = strings.TrimSpace(d.Port)
	d.Host = strings.TrimSpace(d.Host)
	d.User = strings.TrimSpace(d.User)
	d.CmdSet = strings.TrimSpace(d.CmdSet)
	return d
}

// DevicesPath 返回 devices.ini 的路径；SERIALMATEX_DEVICES_DIR 可覆盖目录（测试 / 便携部署）。
func DevicesPath() (string, error) {
	if dir := strings.TrimSpace(os.Getenv("SERIALMATEX_DEVICES_DIR")); dir != "" {
		return filepath.Join(dir, devicesFileName), nil
	}
	return filepath.Join(configDir(), devicesFileName), nil
}

// NextDeviceID 返回下一个可用的设备 ID：从现有 dev-N 里取最大编号 +1。
func NextDeviceID(devices []DeviceConfig) string {
	max := 0
	for _, d := range devices {
		if m := deviceIDPattern.FindStringSubmatch(strings.TrimSpace(d.ID)); m != nil {
			if n, err := strconv.Atoi(m[1]); err == nil && n > max {
				max = n
			}
		}
	}
	return fmt.Sprintf("dev-%d", max+1)
}

// ensureDevicesFile 在 devices.ini 不存在时写出模板；已存在则原样保留。
func ensureDevicesFile() {
	path, err := DevicesPath()
	if err != nil {
		return
	}
	if _, statErr := os.Stat(path); os.IsNotExist(statErr) {
		_ = os.WriteFile(path, []byte(devicesTemplate), 0o644)
	}
}

// parseDevicesFile 解析 devices.ini：段名即设备 ID，键名不区分大小写，
// 短横线 / 下划线 / 空格等价；缺键时用缺省值补齐。
func parseDevicesFile(path string) ([]DeviceConfig, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	devices := make([]DeviceConfig, 0, 4)
	index := make(map[string]int) // 段名 -> 下标
	section := ""

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(strings.TrimPrefix(scanner.Text(), "\ufeff"))
		if line == "" || strings.HasPrefix(line, ";") || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.TrimSpace(line[1 : len(line)-1])
			if section == "" {
				continue
			}
			if _, ok := index[section]; !ok {
				index[section] = len(devices)
				devices = append(devices, DeviceConfig{ID: section, Name: section})
			}
			continue
		}

		key, value, ok := strings.Cut(line, "=")
		if !ok || section == "" {
			continue
		}
		pos, ok := index[section]
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		normalized := strings.ToUpper(strings.NewReplacer("-", "", "_", "", " ", "").Replace(strings.TrimSpace(key)))
		switch normalized {
		case "NAME", "DEVICENAME", "设备名称", "设备名":
			if value != "" {
				devices[pos].Name = value
			}
		case "KIND", "TYPE", "连接方式":
			if strings.EqualFold(value, string(DeviceSSH)) {
				devices[pos].Kind = DeviceSSH
			} else {
				devices[pos].Kind = DeviceSerial
			}
		case "PORT", "COM", "COMPORT", "COM端口":
			devices[pos].Port = value
		case "BAUD", "BAUDRATE", "波特率":
			if n, err := strconv.Atoi(value); err == nil && n > 0 {
				devices[pos].BaudRate = n
			}
		case "DATA", "DATABITS", "数据位":
			if n, err := strconv.Atoi(value); err == nil && n > 0 {
				devices[pos].DataBits = n
			}
		case "STOP", "STOPBITS", "停止位":
			devices[pos].StopBits = parseStopBitsText(value)
		case "PARITY", "校验位":
			devices[pos].Parity = value
		case "HOST", "IP", "ADDRESS", "地址":
			devices[pos].Host = value
		case "SSHPORT", "PORTSSH", "SSH端口":
			if n, err := strconv.Atoi(value); err == nil && n > 0 {
				devices[pos].SSHPort = n
			}
		case "USER", "USERNAME", "用户名":
			devices[pos].User = value
		case "PASSWORD", "PASS", "密码":
			devices[pos].Password = value
		case "CMDSET", "CMDSETNAME", "COMMANDSET", "命令集", "命令集合":
			devices[pos].CmdSet = value
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}

	for i := range devices {
		devices[i] = devices[i].withDefaults()
	}
	return devices, nil
}

// SaveDevices 把设备列表整体写回 devices.ini（原子写，避免写一半断电损坏文件）。
// 校验失败时返回中文错误，前端直接显示在编辑窗口里。
func SaveDevices(devices []DeviceConfig) error {
	path, err := DevicesPath()
	if err != nil {
		return err
	}

	seenName := make(map[string]bool, len(devices))
	seenID := make(map[string]bool, len(devices))
	var sb strings.Builder
	sb.WriteString("; SerialMateX 被测设备列表（由界面保存时自动生成，也可以手工编辑）\n")
	sb.WriteString("; 段名是设备 ID，由软件分配，请不要手工修改。\n\n")

	for i := range devices {
		d := devices[i].withDefaults()
		if d.Name == "" {
			return fmt.Errorf("设备名称不能为空")
		}
		if strings.ContainsAny(d.Name, "[]\r\n") {
			return fmt.Errorf("设备名称不能包含方括号或换行: %s", d.Name)
		}
		if seenName[d.Name] {
			return fmt.Errorf("设备名称重复: %s", d.Name)
		}
		seenName[d.Name] = true

		if d.ID == "" {
			d.ID = NextDeviceID(devices[:i])
		}
		if seenID[d.ID] {
			return fmt.Errorf("设备 ID 重复: %s", d.ID)
		}
		seenID[d.ID] = true
		if strings.ContainsAny(d.ID, "[]\r\n") {
			return fmt.Errorf("设备 ID 非法: %s", d.ID)
		}

		if d.Kind == DeviceSSH {
			if d.Host == "" {
				return fmt.Errorf("SSH 设备「%s」缺少 IP / 主机名", d.Name)
			}
			if d.User == "" {
				return fmt.Errorf("SSH 设备「%s」缺少用户名", d.Name)
			}
		} else if d.Port == "" {
			return fmt.Errorf("串口设备「%s」缺少 COM 端口", d.Name)
		}
		devices[i].ID = d.ID

		fmt.Fprintf(&sb, "[%s]\n", d.ID)
		fmt.Fprintf(&sb, "Name=%s\n", d.Name)
		fmt.Fprintf(&sb, "Kind=%s\n", d.Kind)
		if d.CmdSet != "" {
			fmt.Fprintf(&sb, "CmdSet=%s\n", d.CmdSet)
		}
		if d.Kind == DeviceSSH {
			fmt.Fprintf(&sb, "Host=%s\n", d.Host)
			fmt.Fprintf(&sb, "SSHPORT=%d\n", d.SSHPort)
			fmt.Fprintf(&sb, "USER=%s\n", d.User)
			fmt.Fprintf(&sb, "PASSWORD=%s\n", d.Password)
		} else {
			fmt.Fprintf(&sb, "Port=%s\n", d.Port)
			fmt.Fprintf(&sb, "BAUD=%d\n", d.BaudRate)
			fmt.Fprintf(&sb, "DATA=%d\n", d.DataBits)
			fmt.Fprintf(&sb, "STOP=%s\n", formatStopBitsText(d.StopBits))
			fmt.Fprintf(&sb, "PARITY=%s\n", d.Parity)
		}
		sb.WriteString("\n")
	}

	return writeFileAtomic(path, sb.String())
}

// GetDeviceConfigs 读取 devices.ini；文件不存在时按模板创建，返回空列表。
func (a *App) GetDeviceConfigs() []DeviceConfig {
	ensureDevicesFile()
	path, err := DevicesPath()
	if err != nil {
		return []DeviceConfig{}
	}
	devices, err := parseDevicesFile(path)
	if err != nil {
		return []DeviceConfig{}
	}
	if devices == nil {
		return []DeviceConfig{}
	}
	return devices
}

// SaveDevices 是界面调用的保存入口：落盘后立即刷新运行时会话列表。
func (a *App) SaveDevices(devices []DeviceConfig) error {
	if err := SaveDevices(devices); err != nil {
		return err
	}
	a.syncDeviceSessions()
	return nil
}

// GetDevicesPath 返回配置文件路径，方便界面提示用户去哪里编辑。
func (a *App) GetDevicesPath() string {
	path, err := DevicesPath()
	if err != nil {
		return devicesFileName
	}
	return path
}
