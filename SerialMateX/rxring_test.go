package main

import (
	"bytes"
	"testing"
)

// 未写满时 Bytes 必须原样返回写入顺序。
func TestRxRingNotWrapped(t *testing.T) {
	r := newRxRing(8)
	r.Write([]byte("abc"))
	r.Write([]byte("de"))
	if got := string(r.Bytes()); got != "abcde" {
		t.Fatalf("got %q, want abcde", got)
	}
	if r.Len() != 5 || r.Cap() != 8 {
		t.Fatalf("Len/Cap = %d/%d", r.Len(), r.Cap())
	}
}

// 环形回绕后仍按写入顺序返回，且只保留最近 cap 字节。
func TestRxRingWrapped(t *testing.T) {
	r := newRxRing(8)
	r.Write([]byte("abcdef"))
	r.Write([]byte("ghij")) // 越过容量，覆盖 ab
	if got := string(r.Bytes()); got != "cdefghij" {
		t.Fatalf("got %q, want cdefghij", got)
	}
	r.Write([]byte("k"))
	if got := string(r.Bytes()); got != "defghijk" {
		t.Fatalf("got %q, want defghijk", got)
	}
}

// 单次写入超过容量时只保留末尾 cap 字节。
func TestRxRingOversizedWrite(t *testing.T) {
	r := newRxRing(4)
	r.Write([]byte("0123456789"))
	if got := string(r.Bytes()); got != "6789" {
		t.Fatalf("got %q, want 6789", got)
	}
	// 再写一轮，覆盖的应该还是最近的数据
	r.Write([]byte("AB"))
	if got := string(r.Bytes()); got != "89AB" {
		t.Fatalf("got %q, want 89AB", got)
	}
}

// Bytes 返回副本：调用方修改它不能影响缓冲内容。
func TestRxRingBytesIsCopy(t *testing.T) {
	r := newRxRing(8)
	r.Write([]byte("hello"))
	b := r.Bytes()
	b[0] = 'X'
	if got := string(r.Bytes()); got != "hello" {
		t.Fatalf("Bytes 暴露了内部缓冲: %q", got)
	}
}

// Reset 之后长度归零，再写入重新从空开始。
func TestRxRingReset(t *testing.T) {
	r := newRxRing(8)
	r.Write([]byte("abcdefgh"))
	r.Reset()
	if r.Len() != 0 || r.Bytes() != nil {
		t.Fatalf("Reset 没清干净: len=%d bytes=%q", r.Len(), r.Bytes())
	}
	r.Write([]byte("xy"))
	if got := string(r.Bytes()); got != "xy" {
		t.Fatalf("got %q, want xy", got)
	}
}

// 默认构造必须使用 8 MiB 容量（设计约定，别被随手改小）。
func TestRxRingDefaultCapacity(t *testing.T) {
	if got := newRxRing(0).Cap(); got != rxRingCapacity {
		t.Fatalf("默认容量 = %d, want %d", got, rxRingCapacity)
	}
	if rxRingCapacity != 8<<20 {
		t.Fatalf("rxRingCapacity = %d, want 8 MiB", rxRingCapacity)
	}
}

// 大量随机写入后，Bytes 必须等于「所有输入拼接后的最后 cap 字节」。
func TestRxRingMatchesSlidingWindow(t *testing.T) {
	r := newRxRing(64)
	var all []byte
	chunk := make([]byte, 7)
	for i := 0; i < 200; i++ {
		for j := range chunk {
			chunk[j] = byte('a' + (i*7+j)%26)
		}
		r.Write(chunk)
		all = append(all, chunk...)
	}
	if len(all) > 64 {
		all = all[len(all)-64:]
	}
	if got := r.Bytes(); !bytes.Equal(got, all) {
		t.Fatalf("环形缓冲与滑动窗口不一致:\n got %q\nwant %q", got, all)
	}
}