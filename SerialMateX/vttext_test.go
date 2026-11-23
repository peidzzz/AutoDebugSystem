package main

import (
	"strings"
	"testing"
)

func TestVtuRuneWidth(t *testing.T) {
	cases := []struct {
		r    rune
		want int
	}{
		{'a', 1},
		{'你', 2},
		{'，', 2},
		{'\u0301', 0}, // 组合重音
		{'─', 1},      // 歧义宽度按 1 列
		{'😀', 2},
		{'ｱ', 1}, // 半角片假名
		{'Ａ', 2}, // 全角 A
	}
	for _, c := range cases {
		if got := vtuRuneWidth(c.r); got != c.want {
			t.Errorf("vtuRuneWidth(%q) = %d, want %d", c.r, got, c.want)
		}
	}
}

func TestVtTextPlain(t *testing.T) {
	var v vtText
	v.Write([]byte("hello\r\n"))
	if got, want := v.String(), "hello\n"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestVtTextSplitUTF8(t *testing.T) {
	var v vtText
	v.Write([]byte{0xe4, 0xbd})
	v.Write([]byte{0xa0})
	if got := v.String(); got != "你" {
		t.Fatalf("got %q want %q", got, "你")
	}
}

func TestVtTextBackspace(t *testing.T) {
	cases := []struct{ in, want string }{
		{"ab\b \b", "a "}, // 光标退一格、空格覆盖、再退一格：真实终端留下的就是一个空格
		{"abc\b\bX", "aXc"},
		{"ab\x7f\x7f", "ab"}, // 光标已在行首时不再后退
	}
	for _, c := range cases {
		var v vtText
		v.Write([]byte(c.in))
		if got := v.String(); got != c.want {
			t.Errorf("%q => %q, want %q", c.in, got, c.want)
		}
	}
}

func TestVtTextWideBackspace(t *testing.T) {
	cases := []struct{ in, want string }{
		{"你好\b\b", "你好"},          // 退格只移光标，不删字
		{"你好\b\b\x1b[K", "你"},     // 移两列后擦到行尾
		{"中文\b\b  \x1b[K", "中  "}, // 两个空格覆盖掉「文」，擦除落空
		{"你好\rA", "A 好"},          // 单列字符覆盖宽字符左半格，右半格变空格
	}
	for _, c := range cases {
		var v vtText
		v.Write([]byte(c.in))
		if got := v.String(); got != c.want {
			t.Errorf("%q => %q, want %q", c.in, got, c.want)
		}
	}
}

func TestVtTextCarriageReturn(t *testing.T) {
	cases := []struct{ in, want string }{
		{"abc\rX", "Xbc"},
		{"hello\rhi\r\n", "hillo\n"}, // 覆盖写，旧尾巴保留（真实终端如此）
	}
	for _, c := range cases {
		var v vtText
		v.Write([]byte(c.in))
		if got := v.String(); got != c.want {
			t.Errorf("%q => %q, want %q", c.in, got, c.want)
		}
	}
}

func TestVtTextEraseLine(t *testing.T) {
	cases := []struct{ in, want string }{
		{"abc\x1b[2K", ""},
		{"abcdef\x1b[3D\x1b[K", "abc"},
		{"abcdef\x1b[3D\x1b[1K", "   def"},
		{"abc\x1b[K", "abc"}, // 光标在行尾，擦不到东西
	}
	for _, c := range cases {
		var v vtText
		v.Write([]byte(c.in))
		if got := v.String(); got != c.want {
			t.Errorf("%q => %q, want %q", c.in, got, c.want)
		}
	}
}

func TestVtTextCursorMove(t *testing.T) {
	cases := []struct{ in, want string }{
		{"abc\x1b[2DXY", "aXY"},
		{"a\x1b[3CX", "a   X"},
		{"abc\x1b[1GZ", "Zbc"},
	}
	for _, c := range cases {
		var v vtText
		v.Write([]byte(c.in))
		if got := v.String(); got != c.want {
			t.Errorf("%q => %q, want %q", c.in, got, c.want)
		}
	}
}

func TestVtTextSwallowSgr(t *testing.T) {
	var v vtText
	v.Write([]byte("\x1b[01;31m\x1b[KWidth\x1b[m\x1b[K x2"))
	if got, want := v.String(), "Width x2"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestVtTextSwallowOscAndUnknown(t *testing.T) {
	cases := []struct{ in, want string }{
		{"\x1b]0;title\x07ok", "ok"},
		{"\x1b[5Aok", "ok"},
		{"a\x1b(Bb", "ab"},
		{"a\x1b[?25lb", "ab"},
	}
	for _, c := range cases {
		var v vtText
		v.Write([]byte(c.in))
		if got := v.String(); got != c.want {
			t.Errorf("%q => %q, want %q", c.in, got, c.want)
		}
	}
}

func TestStripVT(t *testing.T) {
	in := "\x1b[01;31m\x1b[KWidth\x1b[m\x1b[K x2\r\n"
	if got, want := stripVT([]byte(in)), "Width x2\r\n"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	if got := stripVT([]byte("\x1b]0;t\x07ok")); got != "ok" {
		t.Fatalf("osc: got %q want %q", got, "ok")
	}
	// 日志保留 \b 与空格（append-only，不改写历史），但不能留下 ESC 或 [K
	got := stripVT([]byte("abc\b \x1b[K"))
	if strings.ContainsAny(got, "\x1b") {
		t.Fatalf("stripVT left ESC: %q", got)
	}
	if strings.Contains(got, "[K") {
		t.Fatalf("stripVT left [K: %q", got)
	}
	if got != "abc\b " {
		t.Fatalf("got %q want %q", got, "abc\b ")
	}
}

func TestVtTextResetAndCap(t *testing.T) {
	var v vtText
	v.Write([]byte("abc"))
	v.Reset()
	if got := v.String(); got != "" {
		t.Fatalf("reset: got %q", got)
	}
	long := strings.Repeat("x", vtMaxRunes+500)
	v.Write([]byte(long + "\n"))
	if n := len([]rune(v.String())); n > vtMaxRunes {
		t.Fatalf("cap: kept %d runes, want <= %d", n, vtMaxRunes)
	}
}
