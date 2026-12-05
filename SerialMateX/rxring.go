package main

// rxRingCapacity 是每台设备保留的接收缓冲上限（8 MiB）。
// 取这个量级是因为 115200 波特下每秒约 11.5 KB，8 MiB 够 12 分钟满速输出；
// 四台设备全开也只有 32 MiB，对桌面程序可以接受。
const rxRingCapacity = 8 << 20

// rxRing 是定长的字节环形缓冲：满了就丢最旧的数据，读取时按写入顺序返回。
// 它不负责终端状态（清屏、退格），只保存「设备吐出过的原始字节」，
// 用来在切换设备时把之前的打印原样回放。
type rxRing struct {
	buf []byte
	w   int // 下一次写入位置
	n   int // 已保存字节数，最大等于 cap(buf)
}

// newRxRing 创建一个容量为 capacity 字节的环形缓冲；capacity <= 0 时用默认值。
func newRxRing(capacity int) *rxRing {
	if capacity <= 0 {
		capacity = rxRingCapacity
	}
	return &rxRing{buf: make([]byte, capacity)}
}

// Write 追加数据；超出容量的部分会覆盖最旧的数据。
func (r *rxRing) Write(p []byte) {
	capLen := len(r.buf)
	if capLen == 0 || len(p) == 0 {
		return
	}
	if len(p) >= capLen {
		// 一次写入就超过整个缓冲：只保留末尾 capLen 字节，并回到 0 号位置，
		// 这样 Bytes 的「从 w 开始读一圈」逻辑仍然成立。
		copy(r.buf, p[len(p)-capLen:])
		r.w = 0
		r.n = capLen
		return
	}
	k := copy(r.buf[r.w:], p)
	if k < len(p) {
		copy(r.buf, p[k:])
	}
	r.w = (r.w + len(p)) % capLen
	r.n += len(p)
	if r.n > capLen {
		r.n = capLen
	}
}

// Len 返回当前保存的字节数。
func (r *rxRing) Len() int {
	return r.n
}

// Cap 返回容量。
func (r *rxRing) Cap() int {
	return len(r.buf)
}

// Bytes 按写入顺序返回一份副本；缓冲为空时返回 nil。
func (r *rxRing) Bytes() []byte {
	if r.n == 0 {
		return nil
	}
	if r.n < len(r.buf) {
		out := make([]byte, r.n)
		copy(out, r.buf[:r.n])
		return out
	}
	out := make([]byte, len(r.buf))
	k := copy(out, r.buf[r.w:])
	copy(out[k:], r.buf[:r.w])
	return out
}

// Reset 清空缓冲（设备断开 / 用户清空接收区时调用）。
func (r *rxRing) Reset() {
	r.w = 0
	r.n = 0
}