package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// sshDialTimeout 是建立 TCP + SSH 握手的上限。设备在内网，8 秒足够；
// 超时后界面会拿到中文错误，而不是一直转圈。
const sshDialTimeout = 8 * time.Second

// sshInitScript 在拿到 shell 之后立刻执行：
//   - 清空 PS1，避免提示符混进设备的打印内容，干扰 RX 判定与日志；
//   - 显式打开回显（PTY 的 ECHO=1 已开一层，这里兜底某些不认 PTY 模式的 shell）。
//
// 回显必须打开：关掉后键盘输入在界面上完全没有反馈（看不到自己敲了什么），
// 上下左右这类方向键也被远端行编辑悄悄吃掉，看起来就是「连上了但什么都做不了」。
// 代价是设备会把收到的命令原样回显一遍，RX 判定会看到这行回显文本。
const sshInitScript = "export PS1=''\nstty echo 2>/dev/null\n"

// sshTerminalModes 是请求 PTY 时协商的终端模式。
// ECHO 必须是 1：关掉之后用户在界面上看不到自己敲了什么，上下左右这类方向键
// 也被远端行编辑静默吃掉，表现就是「SSH 连上了但像死机」。
func sshTerminalModes() ssh.TerminalModes {
	return ssh.TerminalModes{
		ssh.ECHO:          1,
		ssh.TTY_OP_ISPEED: 115200,
		ssh.TTY_OP_OSPEED: 115200,
	}
}

// sshTransport 把一个常驻 shell 包装成 io.ReadWriteCloser：
//
//	Write → 写 shell 的 stdin（命令按原样发，任务负责补 \r）
//	Read  → 读 shell 的 stdout（持续打印与命令输出都从这里来）
type sshTransport struct {
	client  *ssh.Client
	session *ssh.Session
	stdin   io.WriteCloser
	stdout  io.Reader

	closeOnce sync.Once
	closeErr  error
}

// openSSHTransport 登录一台 Linux 设备并开一个常驻 PTY shell。
// 密码认证 + 不校验主机指纹：这些是内网调试设备，没有固定 host key，
// 设计文档里已说明该取舍。
func openSSHTransport(cfg DeviceConfig) (io.ReadWriteCloser, error) {
	host := cfg.Host
	if host == "" {
		return nil, errors.New("SSH 缺少 IP / 主机名")
	}
	if cfg.User == "" {
		return nil, errors.New("SSH 缺少用户名")
	}
	port := cfg.SSHPort
	if port <= 0 || port > 65535 {
		port = defaultDeviceSSHPort
	}
	addr := net.JoinHostPort(host, strconv.Itoa(port))

	clientCfg := &ssh.ClientConfig{
		User:            cfg.User,
		Auth:            []ssh.AuthMethod{ssh.Password(cfg.Password)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         sshDialTimeout,
	}
	client, err := ssh.Dial("tcp", addr, clientCfg)
	if err != nil {
		return nil, fmt.Errorf("SSH 连接 %s 失败: %w", addr, err)
	}

	session, err := client.NewSession()
	if err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("SSH 打开会话失败: %w", err)
	}

	// 请求 PTY：让远端行缓冲、能正确响应 Ctrl+C 等控制字符。
	modes := sshTerminalModes()
	if err := session.RequestPty("xterm", 40, 120, modes); err != nil {
		_ = session.Close()
		_ = client.Close()
		return nil, fmt.Errorf("SSH 请求 PTY 失败: %w", err)
	}

	stdin, err := session.StdinPipe()
	if err != nil {
		_ = session.Close()
		_ = client.Close()
		return nil, fmt.Errorf("SSH 打开 stdin 失败: %w", err)
	}
	stdout, err := session.StdoutPipe()
	if err != nil {
		_ = session.Close()
		_ = client.Close()
		return nil, fmt.Errorf("SSH 打开 stdout 失败: %w", err)
	}

	if err := session.Shell(); err != nil {
		_ = session.Close()
		_ = client.Close()
		return nil, fmt.Errorf("SSH 启动 shell 失败: %w", err)
	}

	// 初始化脚本失败不影响使用（只是提示符可能还会出现）
	_, _ = io.WriteString(stdin, sshInitScript)

	return &sshTransport{
		client:  client,
		session: session,
		stdin:   stdin,
		stdout:  stdout,
	}, nil
}

// Read 读设备输出。
func (t *sshTransport) Read(p []byte) (int, error) {
	return t.stdout.Read(p)
}

// Write 把命令写进远端 shell。
func (t *sshTransport) Write(p []byte) (int, error) {
	return t.stdin.Write(p)
}

// Close 关闭 shell 与连接。
func (t *sshTransport) Close() error {
	t.closeOnce.Do(func() {
		if t.stdin != nil {
			_ = t.stdin.Close()
		}
		if t.session != nil {
			if err := t.session.Close(); err != nil {
				t.closeErr = err
			}
		}
		if t.client != nil {
			if err := t.client.Close(); err != nil && t.closeErr == nil {
				t.closeErr = err
			}
		}
	})
	return t.closeErr
}