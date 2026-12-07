package main

import (
	"testing"

	"golang.org/x/crypto/ssh"
)

// 回显必须是开的：关掉后界面上看不到自己敲的字，方向键也没有任何反馈，
// 用户会以为「SSH 连上了但用不了」。
func TestSSHKeepsEchoEnabled(t *testing.T) {
	if got := sshTerminalModes()[ssh.ECHO]; got != 1 {
		t.Fatalf("PTY 的 ECHO 应为 1，实际 %d", got)
	}
}

// 登录后不能再往 shell 里写 stty：它会把 readline 已经切好的 raw 模式拉回 canonical，
// 方向键从此攒到回车才交付（看起来就是「按了没反应」）；PS1 也不能清，否则提示符没了。
func TestSSHDoesNotTouchShellTermios(t *testing.T) {
	if sshInitScript != "" {
		t.Fatalf("登录后不应再执行初始化脚本（会破坏 readline 的 raw 模式 / 清掉提示符），实际: %q", sshInitScript)
	}
}