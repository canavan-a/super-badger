package ui

import (
	"encoding/base64"
	"io"
	"os"
	"reflect"
	"strings"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// Keyboard selection in the input box. The textarea has none of its own, so
// the chat keeps an anchor: shift+movement sets it (if unset) and moves the
// cursor through the textarea as the plain key would; the selection is
// everything between the anchor and the cursor. While one exists the box is
// drawn here (selectionView) instead of by the textarea.

// taPos is a position in the draft: logical line and rune column.
type taPos struct{ row, col int }

func (p taPos) before(q taPos) bool { return p.row < q.row || p.row == q.row && p.col < q.col }

// selectMoves maps each selecting key to the plain movement it extends by.
var selectMoves = map[string]tea.KeyMsg{
	"shift+left":       {Type: tea.KeyLeft},
	"shift+right":      {Type: tea.KeyRight},
	"shift+up":         {Type: tea.KeyUp},
	"shift+down":       {Type: tea.KeyDown},
	"shift+home":       {Type: tea.KeyHome},
	"shift+end":        {Type: tea.KeyEnd},
	"ctrl+shift+left":  {Type: tea.KeyLeft, Alt: true}, // word back
	"ctrl+shift+right": {Type: tea.KeyRight, Alt: true},
	"alt+shift+left":   {Type: tea.KeyLeft, Alt: true},
	"alt+shift+right":  {Type: tea.KeyRight, Alt: true},
	"ctrl+shift+home":  {Type: tea.KeyCtrlHome}, // start of the whole draft
	"ctrl+shift+end":   {Type: tea.KeyCtrlEnd},
}

func (m *chatModel) cursorPos() taPos {
	li := m.ta.LineInfo()
	return taPos{m.ta.Line(), li.StartColumn + li.ColumnOffset}
}

// selection returns the selected range, start before end.
func (m *chatModel) selection() (start, end taPos, ok bool) {
	if m.selAnchor == nil {
		return taPos{}, taPos{}, false
	}
	a, c := *m.selAnchor, m.cursorPos()
	if lines := m.draftLines(); a.row >= len(lines) || a.col > len(lines[a.row]) {
		m.selAnchor = nil // the draft changed under it (sent, cleared...)
		return taPos{}, taPos{}, false
	}
	if a == c {
		return taPos{}, taPos{}, false
	}
	if c.before(a) {
		a, c = c, a
	}
	return a, c, true
}

func (m *chatModel) hasSelection() bool { _, _, ok := m.selection(); return ok }

func (m *chatModel) draftLines() [][]rune {
	var out [][]rune
	for _, l := range strings.Split(m.ta.Value(), "\n") {
		out = append(out, []rune(l))
	}
	return out
}

func (m *chatModel) selectedText() string {
	s, e, ok := m.selection()
	if !ok {
		return ""
	}
	lines := m.draftLines()
	if s.row == e.row {
		return string(lines[s.row][s.col:e.col])
	}
	parts := []string{string(lines[s.row][s.col:])}
	for r := s.row + 1; r < e.row; r++ {
		parts = append(parts, string(lines[r]))
	}
	return strings.Join(append(parts, string(lines[e.row][:e.col])), "\n")
}

// deleteSelection removes the selected text and leaves the cursor where it
// started.
func (m *chatModel) deleteSelection() {
	s, e, ok := m.selection()
	m.selAnchor = nil
	if ok {
		m.deleteRange(s, e)
	}
}

// deleteRange removes the draft text from s up to e and leaves the cursor at s.
func (m *chatModel) deleteRange(s, e taPos) {
	lines := m.draftLines()
	joined := append(append([]rune{}, lines[s.row][:s.col]...), lines[e.row][e.col:]...)
	out := append(append(append([][]rune{}, lines[:s.row]...), joined), lines[e.row+1:]...)
	strs := make([]string, len(out))
	for i, l := range out {
		strs[i] = string(l)
	}
	m.ta.SetValue(strings.Join(strs, "\n"))
	m.moveCursorTo(s)
}

// moveCursorTo puts the textarea's cursor at p. It only exposes moving up a
// line and setting the column, so climb from the end (where SetValue leaves
// it) to the row, then set the column.
func (m *chatModel) moveCursorTo(p taPos) {
	for m.ta.Line() > p.row {
		m.ta.CursorUp()
	}
	for m.ta.Line() < p.row {
		m.ta.CursorDown()
	}
	m.ta.SetCursor(p.col)
	m.ta, _ = m.ta.Update(nil) // let it scroll the cursor into view
}

// selectionKey handles k if it is about the selection, reporting whether it
// was consumed. Keys that type over a selection delete it first and are then
// left to the normal handling.
func (m *chatModel) selectionKey(k tea.KeyMsg) (tea.Cmd, bool) {
	s := k.String()
	if s == "ctrl+a" { // select the whole draft
		lines := m.draftLines()
		if m.ta.Value() == "" {
			m.selAnchor = nil
			return nil, true
		}
		m.selAnchor = &taPos{0, 0}
		m.moveCursorTo(taPos{len(lines) - 1, len(lines[len(lines)-1])})
		return nil, true
	}
	if mv, ok := selectMoves[s]; ok {
		if m.selAnchor == nil {
			p := m.cursorPos()
			m.selAnchor = &p
		}
		before := m.cursorPos()
		m.ta, _ = m.ta.Update(mv)
		// Up on the first line or down on the last goes to that end, as in
		// any editor (the textarea itself doesn't move).
		if m.cursorPos() == before {
			switch mv.Type {
			case tea.KeyUp:
				m.moveCursorTo(taPos{0, 0})
			case tea.KeyDown:
				lines := m.draftLines()
				m.moveCursorTo(taPos{len(lines) - 1, len(lines[len(lines)-1])})
			}
		}
		return nil, true
	}
	if !m.hasSelection() {
		m.selAnchor = nil
		return nil, false
	}
	switch {
	case s == "ctrl+x":
		m.copyToClipboard(m.expandPastes(m.selectedText()))
		m.deleteSelection()
		return nil, true
	case s == "backspace" || s == "delete" || s == "ctrl+h" || s == "ctrl+w" || s == "alt+backspace":
		m.deleteSelection()
		return nil, true
	case s == "esc":
		m.selAnchor = nil
		return nil, true
	case (k.Type == tea.KeyRunes || k.Type == tea.KeySpace) && !k.Alt, s == "alt+enter", s == "ctrl+j":
		m.deleteSelection() // typed or pasted text replaces the selection
		return nil, false
	}
	m.selAnchor = nil // any other key (a plain arrow, enter...) just drops it
	return nil, false
}

// copyToClipboard sets the system clipboard through the terminal (OSC 52),
// which works over ssh and needs no clipboard tool. Written straight to the
// terminal: a single small write, so it can't land inside a frame.
func (m *chatModel) copyToClipboard(text string) {
	if text == "" {
		return
	}
	seq := "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte(text)) + "\a"
	_, _ = clipboardOut.Write([]byte(seq))
	m.state.Notice = "copied"
	m.dirty = true
}

// clipboardOut is where OSC 52 goes: the terminal (a buffer in tests).
var clipboardOut io.Writer = os.Stdout

// drawInput draws the input box with the selection and paste chips
// highlighted, wrapped
// exactly as the textarea wraps it and scrolled to keep the cursor in view.
func (m *chatModel) drawInput() string {
	st := m.st
	ss, se, _ := m.selection()
	cur := m.cursorPos()
	selStyle := lipgloss.NewStyle().Reverse(true)
	if !st.T.Host {
		selStyle = lipgloss.NewStyle().Background(lipgloss.Color(st.T.Border)).Foreground(lipgloss.Color(st.T.Text))
	}
	in := func(p taPos) bool { return !p.before(ss) && p.before(se) }
	chipStyle := st.Primary.Bold(true)
	if !st.T.Host {
		chipStyle = chipStyle.Background(lipgloss.Color(st.T.Panel))
	} else {
		chipStyle = chipStyle.Underline(true)
	}

	w := m.ta.Width()
	var rows []string
	curRow := 0
	for r, line := range m.draftLines() {
		chips := m.chipsIn(string(line))
		inChip := func(col int) bool {
			for _, c := range chips {
				if col >= c.start && col < c.end {
					return true
				}
			}
			return false
		}
		start := 0
		for _, seg := range wrapRunes(line, w) {
			var b strings.Builder
			prompt := "  "
			if len(rows) == 0 {
				prompt = "❯ "
			}
			b.WriteString(st.Primary.Bold(true).Render(prompt))
			for i, ch := range seg {
				p := taPos{r, start + i}
				switch {
				case p == cur:
					curRow = len(rows)
					b.WriteString(st.filled(string(ch), st.T.Accent))
				case in(p):
					b.WriteString(selStyle.Render(string(ch)))
				case inChip(p.col):
					b.WriteString(chipStyle.Render(string(ch)))
				default:
					b.WriteString(st.Text.Render(string(ch)))
				}
			}
			// The last row ends in a pad space past the text (col len(line)),
			// which is where an end-of-line cursor is drawn.
			start += len(seg)
			out := b.String()
			rows = append(rows, out+strings.Repeat(" ", max(0, w+2-lipgloss.Width(out))))
		}
	}
	h := m.ta.Height()
	top := max(0, min(curRow-h+1, len(rows)-h))
	rows = rows[top:]
	for len(rows) < h {
		rows = append(rows, strings.Repeat(" ", w+2))
	}
	return strings.Join(rows[:h], "\n")
}

// wrapRunes soft-wraps a line the way the textarea does (bubbles' wrap): by
// word, each wrapped row keeping its trailing spaces, and the last row
// getting one extra space for the cursor to sit on.
func wrapRunes(runes []rune, width int) [][]rune {
	var (
		lines  = [][]rune{{}}
		word   []rune
		row    int
		spaces int
	)
	sw := func(r []rune) int { return lipgloss.Width(string(r)) }
	pad := func(n int) []rune { return []rune(strings.Repeat(" ", n)) }
	for _, r := range runes {
		if unicode.IsSpace(r) {
			spaces++
		} else {
			word = append(word, r)
		}
		if spaces > 0 {
			if sw(lines[row])+sw(word)+spaces > width {
				row++
				lines = append(lines, []rune{})
			}
			lines[row] = append(append(lines[row], word...), pad(spaces)...)
			spaces, word = 0, nil
		} else if last := sw(word[len(word)-1:]); sw(word)+last > width {
			if len(lines[row]) > 0 {
				row++
				lines = append(lines, []rune{})
			}
			lines[row] = append(lines[row], word...)
			word = nil
		}
	}
	if sw(lines[row])+sw(word)+spaces >= width {
		lines = append(lines, append(append([]rune{}, word...), pad(spaces+1)...))
	} else {
		lines[row] = append(append(lines[row], word...), pad(spaces+1)...)
	}
	return lines
}

// copySelection puts the input box's selection (pasted text expanded) on the
// clipboard. It is ctrl+shift+c, like copying in the terminal itself.
func (m *chatModel) copySelection() {
	if m.hasSelection() {
		m.copyToClipboard(m.expandPastes(m.selectedText()))
	}
}

// isCtrlShiftC reports whether msg is ctrl+shift+c. Terminals mostly keep
// that key for their own copy; kitty with copy_or_noop passes it on when it
// has nothing selected, encoded as CSI 99;6u ('c' with ctrl+shift). Bubble
// Tea v1 doesn't decode that form and hands it over as raw bytes, in an
// unexported type, so it is matched by shape here.
func isCtrlShiftC(msg tea.Msg) bool {
	v := reflect.ValueOf(msg)
	if !v.IsValid() || v.Kind() != reflect.Slice || v.Type().Elem().Kind() != reflect.Uint8 || v.Type().Name() != "unknownCSISequenceMsg" {
		return false
	}
	switch string(v.Bytes()) {
	case "\x1b[99;6u", "\x1b[67;6u": // 'c', or 'C' if the shifted key is reported
		return true
	}
	return false
}
