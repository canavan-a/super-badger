package ui

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// Palettes. "harbor" is the house look, taken from the superbadger.ans art
// (deep navy, dusty blues, one electric cyan accent); the rest are the app's
// themes (app/src/theme.tsx). Every theme paints its own background, so the
// TUI looks the same whatever the terminal's colors are.
type Theme struct {
	Name    string
	Bg      string // page
	Panel   string // raised surface (your messages, chips)
	Border  string
	Muted   string // dimmest readable text
	Soft    string // secondary text
	Text    string
	Accent  string // you / focus / primary
	Danger  string
	Success string
	CodeBg  string

	// Host marks the "terminal" theme: colors are the terminal's own palette
	// (ANSI numbers, "" for its default) and nothing paints a background, so
	// the terminal's background, transparency and color scheme show through.
	Host bool
}

// The terminal's own default text and page colors ("#rrggbb"), when it told us
// at startup (SetHostColors). The terminal theme derives its dim shades from
// them: palette color 8 ("bright black") is near-invisible in many schemes
// (base16 puts its comment color there, ~1.6:1 on the page).
var hostFG, hostBG string

// SetHostColors records the terminal's default foreground and background, as
// "#rrggbb"; anything else is ignored and the palette fallback stays.
func SetHostColors(fg, bg string) {
	if isHex(fg) && isHex(bg) {
		hostFG, hostBG = fg, bg
	}
}

func isHex(s string) bool {
	if len(s) != 7 || s[0] != '#' {
		return false
	}
	_, err := strconv.ParseUint(s[1:], 16, 32)
	return err == nil
}

// contrastRatio is the WCAG contrast ratio of two "#rrggbb" colors.
func contrastRatio(a, b string) float64 {
	lum := func(h string) float64 {
		r, g, bl := rgb(h)
		c := func(x int) float64 {
			f := float64(x) / 255
			if f <= 0.03928 {
				return f / 12.92
			}
			return math.Pow((f+0.055)/1.055, 2.4)
		}
		return 0.2126*c(r) + 0.7152*c(g) + 0.0722*c(bl)
	}
	x, y := lum(a), lum(b)
	return (max(x, y) + 0.05) / (min(x, y) + 0.05)
}

// towardContrast is the first blend from bg toward fg that reaches target
// contrast against bg (fg itself if none does).
func towardContrast(bg, fg string, target float64) string {
	for t := 0.0; t <= 1; t += 0.01 {
		if c := lerpHex(bg, fg, t); contrastRatio(bg, c) >= target {
			return c
		}
	}
	return fg
}

// hostTheme is the "terminal" theme. It is kept out of themes because
// everything there is hex and gets blended (the splash recoloring).
var hostTheme = Theme{
	Name:    "terminal",
	Border:  "8",
	Muted:   "8",
	Accent:  "6",
	Danger:  "1",
	Success: "2",
	Host:    true,
}

var themes = map[string]Theme{
	"harbor": {"harbor", "#101422", "#1a2140", "#3a4e80", "#7f94bf", "#9ab2dc", "#c4deff", "#aafffa", "#ff7a90", "#7ee6b0", "#0b0e1a", false},
	"dark":   {"dark", "#0d1117", "#161b22", "#30363d", "#8a929c", "#a6afb8", "#e6edf3", "#2f81f7", "#f85149", "#3fb950", "#161b22", false},
	"slate":  {"slate", "#1e2530", "#262e3b", "#3c4757", "#98a3b3", "#b8c2cf", "#dde3ea", "#5aa9e6", "#ef6a6a", "#6fcf97", "#232b37", false},
	"ember":  {"ember", "#050403", "#0c0908", "#3a2620", "#9d877d", "#b9a398", "#e8d9d0", "#e0703c", "#c93a3a", "#4f9e70", "#0c0908", false},
	"light":  {"light", "#ffffff", "#eef2f7", "#d0d7de", "#5c636b", "#464d56", "#1b1f24", "#0969da", "#cf222e", "#1a7f37", "#f6f8fa", false},
	"sepia":  {"sepia", "#f4ecd8", "#e8dcc0", "#d8c6a0", "#64563f", "#4e402c", "#3b2f1e", "#a0651b", "#a13c2c", "#4e7c3a", "#ece0c6", false},
}

type Styles struct {
	T       Theme
	Text    lipgloss.Style
	Muted   lipgloss.Style
	Soft    lipgloss.Style
	Primary lipgloss.Style // accent
	Danger  lipgloss.Style
	Success lipgloss.Style
	Bold    lipgloss.Style
	Border  lipgloss.Style
	Code    lipgloss.Style
	Sel     lipgloss.Style
}

func NewStyles(name string) Styles {
	t, ok := themes[name]
	if name == hostTheme.Name {
		t, ok = hostTheme, true
		if hostFG != "" {
			// Dim text and borders as blends of the terminal's own colors,
			// readable on its page (text color stays the terminal default).
			t.Muted = towardContrast(hostBG, hostFG, 4.5)
			t.Border = towardContrast(hostBG, hostFG, 3)
			// Thinking, tool names, status: between the dim shade and the text.
			t.Soft = towardContrast(hostBG, hostFG, 5.5)
		}
	}
	if !ok {
		t = themes["harbor"]
	}
	fg := func(c string) lipgloss.Style { return fgStyle(c) }
	if t.Host {
		return Styles{
			T:       t,
			Text:    lipgloss.NewStyle(),
			Muted:   fg(t.Muted),
			Soft:    fgStyle(t.Soft), // a derived shade, or the default color if the terminal didn't say (faint was too dim)
			Primary: fg(t.Accent),
			Danger:  fg(t.Danger),
			Success: fg(t.Success),
			Bold:    lipgloss.NewStyle().Bold(true),
			Border:  fg(t.Border),
			Code:    lipgloss.NewStyle(),
			Sel:     lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(t.Accent)),
		}
	}
	return Styles{
		T:       t,
		Text:    fg(t.Text),
		Muted:   fg(t.Muted),
		Soft:    fg(t.Soft),
		Primary: fg(t.Accent),
		Danger:  fg(t.Danger),
		Success: fg(t.Success),
		Bold:    lipgloss.NewStyle().Bold(true),
		Border:  fg(t.Border),
		Code:    lipgloss.NewStyle().Background(lipgloss.Color(t.CodeBg)).Foreground(lipgloss.Color(t.Text)),
		Sel:     lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(t.Accent)),
	}
}

func rgb(hex string) (int, int, int) {
	hex = strings.TrimPrefix(hex, "#")
	v, _ := strconv.ParseUint(hex, 16, 32)
	return int(v >> 16), int(v >> 8 & 0xff), int(v & 0xff)
}

func sgr(kind int, hex string) string {
	r, g, b := rgb(hex)
	return fmt.Sprintf("\x1b[%d;2;%d;%d;%dm", kind, r, g, b)
}

// Paint fills a w×h screen with the theme's background and default text
// color. Styled spans end in a reset, which would drop back to the terminal's
// own colors mid-line, so the base colors are re-applied after every reset.
func (s Styles) Paint(view string, w, h int) string {
	base := ""
	if !s.T.Host {
		base = sgr(48, s.T.Bg) + sgr(38, s.T.Text)
	}
	lines := strings.Split(view, "\n")
	if len(lines) > h {
		lines = lines[:h]
	}
	for len(lines) < h {
		lines = append(lines, "")
	}
	clip := lipgloss.NewStyle().MaxWidth(w)
	for i, l := range lines {
		l = clip.Render(l)
		if base != "" {
			l = strings.ReplaceAll(l, "\x1b[0m", "\x1b[0m"+base)
			l = strings.ReplaceAll(l, "\x1b[m", "\x1b[m"+base)
		}
		if pad := w - lipgloss.Width(l); pad > 0 {
			l += strings.Repeat(" ", pad)
		}
		lines[i] = base + l + "\x1b[0m"
	}
	return strings.Join(lines, "\n")
}

// fgStyle colors text, or leaves it the terminal's default for "".
func fgStyle(c string) lipgloss.Style {
	if c == "" {
		return lipgloss.NewStyle()
	}
	return lipgloss.NewStyle().Foreground(lipgloss.Color(c))
}

// chip is a filled label, e.g. the "you" / station-name tags. An empty fg
// (the terminal theme has no page color) falls back to black on the fill.
func chip(text, fg, bg string) string {
	if fg == "" {
		fg = "0"
	}
	return lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(fg)).Background(lipgloss.Color(bg)).Render(" " + text + " ")
}

// filled is text set on an accent fill, like a block cursor. The terminal
// theme has no page color to put on it, so it uses reverse video instead.
func (s Styles) filled(text, color string) string {
	if s.T.Host {
		return fgStyle(color).Reverse(true).Render(text)
	}
	return lipgloss.NewStyle().Foreground(lipgloss.Color(s.T.Bg)).Background(lipgloss.Color(color)).Render(text)
}

// box draws a rounded frame of total width w around content.
func box(content string, w int, color string) string {
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color(color)).
		Width(max(1, w-2)).
		Render(content)
}

// lerpHex blends two colors, t in [0,1].
func lerpHex(a, b string, t float64) string {
	ar, ag, ab := rgb(a)
	br, bg, bb := rgb(b)
	mix := func(x, y int) int { return int(float64(x) + (float64(y)-float64(x))*t) }
	return fmt.Sprintf("#%02x%02x%02x", mix(ar, br), mix(ag, bg), mix(ab, bb))
}
