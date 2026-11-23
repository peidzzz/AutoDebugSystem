package main

import (
	"strings"
	"unicode/utf8"
)

// vtText 把带终端控制序列的字节流还原成「屏幕上看到的纯文本」。
//
// 只实现行内效果：退格/回车/制表、光标左右移动、擦除行；SGR 只吞不记。
// 行按列存：宽字符占 2 列（左格存字符，右格 cont=true），退格按列走，
// 语义与 docs/superpowers/specs/2026-11-23-terminal-sequences-design.md 一致。
type vtCell struct {
	ch   rune
	cont bool // true = 宽字符的右半格
}

const (
	vtMaxRunes = 16384 // 保留的屏幕文本上限（与原来 rxBuf 的 16KB 对齐）
	vtTabWidth = 8
)

type vtText struct {
	committed []rune // 已被换行提交的文本
	line      []vtCell
	cursor    int
	state     int // 0 ground, 1 esc, 2 csi, 3 osc, 4 osc-esc
	params    []byte
	pending   []byte // 不完整的 UTF-8 尾巴
}

// vtuRuneWidth 返回字符占的列数：0 组合符/零宽，2 宽字符，1 其余。
// East-Asian Ambiguous（±、°、─ 等）一律按 1 列，与设计文档一致。
func vtuRuneWidth(r rune) int {
	switch {
	case r < 32 || (r >= 0x7f && r < 0xa0):
		return 0
	case r >= 0x0300 && r <= 0x036f:
		return 0
	case r >= 0x200b && r <= 0x200f:
		return 0
	case r == 0xfe0f || r == 0xfeff:
		return 0
	case r >= 0x1100 && r <= 0x115f:
		return 2
	case r >= 0x2e80 && r <= 0x303e:
		return 2
	case r >= 0x3041 && r <= 0x33ff:
		return 2
	case r >= 0x3400 && r <= 0x4dbf:
		return 2
	case r >= 0x4e00 && r <= 0x9fff:
		return 2
	case r >= 0xa000 && r <= 0xa4cf:
		return 2
	case r >= 0xac00 && r <= 0xd7a3:
		return 2
	case r >= 0xf900 && r <= 0xfaff:
		return 2
	case r >= 0xfe10 && r <= 0xfe19:
		return 2
	case r >= 0xfe30 && r <= 0xfe6f:
		return 2
	case r >= 0xff00 && r <= 0xff60:
		return 2
	case r >= 0xffe0 && r <= 0xffe6:
		return 2
	case r >= 0x1f300 && r <= 0x1f64f:
		return 2
	case r >= 0x1f900 && r <= 0x1f9ff:
		return 2
	case r >= 0x20000 && r <= 0x3fffd:
		return 2
	}
	return 1
}

func (v *vtText) Reset() {
	v.committed = v.committed[:0]
	v.line = v.line[:0]
	v.cursor = 0
	v.state = 0
	v.params = v.params[:0]
	v.pending = v.pending[:0]
}

// String 返回「屏幕上看到的文本」：已提交的行 + 当前行。
func (v *vtText) String() string {
	var b strings.Builder
	b.WriteString(string(v.committed))
	b.WriteString(v.lineText())
	return b.String()
}

func (v *vtText) lineText() string {
	var b strings.Builder
	for _, c := range v.line {
		if c.cont || c.ch == 0 {
			continue
		}
		b.WriteRune(c.ch)
	}
	return b.String()
}

// Write 吃进一段接收字节：完整字符立即处理，多字节字符不完整时留到下次。
func (v *vtText) Write(data []byte) {
	v.pending = append(v.pending, data...)
	for len(v.pending) > 0 {
		r, size := utf8.DecodeRune(v.pending)
		if r == utf8.RuneError && size == 1 {
			if !utf8.FullRune(v.pending) {
				return // 等下一块把字补齐
			}
			v.pending = v.pending[1:] // 非法字节，丢弃
			continue
		}
		v.pending = v.pending[size:]
		v.feed(r)
	}
}

func (v *vtText) feed(r rune) {
	switch v.state {
	case 0:
		switch r {
		case '\n':
			v.commitLine()
		case '\r':
			v.cursor = 0
		case '\b', 0x7f:
			v.backspace()
		case '\t':
			v.tab()
		case 0x1b:
			v.state = 1
		default:
			if r < 0x20 {
				return
			}
			v.put(r)
		}
	case 1: // ESC
		switch {
		case r == '[':
			v.state = 2
			v.params = v.params[:0]
		case r == ']':
			v.state = 3
		case r == 0x1b: // 连着两个 ESC：重新开始一个序列，别把后面的 [K 当正文
			v.state = 1
		case r >= 0x20 && r <= 0x2f: // 中间字节，继续吞
		default:
			v.state = 0
		}
	case 2: // CSI
		switch {
		case r >= 0x20 && r <= 0x3f:
			if len(v.params) < 32 {
				v.params = append(v.params, byte(r))
			}
		case r >= 0x40 && r <= 0x7e:
			v.execCSI(r)
			v.state = 0
		default:
			v.state = 0
		}
	case 3: // OSC：吞到 BEL 或 ESC \
		if r == 0x07 {
			v.state = 0
		} else if r == 0x1b {
			v.state = 4
		}
	case 4: // OSC 收到 ESC 之后
		if r == '\\' {
			v.state = 0
		} else {
			v.state = 3
		}
	}
}

func (v *vtText) execCSI(final rune) {
	switch final {
	case 'K':
		v.eraseLine(v.csiArg(0))
	case 'J':
		v.line = v.line[:0]
		v.cursor = 0
	case 'D':
		n := v.csiArg(1)
		v.cursor -= n
		if v.cursor < 0 {
			v.cursor = 0
		}
		v.alignCursor()
	case 'C':
		n := v.csiArg(1)
		v.cursor += n
		if v.cursor > vtMaxRunes {
			v.cursor = vtMaxRunes
		}
		v.ensure(v.cursor)
	case 'G':
		v.cursor = v.csiArg(1) - 1
		if v.cursor < 0 {
			v.cursor = 0
		}
		if v.cursor > vtMaxRunes {
			v.cursor = vtMaxRunes
		}
		v.ensure(v.cursor)
	default:
		// m（SGR）以及其它序列：只吞掉，不产生可见字符
	}
}

// csiArg 解析第 i 个参数，缺省返回 def。
func (v *vtText) csiArg(def int) int {
	if len(v.params) == 0 {
		return def
	}
	parts := strings.Split(string(v.params), ";")
	if len(parts) <= 0 {
		return def
	}
	n := 0
	got := false
	for _, c := range parts[0] {
		if c < '0' || c > '9' {
			return def
		}
		n = n*10 + int(c-'0')
		got = true
	}
	if !got {
		return def
	}
	return n
}

func (v *vtText) eraseLine(mode int) {
	switch mode {
	case 0:
		if v.cursor < len(v.line) {
			v.line = v.line[:v.cursor]
		}
	case 1:
		// 清到光标为止。光标可能落在宽字符的右半格上，所以多清一格并交给 clearAt
		// 处理另一半，否则会留下孤立的半个汉字。
		end := v.cursor
		if end >= len(v.line) {
			end = len(v.line) - 1
		}
		for i := 0; i <= end; i++ {
			v.clearAt(i)
		}
	case 2:
		v.line = v.line[:0]
		v.cursor = 0
	default:
		if v.cursor < len(v.line) {
			v.line = v.line[:v.cursor]
		}
	}
}

func (v *vtText) commitLine() {
	v.committed = append(v.committed, []rune(v.lineText())...)
	v.committed = append(v.committed, '\n')
	v.line = v.line[:0]
	v.cursor = 0
	if len(v.committed) > vtMaxRunes {
		drop := len(v.committed) - vtMaxRunes
		v.committed = append(v.committed[:0], v.committed[drop:]...)
	}
}

func (v *vtText) ensure(n int) {
	for len(v.line) < n {
		v.line = append(v.line, vtCell{ch: ' '})
	}
}

// clearAt 把第 i 列变成空格；若该列属于宽字符，连带清掉另一半。
func (v *vtText) clearAt(i int) {
	if i < 0 || i >= len(v.line) {
		return
	}
	if v.line[i].cont {
		if i > 0 {
			v.line[i-1] = vtCell{ch: ' '}
		}
		v.line[i] = vtCell{ch: ' '}
		return
	}
	if i+1 < len(v.line) && v.line[i+1].cont {
		v.line[i+1] = vtCell{ch: ' '}
	}
	v.line[i] = vtCell{ch: ' '}
}

func (v *vtText) alignCursor() {
	if v.cursor > 0 && v.cursor < len(v.line) && v.line[v.cursor].cont {
		v.cursor--
	}
}

// backspace 只把光标左移一列（终端语义）：删字由随后的空格覆盖或 ESC[K 完成，
// 所以一次退格绝不会把宽字符削成半个。
func (v *vtText) backspace() {
	if v.cursor > 0 {
		v.cursor--
	}
}

func (v *vtText) trimFront(n int) {
	if n <= 0 || n >= len(v.line) {
		return
	}
	// 裁剪点不能落在宽字符的右半格上，否则会留下一个孤立的 cont
	for n < len(v.line) && v.line[n].cont {
		n++
	}
	if n >= len(v.line) {
		return
	}
	v.line = append(v.line[:0], v.line[n:]...)
	v.cursor -= n
	if v.cursor < 0 {
		v.cursor = 0
	}
	v.alignCursor()
}

func (v *vtText) tab() {
	next := (v.cursor/vtTabWidth + 1) * vtTabWidth
	v.ensure(next)
	if v.cursor < next {
		v.cursor = next
	}
}

func (v *vtText) put(r rune) {
	if v.cursor >= vtMaxRunes {
		v.trimFront(vtMaxRunes / 2)
	}
	w := vtuRuneWidth(r)
	if w == 0 {
		return
	}
	v.ensure(v.cursor + w)
	v.clearAt(v.cursor)
	if w == 2 {
		v.clearAt(v.cursor + 1)
		v.line[v.cursor] = vtCell{ch: r}
		v.line[v.cursor+1] = vtCell{cont: true}
	} else {
		v.line[v.cursor] = vtCell{ch: r}
	}
	v.cursor += w
}

// vtStripper 去终端控制序列，保留正文与 \r \n \b 等排版字符，用于写日志。
// 状态必须跨 chunk 保存：串口读循环按任意边界切片，ESC 序列被劈开是常态，
// 无状态的按块清洗会把后半段当正文写进日志（"\x1b[01;3" + "1m..." → "1m..."）。
type vtStripper struct {
	state int
}

func (s *vtStripper) Reset() { s.state = 0 }

// Write 吃掉一段接收字节里的控制序列，返回可以直接写日志的文本。
func (s *vtStripper) Write(data []byte) string {
	var b strings.Builder
	for _, c := range data {
		switch s.state {
		case 0:
			if c == 0x1b {
				s.state = 1
				continue
			}
			b.WriteByte(c)
		case 1: // ESC
			switch {
			case c == '[':
				s.state = 2
			case c == ']':
				s.state = 3
			case c == 0x1b: // 连着两个 ESC：重新开始一个序列
				s.state = 1
			case c >= 0x20 && c <= 0x2f: // 中间字节，继续吞
			case c >= 0x80:
				// ESC 后面跟了非 ASCII（多半不是真序列）：保留这一字节，别吞掉半个汉字
				s.state = 0
				b.WriteByte(c)
			default:
				s.state = 0
			}
		case 2: // CSI：参数 0x20-0x3f，final 0x40-0x7e
			if c >= 0x20 && c <= 0x3f {
				continue
			}
			s.state = 0
		case 3: // OSC：吞到 BEL 或 ESC \
			switch c {
			case 0x07:
				s.state = 0
			case 0x1b:
				s.state = 4
			}
		case 4: // OSC 里的 ESC
			if c == '\\' {
				s.state = 0
			} else {
				s.state = 3
			}
		}
	}
	return b.String()
}

// stripVT 是无状态的便捷版本（测试用）；跨 chunk 请用 vtStripper。
func stripVT(data []byte) string {
	var s vtStripper
	return s.Write(data)
}
