package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// auto_cmd.txt：右侧栏 "AUTO CMD" 的命令列表，一行一条命令。
// 用纯文本而不是 INI，因为命令里常常带有 '=' / ':' / 空格，任何分隔符都会打架。
//
// 每行格式为 “TYPE 命令文本 数字”，TYPE 取 TX 或 RX，数字放在行尾（两位，00 ~ 99）：
//
//	TX AT+RST 00
//	RX ready 05
//
// 为了兼容手写的旧文件：没有 TX/RX 前缀的行按 TX 处理；行尾没有数字时数字按 0 处理；
// 第 34 轮那种 “数字在类型后面” 的格式（“TX 0 AT+RST”）也能读，写回时会自动改成新格式。
const autoCmdFileName = "auto_cmd.txt"

// 多套命令（命令集合）：
// 默认集合仍然就是上面这个 auto_cmd.txt（老用户升级后命令不会丢）；
// 其余集合各存成 auto_cmds\<名字>.txt，auto_cmd_active.txt 记住当前用的是哪一套。
const (
	autoCmdSetsDirName   = "auto_cmds"
	autoCmdActiveFileName = "auto_cmd_active.txt"
	autoCmdDefaultSetName = "默认"
	maxAutoCmdSetNameLen  = 32
)

// maxAutoCmdNumber 是数字框允许的最大值：界面上只保留两位。
const maxAutoCmdNumber = 99

// 导入 / 导出时用到的错误。
var (
	errNoAutoCmdInFile  = errors.New("文件里没有可用的命令")
	errBadExportDir     = errors.New("导出目录无效")
	errAutoCmdSetName    = errors.New("命令集合名不能为空，且不能包含 \\ / : * ? \" < > | 等字符")
	errAutoCmdSetExists  = errors.New("同名命令集合已经存在")
	errAutoCmdSetActive  = errors.New("正在使用这套命令，先切换到别的集合再删除")
	errAutoCmdSetMissing = errors.New("命令集合不存在")
	errAutoCmdSetBuiltin = errors.New("默认集合不能删除")
)

const autoCmdTemplate = `# SerialMateX AUTO CMD 命令列表
# 一行一条命令，格式：TX <命令文本> <数字> / RX <命令文本> <数字>
# 数字在行尾，两位（00 ~ 99），默认 00
# 行尾可加 hex=1（按十六进制字节发送）/ enter=0（不自动补回车），只对 TX 行有效
# TX 用绿色显示，RX 用红色显示；以 # 或 ; 开头的行是注释，不会被载入
# 示例：
# TX AT+RST 00
# TX 01 02 03 00 hex=1
# RX ready 05
# RX Width x2{AND}Speed 8GT/s 00   ← RX 行可用 {AND} 连接多段期望，都出现过即算命中（顺序不限）

`

// AutoCmd 是一条自动命令：Type 为 "TX" 或 "RX"，Number 为行尾数字（00 ~ 99，默认 0），Text 为命令内容。
// Hex 表示 TX 内容按十六进制字节解析，Enter 表示 TX 末尾自动补 \r；两者只对 TX 有意义，
// 缺省为 Hex=false、Enter=true，写盘时只在非默认时写 hex=1 / enter=0。
type AutoCmd struct {
	Type   string `json:"type"`
	Number int    `json:"number"`
	Text   string `json:"text"`
	Hex    bool   `json:"hex"`
	Enter  bool   `json:"enter"`
}

// autoCmdRoot 返回命令配置所在目录：优先环境变量（测试隔离用），否则与可执行文件同目录的 config。
func autoCmdRoot() string {
	if dir := strings.TrimSpace(os.Getenv("SERIALMATEX_AUTOCMD_DIR")); dir != "" {
		return dir
	}
	return configDir()
}

// autoCmdSetPath 返回某一套命令的文件路径；默认集合就是根目录下的 auto_cmd.txt。
func autoCmdSetPath(root, name string) string {
	if name == "" || name == autoCmdDefaultSetName {
		return filepath.Join(root, autoCmdFileName)
	}
	return filepath.Join(root, autoCmdSetsDirName, name+".txt")
}

// readActiveAutoCmdSet 读当前集合名；文件不存在或内容非法时按默认集合处理。
func readActiveAutoCmdSet(root string) string {
	data, err := os.ReadFile(filepath.Join(root, autoCmdActiveFileName))
	if err != nil {
		return ""
	}
	name := strings.TrimSpace(string(data))
	if name == autoCmdDefaultSetName || validateAutoCmdSetName(name) != nil {
		return ""
	}
	return name
}

// writeActiveAutoCmdSet 记住当前集合；默认集合写空内容（保持与旧版本完全一致的 auto_cmd.txt）。
func writeActiveAutoCmdSet(root, name string) error {
	if name == autoCmdDefaultSetName {
		name = ""
	}
	return writeFileAtomic(filepath.Join(root, autoCmdActiveFileName), name)
}

// validateAutoCmdSetName 校验集合名：非空、不含路径分隔符与 Windows 非法字符、不是 . / ..。
func validateAutoCmdSetName(name string) error {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > maxAutoCmdSetNameLen || name == "." || name == ".." {
		return errAutoCmdSetName
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(`\/:*?"<>|`, r) {
			return errAutoCmdSetName
		}
	}
	return nil
}

// AutoCmdPath 返回当前集合文件的路径：优先环境变量指定的目录，否则 config 目录。
func AutoCmdPath() (string, error) {
	root := autoCmdRoot()
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", err
	}
	return autoCmdSetPath(root, readActiveAutoCmdSet(root)), nil
}

// ensureAutoCmdFile 在文件不存在时写入模板，保证用户能找到并手工编辑它。
func (a *App) ensureAutoCmdFile() error {
	path, err := AutoCmdPath()
	if err != nil {
		return err
	}
	if _, statErr := os.Stat(path); statErr == nil {
		return nil
	}
	return writeFileAtomic(path, autoCmdTemplate)
}

// GetAutoCmds 读取命令列表；注释行与空行会被跳过。
func (a *App) GetAutoCmds() []AutoCmd {
	path, err := AutoCmdPath()
	if err != nil {
		return []AutoCmd{}
	}
	_ = a.ensureAutoCmdFile()

	data, readErr := os.ReadFile(path)
	if readErr != nil {
		return []AutoCmd{}
	}
	return parseAutoCmdsText(string(data))
}

// parseAutoCmdLine 解析一行 “TX AT+RST 00” / “RX ready 05”；没有前缀时按 TX 处理。
// 行尾的 hex=1 / enter=0 关键字会先被削掉（RX 行同样吞掉、但不生效），再按行尾数字取延时；
// 数字拆不出来时数字为 0，关键字缺省为 Hex=false、Enter=true。
// 另外兼容第 34 轮 “TX 0 AT+RST”（数字紧跟在类型后面）的写法。
func parseAutoCmdLine(line string) AutoCmd {
	// 支持 “TX xxx”、“TX:xxx”、“TX=xxx”
	for _, sep := range []string{" ", "\t", ":", "="} {
		if idx := strings.Index(line, sep); idx > 0 {
			tag := strings.ToUpper(strings.TrimSpace(line[:idx]))
			if tag == "TX" || tag == "RX" {
				return parseAutoCmdBody(tag, strings.TrimSpace(line[idx+len(sep):]))
			}
		}
	}
	return parseAutoCmdBody("TX", line)
}

// parseAutoCmdBody 按类型解析 “命令文本 [数字]”：TX / RX 都先削掉行尾的 hex= / enter= 关键字。
// RX 是文本包含匹配：关键字要被吞掉（否则会留在匹配文本里、还会拆丢行尾延时数字），
// 但不许改变行为，两个开关一律钉回缺省值 Hex=false、Enter=true。
func parseAutoCmdBody(tag, rest string) AutoCmd {
	body, asHex, withEnter := splitAutoCmdKeywords(rest)
	cmd := mkat(tag, body)
	if tag == "RX" {
		cmd.Hex, cmd.Enter = false, true
		return cmd
	}
	cmd.Hex, cmd.Enter = asHex, withEnter
	return cmd
}

// splitAutoCmdKeywords 从行尾往前削掉 hex= / enter= 关键字，返回清理后的命令文本与两个已带缺省的值。
// 只认整词（大小写不敏感，值接受 1/0、true/false、on/off、是/否），并且必须从行尾连续匹配：
// 遇到第一个不是关键字的词就停，所以文本中间的 “AT+HEX=1” 不会被误吞。
func splitAutoCmdKeywords(rest string) (body string, asHex bool, withEnter bool) {
	body = strings.TrimSpace(rest)
	asHex, withEnter = false, true
	for {
		i := strings.LastIndexAny(body, " \t")
		token, head := body, ""
		if i >= 0 {
			token, head = body[i+1:], strings.TrimSpace(body[:i])
		}

		name, value, ok := strings.Cut(strings.ToLower(token), "=")
		if !ok {
			break
		}
		flag, ok := parseCmdKeywordBool(value)
		if !ok {
			break
		}
		switch name {
		case "hex":
			asHex = flag
		case "enter":
			withEnter = flag
		default:
			return strings.TrimSpace(body), asHex, withEnter
		}
		body = head
	}
	return strings.TrimSpace(body), asHex, withEnter
}

// parseCmdKeywordBool 解析 hex= / enter= 的取值：1/0、true/false、on/off、是/否，大小写不敏感。
func parseCmdKeywordBool(value string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "on", "是":
		return true, true
	case "0", "false", "off", "否":
		return false, true
	}
	return false, false
}

// mkat 把 “命令文本 [数字]”（数字在行尾）拆成 AutoCmd；拆不出来时整段当文本、数字为 0。
func mkat(tag, rest string) AutoCmd {
	text := strings.TrimSpace(rest)
	if text == "" {
		return AutoCmd{Type: tag, Number: 0, Text: ""}
	}

	// 新格式：数字在行尾
	if i := strings.LastIndexAny(text, " \t"); i > 0 {
		head, last := strings.TrimSpace(text[:i]), strings.TrimSpace(text[i+1:])
		if head != "" && isAllDigits(last) {
			if n, err := strconv.Atoi(last); err == nil {
				return AutoCmd{Type: tag, Number: clampInt(n, 0, maxAutoCmdNumber), Text: head}
			}
		}
	}

	// 兼容旧格式：数字紧跟在类型后面（“TX 0 AT+RST”）
	if i := strings.IndexAny(text, " \t"); i > 0 {
		first, tail := text[:i], strings.TrimSpace(text[i+1:])
		if tail != "" && isAllDigits(first) {
			if n, err := strconv.Atoi(first); err == nil {
				return AutoCmd{Type: tag, Number: clampInt(n, 0, maxAutoCmdNumber), Text: tail}
			}
		}
	}

	return AutoCmd{Type: tag, Number: 0, Text: text}
}

// isAllDigits 判断是否只由 0-9 组成（空串返回 false）。
func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// SaveAutoCmds 原子地写回命令列表（先把内容写进临时文件再改名）。
func (a *App) SaveAutoCmds(cmds []AutoCmd) error {
	path, err := AutoCmdPath()
	if err != nil {
		return err
	}
	return writeFileAtomic(path, formatAutoCmds(cmds))
}

// GetAutoCmdPath 返回配置文件路径，供界面显示。
func (a *App) GetAutoCmdPath() string {
	path, err := AutoCmdPath()
	if err != nil {
		return autoCmdFileName
	}
	return path
}

// cmdKeyToken 是命令里可以使用的功能键标记：发送时会被替换成对应的实际字节。
// 标记不区分大小写，写在花括号里，例如 “AT+RST{ENTER}{UP}”。
type cmdKeyToken struct {
	name string
	seq  string
}

// cmdKeyTokens 支持的功能键（顺序无关，扫描时按花括号匹配查表）。
var cmdKeyTokens = []cmdKeyToken{
	{"ENTER", "\r"},
	{"CR", "\r"},
	{"LF", "\n"},
	{"TAB", "\t"},
	{"ESC", "\x1b"},
	{"UP", "\x1b[A"},
	{"DOWN", "\x1b[B"},
	{"RIGHT", "\x1b[C"},
	{"LEFT", "\x1b[D"},
	{"HOME", "\x1b[H"},
	{"END", "\x1b[F"},
	{"PGUP", "\x1b[5~"},
	{"PGDN", "\x1b[6~"},
	{"DEL", "\x1b[3~"},
	{"INS", "\x1b[2~"},
	{"BACKSPACE", "\x7f"},
	{"BS", "\x7f"},
	{"SPACE", " "},
}

// splitRxExpectations 把接收判定的多段期望按 {AND} 切开。
// 分隔符大小写不敏感、允许花括号内带空白（{ AND }），每段两端空白裁掉、空段丢弃；
// 没有分隔符时返回单元素切片，整段为空时返回 nil（调用方据此视为"不判定期望"）。
func splitRxExpectations(text string) []string {
	var parts []string
	rest := text
	for {
		idx, width := findAndSeparator(rest)
		if idx < 0 {
			if p := strings.TrimSpace(rest); p != "" {
				parts = append(parts, p)
			}
			return parts
		}
		if p := strings.TrimSpace(rest[:idx]); p != "" {
			parts = append(parts, p)
		}
		rest = rest[idx+width:]
	}
}

// hasAndSeparator 报告文本里是否出现 {AND} 分隔符（TX 命令的合法性校验用）。
func hasAndSeparator(text string) bool {
	idx, _ := findAndSeparator(text)
	return idx >= 0
}

// findAndSeparator 找第一个 {AND}（大小写不敏感、花括号内允许空白），返回起始下标与宽度。
func findAndSeparator(text string) (int, int) {
	for i := 0; i < len(text); i++ {
		if text[i] != '{' {
			continue
		}
		j := i + 1
		for j < len(text) && (text[j] == ' ' || text[j] == '\t') {
			j++
		}
		k := j
		for k-j < 3 && k < len(text) {
			c := text[k]
			if c >= 'a' && c <= 'z' {
				c -= 'a' - 'A'
			}
			if c != "AND"[k-j] {
				break
			}
			k++
		}
		if k-j != 3 {
			continue
		}
		for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
			k++
		}
		if k < len(text) && text[k] == '}' {
			return i, k + 1 - i
		}
	}
	return -1, 0
}

// decodeCmdText 把命令文本里的 {ENTER} / {UP} / {0x1B} 之类标记换成实际字节。
// 认不出的花括号内容原样保留，方便用户写普通文本。
func decodeCmdText(text string) string {
	return decodeCmdTextMode(text, false)
}

// decodeCmdTextMode 与 decodeCmdText 相同，但可以按远端终端当前的光标键模式选择序列：
// 普通模式下方向键是 CSI（ESC [ A），应用光标键模式（minicom 等全屏程序设置的 DECCKM）
// 下必须是 SS3（ESC O A）。发错形式时 ncurses 会把 CSI 序列只吃掉一个 ESC —— 等于按了
// 退出键，minicom 菜单会直接关闭。Home / End 同理；PgUp / PgDn / Del / Ins 两种模式相同。
func decodeCmdTextMode(text string, appCursor bool) string {
	table := make(map[string]string, len(cmdKeyTokens))
	for _, tk := range cmdKeyTokens {
		table[tk.name] = tk.seq
	}
	if appCursor {
		table["UP"] = "\x1bOA"
		table["DOWN"] = "\x1bOB"
		table["RIGHT"] = "\x1bOC"
		table["LEFT"] = "\x1bOD"
		table["HOME"] = "\x1bOH"
		table["END"] = "\x1bOF"
	}

	var b strings.Builder
	b.Grow(len(text))
	for i := 0; i < len(text); i++ {
		if text[i] != '{' {
			b.WriteByte(text[i])
			continue
		}
		end := strings.IndexByte(text[i:], '}')
		if end < 0 {
			b.WriteString(text[i:])
			break
		}
		inner := text[i+1 : i+end]
		if seq, ok := table[strings.ToUpper(strings.TrimSpace(inner))]; ok {
			b.WriteString(seq)
			i += end
			continue
		}
		// {0x0A} / {0X1B} 形式：任意单字节
		if seq, ok := decodeHexToken(inner); ok {
			b.WriteString(seq)
			i += end
			continue
		}
		// {CTRL+C} / {SHIFT+TAB} 这类组合键
		if seq, ok := decodeCmdKeyCombo(inner); ok {
			b.WriteString(seq)
			i += end
			continue
		}
		b.WriteString(text[i : i+end+1])
		i += end
	}
	return b.String()
}

// decodeCmdKeyCombo 解析 {CTRL+C} / {SHIFT+TAB} 这类组合键标记。
// 支持 CTRL+/CTRL-/C- 三种前缀写法，键名大小写不敏感；认不出的组合返回 false，标记原样保留。
func decodeCmdKeyCombo(inner string) (string, bool) {
	name := strings.ToUpper(strings.TrimSpace(inner))
	for _, prefix := range []string{"CTRL+", "CTRL-", "C-"} {
		if rest, ok := strings.CutPrefix(name, prefix); ok {
			return decodeCtrlKey(strings.TrimSpace(rest))
		}
	}
	if rest, ok := strings.CutPrefix(name, "SHIFT+"); ok {
		return decodeShiftKey(strings.TrimSpace(rest))
	}
	return "", false
}

// decodeCtrlKey 把 CTRL 组合键换算成终端控制字节：
// CTRL+A ~ CTRL+Z 是字母本身 & 0x1F（Ctrl+C → 0x03），CTRL+@ / CTRL+SPACE → 0x00，
// CTRL+[ / CTRL+\ / CTRL+] / CTRL+^ / CTRL+_ → 0x1B ~ 0x1F，CTRL+? → 0x7F；
// 方向键等扩展键按 xterm 的 “CSI 1;5X” 形式发送。
func decodeCtrlKey(key string) (string, bool) {
	switch key {
	case "@", "SPACE", "2":
		return "\x00", true
	case "[":
		return "\x1b", true
	case "\\":
		return "\x1c", true
	case "]":
		return "\x1d", true
	case "^":
		return "\x1e", true
	case "_":
		return "\x1f", true
	case "?":
		return "\x7f", true
	case "UP":
		return "\x1b[1;5A", true
	case "DOWN":
		return "\x1b[1;5B", true
	case "RIGHT":
		return "\x1b[1;5C", true
	case "LEFT":
		return "\x1b[1;5D", true
	}
	if len(key) == 1 && key[0] >= 'A' && key[0] <= 'Z' {
		return string([]byte{key[0] & 0x1f}), true
	}
	return "", false
}

// decodeShiftKey 把 SHIFT 组合键换算成 xterm 的扩展序列：
// SHIFT+TAB → ESC [ Z（反向制表），SHIFT+方向键 → CSI 1;2X。
func decodeShiftKey(key string) (string, bool) {
	switch key {
	case "TAB":
		return "\x1b[Z", true
	case "UP":
		return "\x1b[1;2A", true
	case "DOWN":
		return "\x1b[1;2B", true
	case "RIGHT":
		return "\x1b[1;2C", true
	case "LEFT":
		return "\x1b[1;2D", true
	}
	return "", false
}

// decodeHexToken 解析 “0x0A” 这样的单字节标记。
func decodeHexToken(inner string) (string, bool) {
	s := strings.TrimSpace(inner)
	if len(s) != 4 && len(s) != 3 {
		return "", false
	}
	if len(s) == 4 && !strings.EqualFold(s[:2], "0x") {
		return "", false
	}
	hexPart := s
	if len(s) == 4 {
		hexPart = s[2:]
	}
	v, err := strconv.ParseUint(hexPart, 16, 8)
	if err != nil {
		return "", false
	}
	return string([]byte{byte(v)}), true
}

// encodeCmdPayload 是 TX 载荷唯一的编码入口：
//   - asHex 时按空格分隔的十六进制字节解析，非法内容原样返回错误；
//   - 否则展开 {ENTER} / {UP} 之类功能键标记，并裁掉尾部空格 / 制表符；
//   - withEnter 且末字节不是回车（CR / LF）时补一个 CR，保证下位机能识别到一条完整命令。
func encodeCmdPayload(text string, asHex, withEnter bool) ([]byte, error) {
	return encodeCmdPayloadMode(text, asHex, withEnter, false)
}

// encodeCmdPayloadMode 是 encodeCmdPayload 的按终端模式版本：appCursor 为真时
// 方向键 / Home / End 展开成 SS3 序列（minicom 这类全屏程序要求的形式）。
func encodeCmdPayloadMode(text string, asHex, withEnter, appCursor bool) ([]byte, error) {
	var payload []byte
	if asHex {
		b, err := parseHexBytes(text)
		if err != nil {
			return nil, err
		}
		payload = b
	} else {
		// 只裁尾部的空格 / 制表符：显式写在末尾的 \r / \n 要保留，交给下面的 withEnter 判断。
		payload = []byte(strings.TrimRight(decodeCmdTextMode(text, appCursor), " \t"))
	}
	if withEnter && !strings.HasSuffix(string(payload), "\r") && !strings.HasSuffix(string(payload), "\n") {
		payload = append(payload, '\r')
	}
	return payload, nil
}

// buildTxPayload 生成 TX 命令实际要发送的字节，是 encodeCmdPayload 的兼容包装：
// 等价于 encodeCmdPayload(text, false, true)，老调用与老测试不用改。
func buildTxPayload(text string) string {
	payload, _ := encodeCmdPayload(text, false, true)
	return string(payload)
}

// formatCmdLogText 返回一条 TX 命令写进日志、推给界面时用的可读形态：
//   - HEX 命令按用户输入的字节列表显示（只把连续空白收成一个空格）；
//   - 文本命令保留 {ENTER} / {UP} 之类功能键标记 —— 真正发出去的是 ESC 序列，
//     直接写进日志就是乱码，这里仍显示标记，和设备收到的效果一一对应；
//   - 意外混进来的裸控制字符写成 {0xNN}，日志里不再出现不可见字符；
//   - 末尾的空格 / 制表符去掉（和发送前裁剪一致）。
func formatCmdLogText(text string, asHex bool) string {
	if asHex {
		return strings.Join(strings.Fields(text), " ")
	}

	var b strings.Builder
	b.Grow(len(text))
	for i := 0; i < len(text); i++ {
		c := text[i]
		switch {
		case c == '{':
			end := strings.IndexByte(text[i:], '}')
			if end < 0 {
				b.WriteString(text[i:])
				return strings.TrimRight(b.String(), " \t")
			}
			b.WriteString(text[i : i+end+1])
			i += end
		case c < 0x20 || c == 0x7f:
			fmt.Fprintf(&b, "{0x%02X}", c)
		default:
			b.WriteByte(c)
		}
	}
	return strings.TrimRight(b.String(), " \t")
}

// formatAutoCmds 生成 auto_cmd.txt 的内容（保存与导出共用）。
func formatAutoCmds(cmds []AutoCmd) string {
	var b strings.Builder
	b.WriteString("# SerialMateX AUTO CMD 命令列表\n")
	b.WriteString("# 一行一条命令，格式：TX <命令文本> <数字> / RX <命令文本> <数字>（数字在行尾，0 ~ 99）\n")
	b.WriteString("# 行尾可加 hex=1 / enter=0（只写在 TX 行，且只在非默认时写）\n")
	b.WriteString("# 命令里可用功能键标记：{ENTER} {TAB} {ESC} {UP} {DOWN} {LEFT} {RIGHT} {HOME} {END} {PGUP} {PGDN} {DEL} {INS} {BACKSPACE} {SPACE} {0x1B}\n")
	b.WriteString("# 组合键：{CTRL+C}（0x03，中断/复制）{CTRL+D} {CTRL+Z} {CTRL+[} {CTRL+]} {SHIFT+TAB}（反向制表）{SHIFT+UP/DOWN/LEFT/RIGHT} {CTRL+UP/DOWN/LEFT/RIGHT}\n")
	b.WriteString("# RX 行可用 {AND} 连接多段期望，都出现过即算命中（顺序不限），如 RX Width x2{AND}Speed 8GT/s 00\n")
	for _, cmd := range cmds {
		// 一条命令只能占一行：换行符会被压成空格，避免破坏文件结构
		text := strings.ReplaceAll(strings.ReplaceAll(cmd.Text, "\r", " "), "\n", " ")
		text = strings.TrimSpace(text)
		if text == "" {
			continue
		}
		tag := strings.ToUpper(strings.TrimSpace(cmd.Type))
		if tag != "RX" {
			tag = "TX"
		}
		b.WriteString(tag)
		b.WriteString(" ")
		b.WriteString(text)
		b.WriteString(" ")
		b.WriteString(strconv.Itoa(clampInt(cmd.Number, 0, maxAutoCmdNumber)))
		// 只写非默认值：Hex 为真写 hex=1，Enter 为假写 enter=0；RX 行一个都不写。
		if tag == "TX" {
			if cmd.Hex {
				b.WriteString(" hex=1")
			}
			if !cmd.Enter {
				b.WriteString(" enter=0")
			}
		}
		b.WriteString("\n")
	}
	return b.String()
}

// parseAutoCmdsText 解析整份命令文件内容（GetAutoCmds 与导入共用）。
func parseAutoCmdsText(content string) []AutoCmd {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	cmds := make([]AutoCmd, 0, len(lines))
	for _, line := range lines {
		text := strings.TrimSpace(line)
		if text == "" || strings.HasPrefix(text, "#") || strings.HasPrefix(text, ";") {
			continue
		}
		cmd := parseAutoCmdLine(text)
		if cmd.Text == "" {
			continue
		}
		cmds = append(cmds, cmd)
	}
	return cmds
}

// ImportAutoCmdsFrom 从指定文件读取命令并覆盖当前列表，返回导入条数。
func (a *App) ImportAutoCmdsFrom(path string) (int, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	cmds := parseAutoCmdsText(string(data))
	if len(cmds) == 0 {
		return 0, errNoAutoCmdInFile
	}
	if err := a.SaveAutoCmds(cmds); err != nil {
		return 0, err
	}
	return len(cmds), nil
}

// ExportAutoCmdsTo 把当前列表导出到 dir 下的 auto_cmd_export_<时间戳>.txt，返回完整路径（测试与“快速备份”用）。
func (a *App) ExportAutoCmdsTo(dir string, stamp time.Time) (string, error) {
	if strings.TrimSpace(dir) == "" {
		return "", errBadExportDir
	}
	name := "auto_cmd_export_" + stamp.Format("20060102_150405") + ".txt"
	out := filepath.Join(dir, name)
	if err := a.ExportAutoCmdsToFile(out); err != nil {
		return "", err
	}
	return out, nil
}

// ExportAutoCmdsToFile 把当前命令列表原样写到指定路径（用户在“另存为”里选的路径）。
func (a *App) ExportAutoCmdsToFile(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return errBadExportDir
	}
	return writeFileAtomic(path, formatAutoCmds(a.GetAutoCmds()))
}

// ExportAutoCmds 弹出“另存为”对话框，由用户指定导出路径；返回实际保存的路径（取消时返回空串）。
func (a *App) ExportAutoCmds() (string, error) {
	root := autoCmdRoot()
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", err
	}
	suggested := "auto_cmd_export_" + time.Now().Format("20060102_150405") + ".txt"
	picked, dlgErr := runtime.SaveFileDialog(a.ctx, runtime.SaveDialogOptions{
		Title:           "导出 AUTO CMD 命令",
		DefaultFilename: suggested,
		DefaultDirectory: root,
		Filters: []runtime.FileFilter{
			{DisplayName: "文本文件 (*.txt)", Pattern: "*.txt"},
			{DisplayName: "所有文件", Pattern: "*.*"},
		},
	})
	if dlgErr != nil {
		return "", dlgErr
	}
	if picked == "" {
		return "", nil // 用户取消
	}
	if err := a.ExportAutoCmdsToFile(picked); err != nil {
		return "", err
	}
	return picked, nil
}

// ImportAutoCmds 弹出文件选择框，选中后导入并覆盖当前列表；返回给界面显示的说明。
func (a *App) ImportAutoCmds() (string, error) {
	cfgPath, err := AutoCmdPath()
	if err != nil {
		return "", err
	}
	picked, dlgErr := runtime.OpenFileDialog(a.ctx, runtime.OpenDialogOptions{
		Title:            "导入 AUTO CMD 命令",
		DefaultDirectory: filepath.Dir(cfgPath),
		Filters: []runtime.FileFilter{
			{DisplayName: "文本文件 (*.txt)", Pattern: "*.txt"},
			{DisplayName: "所有文件", Pattern: "*.*"},
		},
	})
	if dlgErr != nil {
		return "", dlgErr
	}
	if picked == "" {
		return "", nil // 用户取消
	}
	n, impErr := a.ImportAutoCmdsFrom(picked)
	if impErr != nil {
		return "", impErr
	}
	return strconv.Itoa(n), nil
}

// AutoCmdSet 描述一套命令集合：默认集合就是根目录下的 auto_cmd.txt，
// 其余集合各存成 auto_cmds\<名字>.txt。Count 是文件里的有效命令条数，Active 表示当前正在使用。
type AutoCmdSet struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	Count   int    `json:"count"`
	Active  bool   `json:"active"`
	Builtin bool   `json:"builtin"`
}

// GetActiveAutoCmdSet 返回当前集合名（默认集合为「默认」）。
func (a *App) GetActiveAutoCmdSet() string {
	name := readActiveAutoCmdSet(autoCmdRoot())
	if name == "" {
		return autoCmdDefaultSetName
	}
	return name
}

// ListAutoCmdSets 列出全部集合：默认集合排第一，其余按名字排序。
func (a *App) ListAutoCmdSets() []AutoCmdSet {
	root := autoCmdRoot()
	_ = os.MkdirAll(root, 0o755)
	active := readActiveAutoCmdSet(root)
	defaultPath := filepath.Join(root, autoCmdFileName)
	sets := []AutoCmdSet{{
		Name:    autoCmdDefaultSetName,
		Path:    defaultPath,
		Count:   countAutoCmdFile(defaultPath),
		Active:  active == "",
		Builtin: true,
	}}

	entries, err := os.ReadDir(filepath.Join(root, autoCmdSetsDirName))
	if err != nil {
		return sets
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".txt") {
			continue
		}
		name := strings.TrimSuffix(e.Name(), filepath.Ext(e.Name()))
		if name == autoCmdDefaultSetName || validateAutoCmdSetName(name) != nil {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		path := autoCmdSetPath(root, name)
		sets = append(sets, AutoCmdSet{Name: name, Path: path, Count: countAutoCmdFile(path), Active: name == active})
	}
	return sets
}

// countAutoCmdFile 读一个命令文件里的有效条数；文件不存在或为空时返回 0。
func countAutoCmdFile(path string) int {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	return len(parseAutoCmdsText(string(data)))
}

// SwitchAutoCmdSet 切换当前使用的命令集合；集合文件不存在时补一份模板，再记住选择。
func (a *App) SwitchAutoCmdSet(name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		name = autoCmdDefaultSetName
	}
	if err := validateAutoCmdSetName(name); err != nil {
		return err
	}
	root := autoCmdRoot()
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	path := autoCmdSetPath(root, name)
	if _, err := os.Stat(path); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := writeFileAtomic(path, autoCmdTemplate); err != nil {
			return err
		}
	}
	return writeActiveAutoCmdSet(root, name)
}

// CreateAutoCmdSet 新建一套空命令集合（写入模板）并立刻切换过去。
func (a *App) CreateAutoCmdSet(name string) error {
	name = strings.TrimSpace(name)
	if err := validateAutoCmdSetName(name); err != nil {
		return err
	}
	if name == autoCmdDefaultSetName {
		return errAutoCmdSetExists
	}
	root := autoCmdRoot()
	if err := os.MkdirAll(filepath.Join(root, autoCmdSetsDirName), 0o755); err != nil {
		return err
	}
	path := autoCmdSetPath(root, name)
	if _, err := os.Stat(path); err == nil {
		return errAutoCmdSetExists
	}
	if err := writeFileAtomic(path, autoCmdTemplate); err != nil {
		return err
	}
	return writeActiveAutoCmdSet(root, name)
}

// DeleteAutoCmdSet 删除一套命令集合；默认集合与当前正在使用的集合不允许删除。
func (a *App) DeleteAutoCmdSet(name string) error {
	name = strings.TrimSpace(name)
	if err := validateAutoCmdSetName(name); err != nil {
		return err
	}
	if name == autoCmdDefaultSetName {
		return errAutoCmdSetBuiltin
	}
	root := autoCmdRoot()
	if readActiveAutoCmdSet(root) == name {
		return errAutoCmdSetActive
	}
	if err := os.Remove(autoCmdSetPath(root, name)); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return errAutoCmdSetMissing
		}
		return err
	}
	return nil
}
