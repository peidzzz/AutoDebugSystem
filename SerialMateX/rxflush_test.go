package main

import "testing"

// 串口事件合并：攒起来的字节要在一次 flush 里按到达顺序发出去，发完清空。
func TestRxFlusherMergesChunks(t *testing.T) {
	var got [][]byte
	rxEmitHook = func(b []byte) { got = append(got, append([]byte(nil), b...)) }
	defer func() { rxEmitHook = nil }()

	a := &App{}
	a.queueRxData([]byte("ab"))
	a.queueRxData([]byte("cd"))
	a.flushRxData()
	a.flushRxData() // 没有新数据：不应重复发

	if len(got) != 1 {
		t.Fatalf("flush 次数 = %d，想要 1", len(got))
	}
	if string(got[0]) != "abcd" {
		t.Fatalf("合并结果 = %q，想要 %q", got[0], "abcd")
	}

	a.queueRxData([]byte("e"))
	a.flushRxData()
	if len(got) != 2 || string(got[1]) != "e" {
		t.Fatalf("第二次合并 = %v，想要 [[abcd] [e]]", got)
	}
}

// 空缓冲时 flush 不发事件（连接建立后 20ms 一次的 ticker 会一直空转）。
func TestRxFlusherEmptyNoop(t *testing.T) {
	calls := 0
	rxEmitHook = func(b []byte) { calls++ }
	defer func() { rxEmitHook = nil }()

	a := &App{}
	a.flushRxData()
	if calls != 0 {
		t.Fatalf("空缓冲发了 %d 次事件，想要 0", calls)
	}
}