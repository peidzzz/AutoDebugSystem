package main

import "sync"

// rxChan 是一台被测设备的接收判定上下文。
//
// 改造前，vt / strip 直接挂在 taskEngine 上，全局只有一份状态，
// 于是「同时测多台设备」时会互相污染：A 设备的回显会被当成 B 设备的输出。
// 抽成独立结构后，每台设备各持一份，taskEngine 只保留一个默认实例兼容旧路径。
type rxChan struct {
	mu    sync.Mutex
	vt    vtText
	strip vtStripper
}

// feed 写入一批设备字节，返回去掉控制序列后的纯文本（日志 / 电流解析用）。
// vt 与 strip 的清洗状态都保存在结构里，跨 chunk 的 ESC 序列不会被劈坏。
func (r *rxChan) feed(data []byte) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.vt.Write(data)
	return r.strip.Write(data)
}

// text 返回当前屏幕文本快照（RX 匹配用）。
func (r *rxChan) text() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.vt.String()
}

// clear 清空接收上下文。调用时机：每轮开始、TX 发送之前、以及没有前置 TX 的 RX 开始处；
// 保证 RX 判定只认「本轮 / 本条 TX 之后」到达的数据，又不会把先于 RX 步骤到达的快应答清掉。
func (r *rxChan) clear() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.vt.Reset()
	r.strip.Reset()
}
