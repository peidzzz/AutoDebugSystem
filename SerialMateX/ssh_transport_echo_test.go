package main

import (
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

// 回显必须是开的：关掉后界面上看不到自己敲的字，方向键也没有任何反馈，
// 用户会以为「SSH 连上了但用不了」。这里把两处开关都锁住，防回归。
func TestSSHKeepsEchoEnabled(t *testing.T) {
	if got := sshTerminalModes()[ssh.ECHO]; got != 1 {
		t.Fatalf("PTY 的 ECHO 应为 1，实际 %d", got)
	}
	if strings.Contains(sshInitScript, "stty -echo") {
		t.Fatalf("初始化脚本不应关闭回显，实际: %q", sshInitScript)
	}
	if !strings.Contains(sshInitScript, "stty echo") {
		t.Fatalf("初始化脚本应显式打开回显，实际: %q", sshInitScript)
	}
}