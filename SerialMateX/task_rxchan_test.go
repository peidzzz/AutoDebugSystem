package main

import (
	"strings"
	"testing"
)

// 两台设备的接收上下文必须互不串台：改造前 vt/strip 挂在 taskEngine 上只有一份，
// 同时测多台设备时 A 的回显会被算进 B 的匹配窗口。
func TestRxChanInstancesAreIndependent(t *testing.T) {
	a, b := &rxChan{}, &rxChan{}
	a.feed([]byte("READY\r\n"))
	b.feed([]byte("BUSY\r\n"))

	if got := a.text(); !strings.Contains(got, "READY") || strings.Contains(got, "BUSY") {
		t.Fatalf("rxChan a 串台: %q", got)
	}
	if got := b.text(); !strings.Contains(got, "BUSY") || strings.Contains(got, "READY") {
		t.Fatalf("rxChan b 串台: %q", got)
	}

	b.clear()
	if got := strings.TrimSpace(b.text()); got != "" {
		t.Fatalf("clear 没清干净: %q", got)
	}
}

// 跨 chunk 的 ESC 序列必须在同一个 rxChan 里保持状态，不能被按块重置。
func TestRxChanKeepsStripperStateAcrossChunks(t *testing.T) {
	r := &rxChan{}
	first := r.feed([]byte("AB\x1b[31"))
	second := r.feed([]byte("mCD\x1b[0m"))
	if plain := first + second; strings.ContainsRune(plain, '\x1b') || !strings.Contains(plain, "ABCD") {
		t.Fatalf("控制序列没有被完整吞掉: %q", plain)
	}
}