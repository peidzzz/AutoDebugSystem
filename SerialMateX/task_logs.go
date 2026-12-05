package main

import (
	"sync"
)

// deviceLogWriter 是每台被测设备（或单设备任务的主日志）的写入口。
// 任务 goroutine 写横幅 / TX / 判定行，设备读线程写 RX 数据，两者并发，
// 所以同一路径必须共用同一个 writer、共用一把锁。
type deviceLogWriter struct {
	mu     sync.Mutex
	path   string
	sealed bool
}

// appendRaw 原样追加（RX 数据用，保留 \r \n \b 排版）。
func (w *deviceLogWriter) appendRaw(text string) {
	w.write(text, false)
}

// appendMarked 追加一整行：文件末尾不是换行时先补一个换行，
// 避免这行粘在上一段没有换行的 RX 数据后面。
func (w *deviceLogWriter) appendMarked(line string) {
	w.write(line, true)
}

// seal 写入总结并封口：之后设备收尾瞬间吐出的字节不会排到总结后面。
func (w *deviceLogWriter) seal(text string) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.sealed {
		return
	}
	w.sealed = true
	w.appendFileLocked(text)
}

func (w *deviceLogWriter) write(text string, marked bool) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.sealed {
		return
	}
	prefix := ""
	if marked {
		if last, ok := lastFileByte(w.path); ok && last != '\n' {
			prefix = "\n"
		}
	}
	w.appendFileLocked(prefix + text)
}

func (w *deviceLogWriter) appendFileLocked(text string) {
	if w.path == "" {
		return
	}
	appendFile(w.path, text)
}

// --- 任务引擎上的设备日志登记 ---

// setDeviceLogs 在任务启动时登记本轮参与判定的设备日志。
func (t *taskEngine) setDeviceLogs(logs map[string]*deviceLogWriter) {
	t.devLogsMu.Lock()
	t.devLogs = logs
	t.devLogsMu.Unlock()
}

// deviceLog 取某台设备的日志；未参与本轮任务时返回 nil。
func (t *taskEngine) deviceLog(id string) *deviceLogWriter {
	t.devLogsMu.Lock()
	defer t.devLogsMu.Unlock()
	return t.devLogs[id]
}

// feedDevice 由设备读线程调用：RX 文本写进该设备的日志，并解析电流。
// （RX 匹配用的是 deviceSession 自己的 rxChan，这里不再重复喂一遍。）
func (t *taskEngine) feedDevice(id, plain string) {
	t.mu.Lock()
	if !t.rt.Running {
		t.mu.Unlock()
		return
	}
	t.rt.Current, t.curVal, t.hasCurr = parseCurrentChunk(plain, t.curVal, t.hasCurr)
	t.mu.Unlock()

	if w := t.deviceLog(id); w != nil {
		w.appendRaw(plain)
	}
}

// clearDeviceLogs 任务结束后释放登记（避免设备输出继续往日志里写）。
func (t *taskEngine) clearDeviceLogs() {
	t.devLogsMu.Lock()
	t.devLogs = nil
	t.devLogsMu.Unlock()
}
