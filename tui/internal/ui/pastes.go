package ui

import (
	"fmt"
	"strings"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
)

// Big pastes are collapsed in the input box: a multi-line paste of
// pasteCollapseLines or more shows as one highlighted chip such as
// "[pasted #1: 10 lines]", which backspace/delete remove in one go and the
// arrows step over. The text itself is kept in m.pastes and put back in place
// of the chip when the message is sent (or the selection copied).

const pasteCollapseLines = 5

func pasteToken(n, lines int) string { return fmt.Sprintf("[pasted #%d: %d lines]", n, lines) }

// pasteSpan is one paste chip in a line of the draft, as rune columns [start, end).
type pasteSpan struct{ start, end int }

// chipsIn finds the paste chips in one line of the draft.
func (m *chatModel) chipsIn(line string) []pasteSpan {
	var out []pasteSpan
	for tok := range m.pastes {
		from := 0
		for {
			i := strings.Index(line[from:], tok)
			if i < 0 {
				break
			}
			b := from + i
			s := utf8.RuneCountInString(line[:b])
			out = append(out, pasteSpan{s, s + utf8.RuneCountInString(tok)})
			from = b + len(tok)
		}
	}
	return out
}

// chipAround returns the chip on the cursor's line that cover(start, end)
// accepts, if any.
func (m *chatModel) chipAround(cover func(c pasteSpan, col int) bool) (pasteSpan, bool) {
	cur := m.cursorPos()
	lines := strings.Split(m.ta.Value(), "\n")
	for _, c := range m.chipsIn(lines[cur.row]) {
		if cover(c, cur.col) {
			return c, true
		}
	}
	return pasteSpan{}, false
}

// pasteKey handles k if it is a big paste or an edit/move that should treat
// a chip as one unit, reporting whether it consumed k.
func (m *chatModel) pasteKey(k tea.KeyMsg) (tea.Cmd, bool) {
	if k.Paste {
		text := strings.ReplaceAll(strings.ReplaceAll(string(k.Runes), "\r\n", "\n"), "\r", "\n")
		lines := strings.Count(strings.TrimRight(text, "\n"), "\n") + 1
		if lines < pasteCollapseLines {
			return nil, false
		}
		if m.pastes == nil {
			m.pastes = map[string]string{}
		}
		tok := pasteToken(m.nextPasteID(), lines)
		m.pastes[tok] = text
		m.ta.InsertString(tok)
		return nil, true
	}
	if len(m.pastes) == 0 {
		return nil, false
	}
	row := m.cursorPos().row
	switch k.String() {
	case "backspace", "ctrl+h", "ctrl+w", "alt+backspace": // incl. word-delete (kitty ctrl+backspace sends ctrl+w)
		if c, ok := m.chipAround(func(c pasteSpan, col int) bool { return col > c.start && col <= c.end }); ok {
			m.deleteRange(taPos{row, c.start}, taPos{row, c.end})
			return nil, true
		}
	case "delete", "alt+delete":
		if c, ok := m.chipAround(func(c pasteSpan, col int) bool { return col >= c.start && col < c.end }); ok {
			m.deleteRange(taPos{row, c.start}, taPos{row, c.end})
			return nil, true
		}
	case "left":
		if c, ok := m.chipAround(func(c pasteSpan, col int) bool { return col > c.start && col <= c.end }); ok {
			m.moveCursorTo(taPos{row, c.start})
			return nil, true
		}
	case "right":
		if c, ok := m.chipAround(func(c pasteSpan, col int) bool { return col >= c.start && col < c.end }); ok {
			m.moveCursorTo(taPos{row, c.end})
			return nil, true
		}
	}
	return nil, false
}

// nextPasteID is the lowest chip number not in use in this draft.
func (m *chatModel) nextPasteID() int {
	m.prunePastes() // numbers of deleted chips are free again
	for n := 1; ; n++ {
		used := false
		for tok := range m.pastes {
			if strings.HasPrefix(tok, fmt.Sprintf("[pasted #%d:", n)) {
				used = true
				break
			}
		}
		if !used {
			return n
		}
	}
}

// prunePastes forgets pastes whose chip is no longer in the draft (deleted,
// edited into plain text, or sent).
func (m *chatModel) prunePastes() {
	v := m.ta.Value()
	for tok := range m.pastes {
		if !strings.Contains(v, tok) {
			delete(m.pastes, tok)
		}
	}
}

func (m *chatModel) hasChips() bool {
	m.prunePastes()
	return len(m.pastes) > 0
}

// expandPastes puts the pasted text back in place of each chip.
func (m *chatModel) expandPastes(s string) string {
	for tok, text := range m.pastes {
		s = strings.ReplaceAll(s, tok, text)
	}
	return s
}
