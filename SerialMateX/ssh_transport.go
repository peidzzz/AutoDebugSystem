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

// sshInitScript 保留为空：登录后不再往 shell 灌任何初始化命令。
//
// 早先的版本在这里写 `PS1=''` 和 `stty -echo`，为了「输出干净」把提示符与回显一起关掉，
// 结果用户既看不到提示符（连 root:~# 都没了），指针键也失效。改成现在这样：
//   - 提示符保留，和普通 SSH 客户端看到的一致；
//   - 回显只在 PTY 协商里开（见 sshTerminalModes），不进 shell 再跑 stty；
//   - 行规程的 raw / canonical 完全交给 shell 自己的行编辑器决定。
const sshInitScript = ""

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
	// 不要在会话起来后再写 stty：那条命令会把行规程重新拉回 canonical 模式，
	// bash 的 readline 已经设好的 raw 模式会被它覆盖，之后方向键就一直攒到回车才交付，
	// 表现就是「上/下/左/右按了没反应」。回显只在 PTY 协商里开，交给 shell 自己管。
	modes := sshTerminalModes()
	if err := session.RequestPty("xterm-256color", 40, 160, modes); err != nil {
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

	// 保留提示符、不碰行规程：只在脚本非空时才写（当前为空，见 sshInitScript 的说明）。
	if sshInitScript != "" {
		_, _ = io.WriteString(stdin, sshInitScript)
	}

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