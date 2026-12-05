package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// startTestSSHServer 起一个只用于测试的 SSH 服务器：
// 密码正确就接受，接受 shell 后立刻发 READY，并把收到的每段输入回显成 "echo:..."。
func startTestSSHServer(t *testing.T, user, password string) (int, func()) {
	t.Helper()

	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("生成 host key: %v", err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatalf("host key signer: %v", err)
	}

	serverCfg := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			if c.User() == user && string(pass) == password {
				return nil, nil
			}
			return nil, errors.New("bad credentials")
		},
	}
	serverCfg.AddHostKey(signer)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				sshConn, chans, reqs, err := ssh.NewServerConn(conn, serverCfg)
				if err != nil {
					return
				}
				defer sshConn.Close()
				go ssh.DiscardRequests(reqs)
				for newCh := range chans {
					if newCh.ChannelType() != "session" {
						_ = newCh.Reject(ssh.UnknownChannelType, "only session")
						continue
					}
					ch, chReqs, err := newCh.Accept()
					if err != nil {
						continue
					}
					go serveTestSession(ch, chReqs)
				}
			}()
		}
	}()

	port := ln.Addr().(*net.TCPAddr).Port
	cleanup := func() {
		_ = ln.Close()
	}
	return port, cleanup
}

// serveTestSession 处理 pty-req / shell 请求，拿到 shell 后先发 READY，再逐段回显。
func serveTestSession(ch ssh.Channel, reqs <-chan *ssh.Request) {
	defer ch.Close()
	for req := range reqs {
		switch req.Type {
		case "pty-req", "shell", "env", "window-change":
			_ = req.Reply(true, nil)
			if req.Type == "shell" {
				_, _ = io.WriteString(ch, "READY\r\n")
				go func() {
					buf := make([]byte, 256)
					for {
						n, err := ch.Read(buf)
						if n > 0 {
							_, _ = ch.Write([]byte("echo:" + string(buf[:n])))
						}
						if err != nil {
							return
						}
					}
				}()
			}
		default:
			_ = req.Reply(false, nil)
		}
	}
}

// sshPump 用一个常驻 goroutine 把连接上的字节灌进 channel。
// 整条测试只建一次：每次读都新建 goroutine 的话，上一个 goroutine 会把
// 下一段输出抢走（ch 缓冲里握着），后面的断言就只看到空字符串。
type sshPump struct {
	ch chan sshChunk
	sb strings.Builder
}

type sshChunk struct {
	err error
	b   []byte
}

func newSSHPump(r io.Reader) *sshPump {
	p := &sshPump{ch: make(chan sshChunk, 64)}
	go func() {
		buf := make([]byte, 256)
		for {
			n, err := r.Read(buf)
			cp := make([]byte, n)
			copy(cp, buf[:n])
			p.ch <- sshChunk{err: err, b: cp}
			if err != nil {
				return
			}
		}
	}()
	return p
}

// until 在超时内持续收集，直到累计内容包含 want。
func (p *sshPump) until(t *testing.T, want string) string {
	t.Helper()
	for {
		if strings.Contains(p.sb.String(), want) {
			return p.sb.String()
		}
		select {
		case c := <-p.ch:
			p.sb.Write(c.b)
			if c.err != nil {
				t.Fatalf("读 SSH 输出失败: %v（已收到 %q）", c.err, p.sb.String())
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("等待 %q 超时，已收到 %q", want, p.sb.String())
		}
	}
}

// SSH 传输层：登录、PTY、常驻 shell、读输出、写命令。
func TestSSHTransportReadWrite(t *testing.T) {
	port, stop := startTestSSHServer(t, "pi", "secret")
	defer stop()

	cfg := DeviceConfig{Kind: DeviceSSH, Host: "127.0.0.1", SSHPort: port, User: "pi", Password: "secret"}
	tr, err := openSSHTransport(cfg)
	if err != nil {
		t.Fatalf("openSSHTransport: %v", err)
	}
	defer tr.Close()

	pump := newSSHPump(tr)
	pump.until(t, "READY")
	if _, err := tr.Write([]byte("uname -a\r")); err != nil {
		t.Fatalf("write: %v", err)
	}
	// 服务端按“每次 Read 回显一段”实现，初始化脚本和这条命令可能落进同一次 Read，
// 所以只等命令正文出现即可（回显前缀由下一句断言覆盖）。
	pump.until(t, "uname -a")
	if !strings.Contains(pump.sb.String(), "echo:") {
		t.Fatalf("服务端没有回显写入内容: %q", pump.sb.String())
	}
}

// 密码错误要返回能看懂的中文错误，而不是一直挂着。
func TestSSHTransportBadPassword(t *testing.T) {
	port, stop := startTestSSHServer(t, "pi", "secret")
	defer stop()

	cfg := DeviceConfig{Kind: DeviceSSH, Host: "127.0.0.1", SSHPort: port, User: "pi", Password: "wrong"}
	_, err := openSSHTransport(cfg)
	if err == nil || !strings.Contains(err.Error(), "SSH 连接") {
		t.Fatalf("错误密码应返回 SSH 连接错误，实际 %v", err)
	}
}

// 缺主机或用户名时给出明确的字段错误。
func TestSSHTransportMissingFields(t *testing.T) {
	if _, err := openSSHTransport(DeviceConfig{Kind: DeviceSSH, User: "pi"}); err == nil || !strings.Contains(err.Error(), "主机名") {
		t.Fatalf("缺主机名错误不对: %v", err)
	}
	if _, err := openSSHTransport(DeviceConfig{Kind: DeviceSSH, Host: "1.2.3.4"}); err == nil || !strings.Contains(err.Error(), "用户名") {
		t.Fatalf("缺用户名错误不对: %v", err)
	}
}