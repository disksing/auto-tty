package ptyterm

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"

	"github.com/creack/pty"
	"github.com/gdamore/tcell/v2"
	"github.com/hinshun/vt10x"
	"github.com/rivo/tview"
)

var ansiRegexp = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)

const (
	vtAttrReverse   int16 = 1 << 0
	vtAttrUnderline int16 = 1 << 1
	vtAttrBold      int16 = 1 << 2
	vtAttrItalic    int16 = 1 << 4
	vtAttrBlink     int16 = 1 << 5
)

// View renders vt10x terminal and proxies user input into PTY.
type View struct {
	*tview.Box

	onRedraw func()

	mu      sync.Mutex
	term    vt10x.Terminal
	ptyFile *os.File
	cols    int
	rows    int
	onEnter func()
}

// NewView constructs PTY terminal view component.
func NewView(onRedraw func()) *View {
	view := &View{
		Box:      tview.NewBox(),
		onRedraw: onRedraw,
		term:     vt10x.New(vt10x.WithSize(80, 24)),
		cols:     80,
		rows:     24,
	}
	view.SetBorder(true).SetTitle("pty")
	return view
}

func (v *View) SetPTYFile(file *os.File) {
	v.mu.Lock()
	v.ptyFile = file
	v.mu.Unlock()
}

func (v *View) SetOnEnter(fn func()) {
	v.mu.Lock()
	v.onEnter = fn
	v.mu.Unlock()
}

func (v *View) WriteBytes(data []byte) {
	v.mu.Lock()
	_, _ = v.term.Write(data)
	v.mu.Unlock()
	if v.onRedraw != nil {
		v.onRedraw()
	}
}

func (v *View) Reset() {
	v.mu.Lock()
	v.term = vt10x.New(vt10x.WithSize(v.cols, v.rows))
	v.mu.Unlock()
	if v.onRedraw != nil {
		v.onRedraw()
	}
}

func (v *View) SnapshotForAI(maxRows, maxCols int) (string, string) {
	v.mu.Lock()
	defer v.mu.Unlock()

	v.term.Lock()
	defer v.term.Unlock()

	rows := v.rows
	cols := v.cols
	if rows <= 0 || cols <= 0 {
		return "", ""
	}

	if maxRows > 0 && rows > maxRows {
		rows = maxRows
	}
	if maxCols > 0 && cols > maxCols {
		cols = maxCols
	}

	lines := make([]string, 0, rows)
	for row := 0; row < rows; row++ {
		lineRunes := make([]rune, cols)
		for col := 0; col < cols; col++ {
			glyph := v.term.Cell(col, row)
			r := glyph.Char
			if r == 0 {
				r = ' '
			}
			lineRunes[col] = r
		}
		lines = append(lines, strings.TrimRight(string(lineRunes), " "))
	}

	screen := strings.TrimRight(strings.Join(lines, "\n"), "\n")
	cursor := v.term.Cursor()
	cursorText := fmt.Sprintf("[cursor row=%d col=%d]", cursor.Y+1, cursor.X+1)
	return screen, cursorText
}

func (v *View) Draw(screen tcell.Screen) {
	v.Box.DrawForSubclass(screen, v)

	x, y, width, height := v.GetInnerRect()
	if width <= 0 || height <= 0 {
		return
	}

	v.mu.Lock()
	if width != v.cols || height != v.rows {
		v.cols = width
		v.rows = height
		v.term.Resize(width, height)
		if v.ptyFile != nil {
			_ = pty.Setsize(v.ptyFile, &pty.Winsize{Cols: uint16(width), Rows: uint16(height)})
		}
	}

	v.term.Lock()
	defer v.term.Unlock()

	for row := range height {
		for col := range width {
			glyph := v.term.Cell(col, row)
			r := glyph.Char
			if r == 0 {
				r = ' '
			}

			style := vtGlyphStyle(glyph)
			screen.SetContent(x+col, y+row, r, nil, style)
		}
	}

	if v.HasFocus() && v.term.CursorVisible() {
		cursor := v.term.Cursor()
		cursorX, cursorY := x+cursor.X, y+cursor.Y
		if cursor.X >= 0 && cursor.X < width && cursor.Y >= 0 && cursor.Y < height {
			screen.ShowCursor(cursorX, cursorY)
		}
	}
	v.mu.Unlock()
}

func (v *View) InputHandler() func(event *tcell.EventKey, setFocus func(p tview.Primitive)) {
	return v.WrapInputHandler(func(event *tcell.EventKey, setFocus func(p tview.Primitive)) {
		if event == nil {
			return
		}
		triggerObserveSync := false
		if bytesToSend, ok := keyEventToBytes(event); ok {
			v.mu.Lock()
			f := v.ptyFile
			v.mu.Unlock()
			if f != nil && len(bytesToSend) > 0 {
				_, _ = f.Write(bytesToSend)
			}
			for _, b := range bytesToSend {
				if b == '\r' || b == '\n' {
					triggerObserveSync = true
					break
				}
			}
		}
		if triggerObserveSync {
			v.mu.Lock()
			cb := v.onEnter
			v.mu.Unlock()
			if cb != nil {
				cb()
			}
		}
	})
}

func (v *View) MouseHandler() func(action tview.MouseAction, event *tcell.EventMouse, setFocus func(p tview.Primitive)) (consumed bool, capture tview.Primitive) {
	return v.WrapMouseHandler(func(action tview.MouseAction, event *tcell.EventMouse, setFocus func(p tview.Primitive)) (bool, tview.Primitive) {
		if event == nil {
			return false, nil
		}
		x, y := event.Position()
		if action == tview.MouseLeftClick && v.InRect(x, y) {
			setFocus(v)
			return true, nil
		}
		return false, nil
	})
}

func (v *View) PasteHandler() func(text string, setFocus func(p tview.Primitive)) {
	return v.WrapPasteHandler(func(text string, setFocus func(p tview.Primitive)) {
		if text == "" {
			return
		}
		triggerObserveSync := strings.ContainsAny(text, "\r\n")
		v.mu.Lock()
		f := v.ptyFile
		cb := v.onEnter
		v.mu.Unlock()
		if f != nil {
			_, _ = f.Write([]byte(text))
		}
		if triggerObserveSync && cb != nil {
			cb()
		}
	})
}

func vtGlyphStyle(glyph vt10x.Glyph) tcell.Style {
	style := tcell.StyleDefault

	fg, ok := vtColorToTCell(glyph.FG, true)
	if ok {
		style = style.Foreground(fg)
	}

	bg, ok := vtColorToTCell(glyph.BG, false)
	if ok {
		style = style.Background(bg)
	}

	if glyph.Mode&vtAttrBold != 0 {
		style = style.Bold(true)
	}
	if glyph.Mode&vtAttrUnderline != 0 {
		style = style.Underline(true)
	}
	if glyph.Mode&vtAttrItalic != 0 {
		style = style.Italic(true)
	}
	if glyph.Mode&vtAttrBlink != 0 {
		style = style.Blink(true)
	}
	if glyph.Mode&vtAttrReverse != 0 {
		style = style.Reverse(true)
	}

	return style
}

func vtColorToTCell(color vt10x.Color, foreground bool) (tcell.Color, bool) {
	if color == vt10x.DefaultFG || color == vt10x.DefaultBG || color == vt10x.DefaultCursor {
		return tcell.ColorDefault, false
	}

	if color.ANSI() {
		return ansiColorToTCell(color), true
	}

	if color < 256 {
		return tcell.PaletteColor(int(color)), true
	}

	if foreground {
		return tcell.ColorWhite, true
	}
	return tcell.ColorBlack, true
}

func ansiColorToTCell(color vt10x.Color) tcell.Color {
	switch color {
	case vt10x.Black:
		return tcell.ColorBlack
	case vt10x.Red:
		return tcell.ColorMaroon
	case vt10x.Green:
		return tcell.ColorGreen
	case vt10x.Yellow:
		return tcell.ColorOlive
	case vt10x.Blue:
		return tcell.ColorNavy
	case vt10x.Magenta:
		return tcell.ColorPurple
	case vt10x.Cyan:
		return tcell.ColorTeal
	case vt10x.LightGrey:
		return tcell.ColorSilver
	case vt10x.DarkGrey:
		return tcell.ColorGray
	case vt10x.LightRed:
		return tcell.ColorRed
	case vt10x.LightGreen:
		return tcell.ColorLime
	case vt10x.LightYellow:
		return tcell.ColorYellow
	case vt10x.LightBlue:
		return tcell.ColorBlue
	case vt10x.LightMagenta:
		return tcell.ColorFuchsia
	case vt10x.LightCyan:
		return tcell.ColorAqua
	case vt10x.White:
		return tcell.ColorWhite
	default:
		return tcell.ColorDefault
	}
}

// NormalizeChunk strips ansi/control noise from PTY output for model context.
func NormalizeChunk(raw string) string {
	if raw == "" {
		return ""
	}

	cleaned := stripANSI(raw)
	cleaned = strings.ReplaceAll(cleaned, "\r", "")

	runes := make([]rune, 0, len(cleaned))
	for _, ch := range cleaned {
		switch {
		case ch == '\b':
			if len(runes) > 0 {
				runes = runes[:len(runes)-1]
			}
		case ch == '\n' || ch == '\t':
			runes = append(runes, ch)
		case ch >= 32 && ch != 127:
			runes = append(runes, ch)
		}
	}

	return string(runes)
}

func stripANSI(s string) string {
	return ansiRegexp.ReplaceAllString(s, "")
}

// ParseKeySequence parses tokenized key syntax, e.g. "ihello<esc>:wq<enter>".
func ParseKeySequence(sequence string) ([]byte, error) {
	result := make([]byte, 0, len(sequence))
	for index := 0; index < len(sequence); {
		if sequence[index] == '<' {
			relEnd := strings.IndexByte(sequence[index:], '>')
			if relEnd > 1 {
				token := sequence[index+1 : index+relEnd]
				if mapped, ok := parseKeyToken(token); ok {
					result = append(result, mapped...)
					index += relEnd + 1
					continue
				}
			}
		}

		if sequence[index] == '\\' && index+1 < len(sequence) {
			switch sequence[index+1] {
			case 'n':
				result = append(result, '\n')
				index += 2
				continue
			case 'r':
				result = append(result, '\r')
				index += 2
				continue
			case 't':
				result = append(result, '\t')
				index += 2
				continue
			case '\\':
				result = append(result, '\\')
				index += 2
				continue
			}
		}

		result = append(result, sequence[index])
		index++
	}
	return result, nil
}

func parseKeyToken(token string) ([]byte, bool) {
	key := strings.ToLower(strings.TrimSpace(token))
	switch key {
	case "esc", "escape":
		return []byte{0x1b}, true
	case "enter", "return", "cr":
		return []byte{'\r'}, true
	case "tab":
		return []byte{'\t'}, true
	case "space":
		return []byte{' '}, true
	case "bs", "backspace", "del", "delete":
		return []byte{0x7f}, true
	case "up":
		return []byte("\x1b[A"), true
	case "down":
		return []byte("\x1b[B"), true
	case "right":
		return []byte("\x1b[C"), true
	case "left":
		return []byte("\x1b[D"), true
	case "home":
		return []byte("\x1b[H"), true
	case "end":
		return []byte("\x1b[F"), true
	case "pgup", "pageup":
		return []byte("\x1b[5~"), true
	case "pgdn", "pagedown":
		return []byte("\x1b[6~"), true
	case "lt":
		return []byte{'<'}, true
	case "gt":
		return []byte{'>'}, true
	}

	if strings.HasPrefix(key, "c-") {
		return parseCtrlToken(key[2:])
	}
	if strings.HasPrefix(key, "ctrl-") {
		return parseCtrlToken(key[5:])
	}

	return nil, false
}

func parseCtrlToken(raw string) ([]byte, bool) {
	raw = strings.TrimSpace(raw)
	if len(raw) != 1 {
		return nil, false
	}
	char := raw[0]
	if char >= 'a' && char <= 'z' {
		char = char - 'a' + 'A'
	}
	if char == '?' {
		return []byte{0x7f}, true
	}
	if (char < 'A' || char > 'Z') && char != '@' && char != '[' && char != '\\' && char != ']' && char != '^' && char != '_' {
		return nil, false
	}
	return []byte{char & 0x1f}, true
}

func keyEventToBytes(event *tcell.EventKey) ([]byte, bool) {
	if event == nil {
		return nil, false
	}

	r := event.Rune()
	if r != 0 {
		if event.Modifiers()&tcell.ModCtrl != 0 {
			if b, ok := parseCtrlToken(string(r)); ok {
				return b, true
			}
		}
		return []byte(string(r)), true
	}

	switch event.Key() {
	case tcell.KeyEnter:
		return []byte{'\r'}, true
	case tcell.KeyTab:
		return []byte{'\t'}, true
	case tcell.KeyEsc:
		return []byte{0x1b}, true
	case tcell.KeyBackspace, tcell.KeyBackspace2:
		return []byte{0x7f}, true
	case tcell.KeyUp:
		return []byte("\x1b[A"), true
	case tcell.KeyDown:
		return []byte("\x1b[B"), true
	case tcell.KeyLeft:
		return []byte("\x1b[D"), true
	case tcell.KeyRight:
		return []byte("\x1b[C"), true
	case tcell.KeyHome:
		return []byte("\x1b[H"), true
	case tcell.KeyEnd:
		return []byte("\x1b[F"), true
	case tcell.KeyPgUp:
		return []byte("\x1b[5~"), true
	case tcell.KeyPgDn:
		return []byte("\x1b[6~"), true
	case tcell.KeyCtrlSpace:
		return []byte{0x00}, true
	case tcell.KeyCtrlA:
		return []byte{0x01}, true
	case tcell.KeyCtrlB:
		return []byte{0x02}, true
	case tcell.KeyCtrlD:
		return []byte{0x04}, true
	case tcell.KeyCtrlE:
		return []byte{0x05}, true
	case tcell.KeyCtrlF:
		return []byte{0x06}, true
	case tcell.KeyCtrlH:
		return []byte{0x08}, true
	case tcell.KeyCtrlI:
		return []byte{0x09}, true
	case tcell.KeyCtrlJ:
		return []byte{0x0a}, true
	case tcell.KeyCtrlK:
		return []byte{0x0b}, true
	case tcell.KeyCtrlL:
		return []byte{0x0c}, true
	case tcell.KeyCtrlM:
		return []byte{0x0d}, true
	case tcell.KeyCtrlN:
		return []byte{0x0e}, true
	case tcell.KeyCtrlO:
		return []byte{0x0f}, true
	case tcell.KeyCtrlP:
		return []byte{0x10}, true
	case tcell.KeyCtrlR:
		return []byte{0x12}, true
	case tcell.KeyCtrlS:
		return []byte{0x13}, true
	case tcell.KeyCtrlT:
		return []byte{0x14}, true
	case tcell.KeyCtrlU:
		return []byte{0x15}, true
	case tcell.KeyCtrlV:
		return []byte{0x16}, true
	case tcell.KeyCtrlW:
		return []byte{0x17}, true
	case tcell.KeyCtrlX:
		return []byte{0x18}, true
	case tcell.KeyCtrlY:
		return []byte{0x19}, true
	case tcell.KeyCtrlZ:
		return []byte{0x1a}, true
	case tcell.KeyCtrlBackslash:
		return []byte{0x1c}, true
	case tcell.KeyCtrlRightSq:
		return []byte{0x1d}, true
	case tcell.KeyCtrlCarat:
		return []byte{0x1e}, true
	case tcell.KeyCtrlUnderscore:
		return []byte{0x1f}, true
	}

	return nil, false
}
