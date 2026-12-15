package ui

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"

	"superbadger-tui/internal/api"
	"superbadger-tui/internal/chat"
	"superbadger-tui/internal/config"
	"superbadger-tui/internal/notify"
	"superbadger-tui/internal/ws"
)

var ansi = regexp.MustCompile(`\x1b\[[0-9;]*m`)

func TestPaintKeepsBackgroundAfterResets(t *testing.T) {
	s := NewStyles("harbor")
	out := s.Paint(s.Primary.Render("hi")+" plain\n"+s.Danger.Render("x"), 20, 3)
	lines := strings.Split(out, "\n")
	if len(lines) != 3 {
		t.Fatalf("want 3 lines, got %d", len(lines))
	}
	bg := sgr(48, s.T.Bg)
	for i, l := range lines {
		if lw := lipgloss.Width(l); lw != 20 {
			t.Errorf("line %d width %d, want 20", i, lw)
		}
		if !strings.HasPrefix(l, bg) {
			t.Errorf("line %d does not start with the page background", i)
		}
	}
	// The text after the first styled span must be re-painted, not left on
	// the terminal's own background.
	if !strings.Contains(lines[0], "\x1b[0m"+bg) {
		t.Error("background not restored after a reset")
	}
}

func testApp(w, h int) *App {
	cfg := config.Default()
	cfg.Splash = false
	a := New(&cfg)
	a.w, a.h = w, h
	return a
}

func TestFrameIsExactlyScreenSized(t *testing.T) {
	for _, sz := range [][2]int{{80, 24}, {100, 34}, {132, 43}, {40, 12}} {
		a := testApp(sz[0], sz[1])
		out := ansi.ReplaceAllString(a.View(), "")
		lines := strings.Split(out, "\n")
		if len(lines) != sz[1] {
			t.Errorf("%v: %d lines", sz, len(lines))
		}
		for i, l := range lines {
			if w := lipgloss.Width(l); w != sz[0] {
				t.Errorf("%v: line %d is %d wide: %q", sz, i, w, l)
			}
		}
		if !strings.HasPrefix(lines[0], "╭") || !strings.HasSuffix(lines[0], "╮") {
			t.Errorf("%v: top edge broken: %q", sz, lines[0])
		}
	}
}

func TestBatchedUserPartsShownAsSeparateMessages(t *testing.T) {
	m := newChat(api.New("http://127.0.0.1:1", ""), NewStyles("harbor"), api.Station{ID: 1, Name: "alpha", Reachable: true}, 0, 1)
	defer m.Close()
	m.resize(70, 30)
	for _, raw := range []string{
		`{"type":"msg","messageID":"u1","role":"user","done":true}`,
		`{"type":"part","messageID":"u1","partID":"p1","kind":"text","text":"first thing"}`,
		`{"type":"part","messageID":"u1","partID":"p2","kind":"text","text":"second thing"}`,
	} {
		e, _ := chat.ParseEvent([]byte(raw))
		m.state.Apply(e)
	}
	plain := ansi.ReplaceAllString(m.transcript(), "")
	if n := strings.Count(plain, "❯ you"); n != 2 {
		t.Fatalf("%d user blocks, want 2:\n%s", n, plain)
	}
	if strings.Contains(plain, "first thingsecond thing") {
		t.Fatalf("parts run together:\n%s", plain)
	}
}

func TestUserAndModelTurnsLookDifferent(t *testing.T) {
	st := NewStyles("harbor")
	m := newChat(api.New("http://127.0.0.1:1", ""), st, api.Station{ID: 1, Name: "alpha", Color: "#34C759", Reachable: true}, 0, 1)
	defer m.Close()
	m.resize(70, 30)
	m.state.AddLocalUserTurn("u1", "how do I reverse a string in go?\nkeep it short")
	for _, raw := range []string{
		`{"type":"msg","messageID":"a1","role":"assistant"}`,
		`{"type":"part","messageID":"a1","partID":"p1","kind":"text","text":"Convert to runes, then swap:\n` + "```go" + `\nr := []rune(s)\n` + "```" + `"}`,
		`{"type":"part","messageID":"a1","partID":"t1","kind":"tool","tool":"read","status":"completed","input":{"filePath":"main.go"},"output":"package main"}`,
	} {
		e, _ := chat.ParseEvent([]byte(raw))
		m.state.Apply(e)
	}
	raw := m.transcript()
	plain := ansi.ReplaceAllString(raw, "")
	t.Log("\n" + plain)

	you := strings.Index(plain, "❯ you")
	bot := strings.Index(plain, "◆ alpha")
	if you < 0 || bot < 0 {
		t.Fatalf("missing speaker labels:\n%s", plain)
	}
	// The user's block is a filled panel; the model's is not.
	if !strings.Contains(raw, bgTriple(st.T.Panel)) {
		t.Error("user block should carry the panel background")
	}
	for _, l := range strings.Split(raw, "\n") {
		if strings.Contains(ansi.ReplaceAllString(l, ""), "Convert to runes") && strings.Contains(l, bgTriple(st.T.Panel)) {
			t.Error("model text must not sit on the user panel")
		}
	}
	for i, l := range strings.Split(plain, "\n") {
		if w := lipgloss.Width(l); w > 70 {
			t.Errorf("line %d is %d wide (>70): %q", i, w, l)
		}
	}
}

// bgTriple is the "48;2;r;g;b" fragment lipgloss emits for a background, which
// it may fold into a longer combined sequence.
func bgTriple(hex string) string {
	r, g, b := rgb(hex)
	_, _ = g, b // termenv may round a channel by one, so match on red only
	return fmt.Sprintf("48;2;%d;", r)
}

func TestMain(m *testing.M) {
	// No TTY under `go test`, so force color output to assert on it.
	lipgloss.SetColorProfile(termenv.TrueColor)
	// And never let a test see the developer's real config: point the config
	// dir at a throwaway one for the whole run.
	dir, err := os.MkdirTemp("", "superbadger-ui-test-")
	if err != nil {
		panic(err)
	}
	os.Setenv("HOME", dir)
	os.Setenv("XDG_CONFIG_HOME", dir)
	draftsOn = false // per-test only: see TestDraftSurvivesReopening
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func TestFrameWithHintIsExactWidth(t *testing.T) {
	a := testApp(100, 30)
	for _, hint := range []string{"short", strings.Repeat("x ", 80)} {
		out := ansi.ReplaceAllString(a.frame("body", "", hint), "")
		for i, l := range strings.Split(out, "\n") {
			if w := lipgloss.Width(l); w != 100 {
				t.Errorf("hint %.8q: line %d is %d wide", hint, i, w)
			}
		}
	}
}

func TestArrowsRollStationsOnlyWhenInputEmpty(t *testing.T) {
	a := testApp(100, 30)
	a.stations = []api.Station{{ID: 1, Name: "a"}, {ID: 2, Name: "b"}, {ID: 3, Name: "c"}}
	a.chat = newChat(a.client, a.st, a.stations[0], 0, 3)
	defer func() { a.chat.Close() }()
	a.chat.resize(98, 26)

	press := func(s string) {
		var k tea.KeyMsg
		switch s {
		case "left":
			k = tea.KeyMsg{Type: tea.KeyLeft}
		case "right":
			k = tea.KeyMsg{Type: tea.KeyRight}
		}
		a.key(k)
	}
	press("left") // wraps 1 -> 3
	if a.chat.station.ID != 3 {
		t.Fatalf("left from first should wrap to last, got %d", a.chat.station.ID)
	}
	press("right") // 3 -> 1
	if a.chat.station.ID != 1 {
		t.Fatalf("right from last should wrap to first, got %d", a.chat.station.ID)
	}
	a.chat.ta.SetValue("draft")
	press("right")
	if a.chat.station.ID != 1 {
		t.Fatal("arrows must move the cursor, not the station, when there is text")
	}
}

func TestSplashHasNoNestedWindow(t *testing.T) {
	if splashH == 0 || splashW == 0 {
		t.Fatal("splash is empty")
	}
	plain := ansi.ReplaceAllString(strings.Join(splashRows, "\n"), "")
	for _, bad := range []string{"╭", "╮", "╰", "╯", "│", "● ● ●", "~ $"} {
		if strings.Contains(plain, bad) {
			t.Errorf("splash still contains %q", bad)
		}
	}
	if !strings.Contains(plain, "press any key to set sail") {
		t.Error("prompt line missing")
	}
	for i, l := range splashRows {
		if w := lipgloss.Width(l); w != splashW {
			t.Errorf("row %d is %d wide, want %d", i, w, splashW)
		}
	}
	t.Logf("splash is %dx%d", splashW, splashH)
}

func TestSplashShowsFirstEvenWithoutAReachableServer(t *testing.T) {
	cfg := config.Default() // splash on
	cfg.ServerURL = "http://127.0.0.1:1"
	a := New(&cfg)
	a.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	// The station load fails, which would normally drop us on Settings.
	a.Update(stationsMsg{err: fmt.Errorf("connection refused")})
	plain := ansi.ReplaceAllString(a.View(), "")
	if !strings.Contains(plain, "press any key to set sail") {
		t.Fatalf("splash not shown while server is down:\n%s", plain)
	}
	if strings.Contains(plain, "Settings") {
		t.Fatal("settings showed through the splash")
	}
	// Any key dismisses it. A failed connection shows the welcome page with
	// the error; it must not throw the user into Settings.
	a.splashUntil = time.Time{} // past the launch grace period
	a.Update(tea.KeyMsg{Type: tea.KeySpace})
	after := ansi.ReplaceAllString(a.View(), "")
	if !strings.Contains(after, "can't reach http://127.0.0.1:1") || strings.Contains(after, "── Connection") {
		t.Fatalf("expected the welcome page, got:\n%s", after)
	}
}

func TestSplashShowsForAFreshUnconfiguredInstall(t *testing.T) {
	// No config file at all: defaults, nothing configured.
	cfg, err := config.LoadFrom(t.TempDir() + "/none.json")
	if err != nil {
		t.Fatal(err)
	}
	a := New(cfg)
	a.Update(tea.WindowSizeMsg{Width: 90, Height: 24})
	if !strings.Contains(ansi.ReplaceAllString(a.View(), ""), "press any key to set sail") {
		t.Fatal("splash missing on a fresh install")
	}
}

func TestUnconfiguredServerShowsWelcomeAndNeverOpensSettings(t *testing.T) {
	cfg, _ := config.LoadFrom(t.TempDir() + "/none.json")
	if cfg.ServerURL != "" {
		t.Fatalf("there must be no default server, got %q", cfg.ServerURL)
	}
	cfg.Splash = false
	a := New(cfg)
	a.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	if a.loadStations() != nil {
		t.Fatal("must not try to connect when no server is configured")
	}
	view := ansi.ReplaceAllString(a.View(), "")
	if !strings.Contains(view, "No server is configured yet") || strings.Contains(view, "── Connection") {
		t.Fatalf("expected the welcome page:\n%s", view)
	}
	// g opens settings on request.
	a.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("g")})
	if !strings.Contains(ansi.ReplaceAllString(a.View(), ""), "── Connection") {
		t.Fatal("g should open settings")
	}
}

func TestSlashSettingsOpensSettings(t *testing.T) {
	a := testApp(100, 30)
	a.cfg.ServerURL = "http://127.0.0.1:1"
	a.stations = []api.Station{{ID: 1, Name: "a", Reachable: true}}
	a.chat = newChat(a.client, a.st, a.stations[0], 0, 1)
	defer a.chat.Close()
	a.chat.resize(98, 26)

	for _, tc := range []struct{ typed, want string }{
		{"/settings", "── Connection"},
		{"/SETTINGS", "── Connection"},
		{"/stations", "Stations"},
		{"/station", "settings"},
	} {
		a.sub, a.subName = nil, ""
		a.chat.ta.SetValue(tc.typed)
		cmd := a.key(tea.KeyMsg{Type: tea.KeyEnter})
		if cmd == nil {
			t.Fatalf("%s: no command produced", tc.typed)
		}
		a.Update(cmd())
		if !strings.Contains(ansi.ReplaceAllString(a.View(), ""), tc.want) {
			t.Errorf("%s did not open the expected screen (%q)", tc.typed, tc.want)
		}
		if len(a.chat.allQueued()) != 0 || a.chat.ta.Value() != "" {
			t.Errorf("%s must not be sent to the model and the box should clear", tc.typed)
		}
	}
	// An unknown slash-command is ordinary text and is queued for the model.
	a.sub, a.subName = nil, ""
	a.chat.ta.SetValue("/compact-please")
	a.key(tea.KeyMsg{Type: tea.KeyEnter})
	if len(a.chat.allQueued()) != 1 {
		t.Fatal("unknown /text should be sent as a normal message")
	}
}

func TestSplashKeepsTheGalleon(t *testing.T) {
	// The galleon is drawn in colored sextant cells; only page-colored ones are
	// background. A wrong "blank" test once cropped the whole picture away.
	pixels := 0
	for y := 0; y < splashGap; y++ {
		for _, c := range splashGrid[y] {
			if !c.blankish {
				pixels++
			}
		}
	}
	if pixels < 120 { // the 22x12-cell galleon fills ~150 of its cells
		t.Fatalf("only %d picture cells survived; the galleon is missing", pixels)
	}
	if splashH < 20 {
		t.Fatalf("splash is only %d rows tall; the picture was cropped", splashH)
	}
}

func plainRow(s string) string { return ansi.ReplaceAllString(s, "") }

func TestSplashCursorBlinks(t *testing.T) {
	last := len(splashGrid) - 1
	on := plainRow(splashFrameRows(0)[last])
	off := plainRow(splashFrameRows(blinkFrames)[last])
	if !strings.Contains(on, "set sail _") {
		t.Fatalf("cursor should show on frame 0: %q", on)
	}
	if strings.Contains(off, "_") || !strings.Contains(off, "set sail") {
		t.Fatalf("cursor should be hidden (text kept) half a period later: %q", off)
	}
	if lipgloss.Width(on) != lipgloss.Width(off) {
		t.Fatal("blinking must not change the row width")
	}
	if plainRow(splashFrameRows(2 * blinkFrames)[last]) != on {
		t.Fatal("cursor should come back after a full period")
	}
}

func TestSplashGlimmerSweepsOnlyTheWordmark(t *testing.T) {
	base := splashFrameRows(0)
	changedWord, changedEye, changedOther := false, false, false
	for n := 0; n < (splashW+glimmerGap)/glimmerStep; n++ {
		fr := splashFrameRows(n)
		for y, row := range fr {
			if plainRow(row) != plainRow(splashRows[y]) && y != len(fr)-1 {
				t.Fatalf("frame %d row %d: glimmer changed the glyphs, only colors may change", n, y)
			}
			if row == splashRows[y] {
				continue
			}
			switch {
			case splashWordRow(y) || y == len(fr)-1: // wordmark, or the blinking prompt
				changedWord = true
			case rowHasEye(splashGrid[y]):
				changedEye = true
			default:
				changedOther = true
			}
		}
	}
	if !changedWord {
		t.Fatal("no frame brightened any wordmark cell")
	}
	if !changedEye {
		t.Fatal("the badger's eye never glimmered")
	}
	if changedOther {
		t.Fatal("the badger's body and the margins must never glimmer")
	}
	// The band moves: consecutive frames during a sweep must differ.
	moved := 0
	for n := 0; n < splashW/glimmerStep; n++ {
		if strings.Join(splashFrameRows(n), "") != strings.Join(splashFrameRows(n+1), "") {
			moved++
		}
	}
	if moved < 10 {
		t.Fatalf("the glimmer barely moves: only %d of the sweep's frames differ", moved)
	}
	_ = base
}

func TestSplashGlimmerBrightensTowardWhite(t *testing.T) {
	if got := glimmerColor("100;100;100", 1); got == "100;100;100" {
		t.Fatal("full-strength glimmer left the color unchanged")
	}
	if got := glimmerColor("0;0;0", 0.5); got != "127;127;127" {
		t.Fatalf("unexpected blend %q", got)
	}
}

func TestSplashTicksAdvanceAndStopWhenDismissed(t *testing.T) {
	cfg := config.Default()
	a := New(&cfg)
	a.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	if _, cmd := a.Update(splashTickMsg{}); cmd == nil || a.splashN != 1 {
		t.Fatalf("tick should advance the frame and re-arm (n=%d)", a.splashN)
	}
	a.splashUntil = time.Time{}
	a.Update(tea.KeyMsg{Type: tea.KeySpace}) // dismiss
	if _, cmd := a.Update(splashTickMsg{}); cmd != nil {
		t.Fatal("ticking must stop once the splash is dismissed")
	}
}

func TestGalleonTrimIsFoundAndOnlyItGlints(t *testing.T) {
	// The galleon's gold trim is drawn in the art's accent cyan, which the
	// splash treats as the "eye": the one part the shine makes glint.
	eye, y0, y1 := 0, 99, -1
	for y, row := range splashGrid {
		if splashWordRow(y) {
			continue
		}
		for _, c := range row {
			if splashEye(c) {
				eye++
				y0, y1 = min(y0, y), max(y1, y)
			}
		}
	}
	if eye < 3 || eye > 120 { // the gold rails and stern band; far below the ~900 picture cells
		t.Fatalf("expected a small cluster of trim cells, found %d", eye)
	}
	if y0 < 0 || y1 >= splashGap {
		t.Fatalf("trim should be in the galleon rows (0-%d), got rows %d-%d", splashGap-1, y0, y1)
	}
	// Find a frame where the band is over the eye and check it is brighter,
	// while every non-eye cell in the same rows is byte-identical.
	bright := false
	for n := 0; n < (splashW+glimmerGap)/glimmerStep; n++ {
		fr := splashFrameRows(n)
		for y := y0; y <= y1; y++ {
			if fr[y] == splashRows[y] || splashWordRow(y) {
				continue
			}
			bright = true
			for x, c := range splashGrid[y] {
				if splashEye(c) {
					continue
				}
				if !strings.Contains(fr[y], c.esc+c.r) {
					t.Fatalf("frame %d: non-eye cell (%d,%d) was altered", n, x, y)
				}
			}
		}
	}
	if !bright {
		t.Fatal("the eye never brightened")
	}
}

func TestShineIsSubtle(t *testing.T) {
	// The brightest point is well short of white, and the band fades out
	// smoothly over its full width — no hot core, no flash.
	peak := shine(0, glimmerHalf)
	if peak <= 0.3 || peak > 0.85 {
		t.Fatalf("peak %.2f: should be a visible but gentle lift", peak)
	}
	if got := glimmerColor("58;78;128", peak); got == "255;255;255" {
		t.Fatal("the shimmer must never reach pure white")
	}
	prev := peak
	for d := 1.0; d < glimmerHalf; d++ {
		cur := shine(d, glimmerHalf)
		if cur >= prev {
			t.Fatalf("falloff should be monotonic: shine(%v)=%.2f after %.2f", d, cur, prev)
		}
		prev = cur
	}
	if shine(glimmerHalf+1, glimmerHalf) != 0 {
		t.Fatal("no light should reach past the band")
	}
}

func TestSplashIgnoresStrayKeysRightAfterLaunch(t *testing.T) {
	cfg := config.Default()
	a := New(&cfg)
	a.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	a.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")}) // e.g. a terminal reply
	if !a.splash {
		t.Fatal("a key in the first moments must not dismiss the splash")
	}
	// ...but quitting must always work, even during the grace period.
	if cmd := a.key(tea.KeyMsg{Type: tea.KeyCtrlC}); cmd == nil {
		t.Fatal("ctrl+c should quit during the grace period")
	}
	a.splash = true
	a.splashUntil = time.Now().Add(-time.Millisecond)
	a.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	if a.splash {
		t.Fatal("after the grace period any key should dismiss the splash")
	}
}

// ---- chat commands ----

func busyChat(t *testing.T) (*App, *chatModel) {
	t.Helper()
	a := testApp(100, 30)
	a.cfg.ServerURL = "http://127.0.0.1:1"
	a.client = api.New(a.cfg.ServerURL, "")
	a.stations = []api.Station{{ID: 1, Name: "a", Reachable: true}}
	a.chat = newChat(a.client, a.st, a.stations[0], 0, 1)
	t.Cleanup(a.chat.Close)
	a.chat.resize(98, 26)
	a.chat.state.Busy = true
	return a, a.chat
}

func TestEscAndCtrlCNeverCancelAReply(t *testing.T) {
	a, c := busyChat(t)
	if cmd := c.key(tea.KeyMsg{Type: tea.KeyEsc}); cmd != nil {
		t.Fatal("Esc must not start an abort")
	}
	if !c.state.Busy {
		t.Fatal("Esc must leave the reply running")
	}
	// ctrl+c quits the TUI (it does not abort the server-side reply).
	cmd := a.key(tea.KeyMsg{Type: tea.KeyCtrlC})
	if cmd == nil {
		t.Fatal("ctrl+c should quit")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatalf("ctrl+c should produce a quit, not an abort request; got %T", cmd())
	}
}

func TestStopCommandAbortsAndDropsQueuedMessages(t *testing.T) {
	a, c := busyChat(t)
	c.queue = []queued{{id: 1, text: "follow-up one"}, {id: 2, text: "follow-up two"}}
	c.ta.SetValue("/stop")
	cmd := a.key(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("/stop while busy should issue the abort")
	}
	if len(c.allQueued()) != 0 {
		t.Fatal("/stop should discard messages queued behind the cancelled reply")
	}
	if c.ta.Value() != "" {
		t.Fatal("the input should clear")
	}
	if c.state.Notice == "" {
		t.Fatal("the user should see that it's stopping")
	}
	// It must not have been sent to the model as a prompt.
	for _, q := range c.allQueued() {
		if q.text == "/stop" {
			t.Fatal("/stop was queued as a message")
		}
	}
}

func TestStopWhenIdleSaysSoAndDoesNothing(t *testing.T) {
	a, c := busyChat(t)
	c.state.Busy = false
	c.ta.SetValue("/stop")
	if cmd := a.key(tea.KeyMsg{Type: tea.KeyEnter}); cmd != nil {
		t.Fatal("nothing to stop, so no request should be made")
	}
	if !strings.Contains(c.state.Notice, "nothing to stop") {
		t.Fatalf("notice = %q", c.state.Notice)
	}
}

func TestShowTogglesThinking(t *testing.T) {
	a, c := busyChat(t)
	if !c.showThink {
		t.Fatal("thinking should be shown by default")
	}
	for i, want := range []bool{false, true, false} {
		c.ta.SetValue("/show")
		a.key(tea.KeyMsg{Type: tea.KeyEnter})
		if c.showThink != want {
			t.Fatalf("toggle %d: showThink=%v, want %v", i, c.showThink, want)
		}
		if len(c.allQueued()) != 0 {
			t.Fatal("/show must not be sent to the model")
		}
	}
	// Case-insensitive, like the other commands.
	c.ta.SetValue("/SHOW")
	a.key(tea.KeyMsg{Type: tea.KeyEnter})
	if !c.showThink {
		t.Fatal("/SHOW should toggle too")
	}
}

func TestSplashCommandReplaysTheTitleScreen(t *testing.T) {
	a, c := busyChat(t)
	c.state.Busy = false
	a.splash = false
	c.ta.SetValue("/splash")
	cmd := a.key(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("/splash should navigate")
	}
	_, next := a.Update(cmd())
	if !a.splash || next == nil {
		t.Fatal("the title screen should be showing again and animating")
	}
	if a.splashN != 0 {
		t.Fatal("it should restart from the first frame")
	}
	// Too small to fit: say so rather than showing a clipped picture.
	a.splash = false
	a.w, a.h = 50, 12
	if a.navigate("splash") != nil || a.splash {
		t.Fatal("a too-small terminal should not enter the splash")
	}
	if a.toast == "" {
		t.Fatal("and should explain why")
	}
}

// ---- themed title screen ----

func TestBurrowSplashIsTheOriginalArt(t *testing.T) {
	set := splashFor(themes["harbor"])
	for y := range splashRows {
		if set.rows[y] != splashRows[y] {
			t.Fatalf("harbor row %d was altered", y)
		}
	}
}

func TestEveryThemeRecolorsTheSplashWithoutChangingTheShape(t *testing.T) {
	harbor := splashFor(themes["harbor"])
	for name, th := range themes {
		set := splashFor(th)
		if len(set.rows) != len(harbor.rows) {
			t.Fatalf("%s: row count changed", name)
		}
		for y := range set.rows {
			if plainRow(set.rows[y]) != plainRow(harbor.rows[y]) {
				t.Fatalf("%s row %d: recoloring changed the glyphs", name, y)
			}
			if lipgloss.Width(set.rows[y]) != splashW && lipgloss.Width(set.rows[y]) != lipgloss.Width(harbor.rows[y]) {
				t.Fatalf("%s row %d changed width", name, y)
			}
		}
		if name != "harbor" && strings.Join(set.rows, "") == strings.Join(harbor.rows, "") {
			t.Errorf("%s: the splash still has the harbor colors", name)
		}
	}
}

func TestSplashPageAndAccentMapToTheTheme(t *testing.T) {
	for name, th := range themes {
		if name == "harbor" {
			continue
		}
		set := splashFor(th)
		tr := themeRamp(th)
		// The art's page color must become exactly the theme's page color.
		if got := remapColor(artRamp[0], tr, hexVec(th.Accent)); got.str() != tr[0].str() {
			t.Errorf("%s: page maps to %s, want %s", name, got.str(), tr[0].str())
		}
		// Cyan (the eye) must become the theme's accent.
		acc := remapColor(artAccent, tr, hexVec(th.Accent))
		if want := hexVec(th.Accent); absv(acc, want) > 2 {
			t.Errorf("%s: cyan maps to %s, want the accent %s", name, acc.str(), want.str())
		}
		// Light strokes must become the theme's text color.
		if got := remapColor(artRamp[4], tr, hexVec(th.Accent)); absv(got, hexVec(th.Text)) > 2 {
			t.Errorf("%s: strokes map to %s, want text %s", name, got.str(), hexVec(th.Text).str())
		}
		// The eye is still findable after recoloring.
		found := false
		for y := 0; y < splashGap && !found; y++ {
			for _, c := range set.grid[y] {
				if splashEye(c) {
					found = true
					break
				}
			}
		}
		if !found {
			t.Errorf("%s: the eye was lost", name)
		}
	}
}

func absv(a, b vec) float64 {
	return abs(a[0]-b[0]) + abs(a[1]-b[1]) + abs(a[2]-b[2])
}

func TestShadesKeepTheirOrderInsideATheme(t *testing.T) {
	// Darker art tones stay darker on a dark theme, and flip on a light one.
	dark, light := themeRamp(themes["slate"]), themeRamp(themes["light"])
	for i := 0; i+1 < len(artRamp); i++ {
		d0 := vlum(remapColor(artRamp[i], dark, hexVec(themes["slate"].Accent)))
		d1 := vlum(remapColor(artRamp[i+1], dark, hexVec(themes["slate"].Accent)))
		if d1 <= d0 {
			t.Errorf("slate: tone %d is not lighter than tone %d (%.0f vs %.0f)", i+1, i, d1, d0)
		}
		l0 := vlum(remapColor(artRamp[i], light, hexVec(themes["light"].Accent)))
		l1 := vlum(remapColor(artRamp[i+1], light, hexVec(themes["light"].Accent)))
		if l1 >= l0 {
			t.Errorf("light: tone %d should be darker than tone %d (%.0f vs %.0f)", i+1, i, l1, l0)
		}
	}
}

func TestSplashViewUsesTheChosenThemesBackground(t *testing.T) {
	cfg := config.Default()
	cfg.Theme = "ember"
	a := New(&cfg)
	a.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	view := a.View()
	if !strings.Contains(view, "48;2;5;4;3") { // ember page #050403
		t.Fatal("the title screen should be painted on the ember page color")
	}
	if strings.Contains(view, "48;2;16;20;34") {
		t.Fatal("the harbor navy leaked into the ember title screen")
	}
	// Switching theme changes it.
	cfg2 := config.Default()
	cfg2.Theme = "light"
	b := New(&cfg2)
	b.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	if !strings.Contains(b.View(), "48;2;255;255;255") {
		t.Fatal("the light theme's title screen should be on a white page")
	}
}

func TestGlimmerDarkensOnLightThemesAndBrightensOnDark(t *testing.T) {
	if splashFor(themes["light"]).to != "0;0;0" || splashFor(themes["sepia"]).to != "0;0;0" {
		t.Fatal("light themes should glimmer toward black")
	}
	if splashFor(themes["ember"]).to != "255;255;255" {
		t.Fatal("dark themes should glimmer toward white")
	}
	if got := glimmerColorTo("100;100;100", 0.5, "0;0;0"); got != "50;50;50" {
		t.Fatalf("toward black: %s", got)
	}
	// Animation still runs on a themed set and only changes colors.
	set := splashFor(themes["light"])
	changed := false
	for n := 0; n < 30; n++ {
		fr := set.frame(n)
		for y := range fr {
			if y != len(fr)-1 && plainRow(fr[y]) != plainRow(set.rows[y]) {
				t.Fatalf("frame %d row %d: glyphs changed", n, y)
			}
			if fr[y] != set.rows[y] {
				changed = true
			}
		}
	}
	if !changed {
		t.Fatal("the themed splash never animates")
	}
}

// ---- /help ----

func TestHelpShowsTheCommandsAndAnyKeyClosesIt(t *testing.T) {
	a, c := busyChat(t)
	c.state.Busy = false
	c.ta.SetValue("/help")
	if cmd := a.key(tea.KeyMsg{Type: tea.KeyEnter}); cmd != nil {
		t.Fatal("/help is purely local; it should not produce a command")
	}
	if !c.help || len(c.allQueued()) != 0 || c.ta.Value() != "" {
		t.Fatalf("help=%v queued=%d input=%q", c.help, len(c.allQueued()), c.ta.Value())
	}
	view := plainRow(c.View())
	for _, cmd := range []string{"/help", "/stop", "/kill", "/show", "/reset", "/compact", "/settings", "/stations", "/station", "/splash", "/quit"} {
		if !strings.Contains(view, cmd) {
			t.Errorf("help is missing %s:\n%s", cmd, view)
		}
	}
	if !strings.Contains(view, "any key to close") {
		t.Error("help should say how to close it")
	}
	// Any key closes it and is not typed into the box.
	a.key(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	if c.help || c.ta.Value() != "" {
		t.Fatalf("help=%v input=%q after a key", c.help, c.ta.Value())
	}
	if strings.Contains(plainRow(c.View()), "any key to close") {
		t.Fatal("help should be gone")
	}
}

func TestHelpKeyDoesNotTriggerShortcutsBehindIt(t *testing.T) {
	a, c := busyChat(t)
	c.state.Busy = false
	c.help = true
	before := a.sub
	a.key(tea.KeyMsg{Type: tea.KeyCtrlS}) // would open the picker if help weren't modal
	if a.sub != before || c.help {
		t.Fatal("the key should only close help")
	}
}

func TestHelpListsEveryCommand(t *testing.T) {
	listed := map[string]bool{}
	for _, h := range commandHelp {
		listed[h.cmd] = true
	}
	local := []string{"/help", "/stop", "/kill", "/show", "/reset", "/compact"}
	// Every command that exists must be documented...
	for cmd := range slashCommands {
		if cmd == "/exit" {
			continue // alias, documented under /quit
		}
		if !listed[cmd] {
			t.Errorf("%s exists but is missing from /help", cmd)
		}
	}
	for _, cmd := range local {
		if !listed[cmd] {
			t.Errorf("%s exists but is missing from /help", cmd)
		}
	}
	// ...and everything documented must exist.
	_, c := busyChat(t)
	for _, h := range commandHelp {
		if _, nav := slashCommands[h.cmd]; nav {
			continue
		}
		c.state.Busy = false
		if _, ok := c.localCommand(h.cmd); !ok {
			t.Errorf("/help lists %s but it isn't a command", h.cmd)
		}
		c.help = false
	}
}

func TestTheSuiteCannotTouchTheRealConfig(t *testing.T) {
	p, err := config.DefaultPath()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(p, os.TempDir()) {
		t.Fatalf("the default config path %q is outside the temp dir: tests could overwrite a real config", p)
	}
	// Exercise the two places the app saves (opening a station, and
	// switching station), then make sure nothing was written anywhere.
	a := testApp(100, 30)
	a.stations = []api.Station{{ID: 1, Name: "a"}, {ID: 2, Name: "b"}}
	a.openStation(1)
	defer func() { a.chat.Close() }()
	a.swap(1)
	if _, err := os.Stat(p); err == nil {
		t.Fatalf("a test wrote %s", p)
	}
}

// ---- /command ghost text and Tab completion ----

func typed(c *chatModel, s string) {
	c.ta.SetValue(s) // leaves the cursor at the end, like typing
}

func TestGhostShowsTheRestOfACommand(t *testing.T) {
	_, c := busyChat(t)
	for in, want := range map[string]string{
		"/":         "help",  // first command
		"/s":        "top",   // /stop is listed before /settings
		"/st":       "op",    // still /stop first
		"/set":      "tings", //
		"/stations": "",      // complete, and nothing longer
		"/station":  "s",     // /stations is longer
		"/STO":      "p",     // case-insensitive, completes in lowercase
		"/zzz":      "",      // no such command
		"hello":     "",      // not a command
		"":          "",      //
		"/stop now": "",      // already has an argument
		"/quit":     "",      //
		"/e":        "xit",   // the alias completes too
	} {
		typed(c, in)
		if got := c.ghost(); got != want {
			t.Errorf("ghost(%q) = %q, want %q", in, got, want)
		}
	}
	// Not while the cursor is somewhere in the middle of the text.
	typed(c, "/st")
	c.ta.SetCursor(1)
	if c.ghost() != "" {
		t.Error("no ghost when the cursor is not at the end")
	}
	// Not on a multi-line message that happens to start with a slash.
	typed(c, "/st\nmore")
	if c.ghost() != "" {
		t.Error("no ghost on a multi-line input")
	}
}

func TestTabAcceptsTheGhost(t *testing.T) {
	a, c := busyChat(t)
	c.state.Busy = false
	typed(c, "/se")
	a.key(tea.KeyMsg{Type: tea.KeyTab})
	if c.ta.Value() != "/settings" {
		t.Fatalf("tab gave %q", c.ta.Value())
	}
	if c.ghost() != "" {
		t.Fatal("nothing left to suggest after completing")
	}
	// The completed command then runs like any other.
	if cmd := a.key(tea.KeyMsg{Type: tea.KeyEnter}); cmd == nil {
		t.Fatal("enter on the completed /settings should navigate")
	}
}

func TestTabCyclesThroughMatchesAndWraps(t *testing.T) {
	a, c := busyChat(t)
	c.state.Busy = false
	typed(c, "/st")
	var seq []string
	for i := 0; i < 5; i++ {
		a.key(tea.KeyMsg{Type: tea.KeyTab})
		seq = append(seq, c.ta.Value())
	}
	want := []string{"/stop", "/stations", "/station", "/stop", "/stations"}
	if strings.Join(seq, ",") != strings.Join(want, ",") {
		t.Fatalf("tab sequence %v, want %v", seq, want)
	}
}

func TestTypingAnythingEndsACompletionRun(t *testing.T) {
	a, c := busyChat(t)
	c.state.Busy = false
	typed(c, "/s")
	a.key(tea.KeyMsg{Type: tea.KeyTab}) // -> /stop
	a.key(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	if c.tabBase != "" {
		t.Fatal("a normal key should reset the cycle")
	}
	// A fresh Tab now completes from what is actually in the box.
	typed(c, "/se")
	a.key(tea.KeyMsg{Type: tea.KeyTab})
	if c.ta.Value() != "/settings" {
		t.Fatalf("got %q", c.ta.Value())
	}
}

func TestTabDoesNothingOutsideACommand(t *testing.T) {
	a, c := busyChat(t)
	c.state.Busy = false
	for _, in := range []string{"", "hello there", "/nosuchcommand", "/stop now"} {
		typed(c, in)
		if cmd := a.key(tea.KeyMsg{Type: tea.KeyTab}); cmd != nil {
			t.Errorf("tab on %q produced a command", in)
		}
		if c.ta.Value() != in {
			t.Errorf("tab changed %q into %q", in, c.ta.Value())
		}
	}
}

func TestGhostIsDrawnInTheInputBoxAndIsStyledDim(t *testing.T) {
	_, c := busyChat(t)
	c.state.Busy = false
	typed(c, "/st")
	raw := c.bottom()
	if !strings.Contains(plainRow(raw), "❯ /stop") {
		t.Fatalf("the ghost should complete the text in the box:\n%s", plainRow(raw))
	}
	// The typed part and the suggestion must not look the same: the typed
	// text is in the normal text color, the ghost after the cursor is muted.
	if !strings.Contains(raw, c.st.Text.Render("/st")) {
		t.Error("the typed text should be in the normal text color")
	}
	if !strings.Contains(raw, c.st.Muted.Render("p")) {
		t.Error("the suggestion should be drawn in the muted color")
	}
	// Width is stable, so the box border does not jump as suggestions appear.
	typed(c, "/zzz")
	if lipgloss.Width(strings.Split(c.bottom(), "\n")[0]) != lipgloss.Width(strings.Split(raw, "\n")[0]) {
		t.Fatal("the input box changed width when a suggestion appeared")
	}
	for _, l := range strings.Split(plainRow(raw), "\n") {
		if w := lipgloss.Width(l); w > c.w {
			t.Fatalf("a line is %d wide (> %d): %q", w, c.w, l)
		}
	}
}

func TestCompactCommand(t *testing.T) {
	a, c := busyChat(t)
	c.state.Busy = false
	c.ta.SetValue("/compact")
	cmd := a.key(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("/compact should start the compaction")
	}
	if !c.compacting {
		t.Fatal("the top bar should show it is compacting")
	}
	if len(c.allQueued()) != 0 || c.ta.Value() != "" {
		t.Fatal("/compact must not be sent to the model, and the box should clear")
	}

	// Refuses mid-reply, with a pointer to /stop, and does nothing.
	c.compacting = false
	c.state.Busy = true
	c.ta.SetValue("/compact")
	if cmd := a.key(tea.KeyMsg{Type: tea.KeyEnter}); cmd != nil {
		t.Fatal("must not compact while a reply is running")
	}
	if !strings.Contains(c.state.Notice, "/stop") || c.compacting {
		t.Fatalf("notice %q, compacting=%v", c.state.Notice, c.compacting)
	}

	// Tab completes it: /co -> /compact.
	c.state.Busy = false
	typed(c, "/co")
	a.key(tea.KeyMsg{Type: tea.KeyTab})
	if c.ta.Value() != "/compact" {
		t.Fatalf("tab gave %q", c.ta.Value())
	}
}

// ---- compaction feedback ----

func TestCompactingIsAlwaysVisible(t *testing.T) {
	a, c := busyChat(t)
	c.state.Busy = false
	// The station has no top-bar buttons enabled: the old indicator lived on
	// the compact button, so nothing at all was shown.
	if len(c.station.TopBarActions) != 0 {
		t.Fatal("test setup: expected no top-bar actions")
	}
	c.ta.SetValue("/compact")
	if cmd := a.key(tea.KeyMsg{Type: tea.KeyEnter}); cmd == nil {
		t.Fatal("/compact should start")
	}
	if !strings.Contains(plainRow(c.topBar()), "compacting") {
		t.Fatalf("the top bar should say it is compacting:\n%s", plainRow(c.topBar()))
	}
	if !strings.Contains(plainRow(c.transcript()), "compacting") {
		t.Fatalf("the transcript should show a compacting line:\n%s", plainRow(c.transcript()))
	}
	// Events arriving mid-compaction clear notices; the indicator must not go with them.
	e, _ := chat.ParseEvent([]byte(`{"type":"part","messageID":"m","partID":"p","kind":"text","text":"x"}`))
	c.pending = append(c.pending, e)
	c.flush()
	if !c.compacting || !strings.Contains(plainRow(c.transcript()), "compacting") {
		t.Fatal("the compacting indicator vanished when an event arrived")
	}
}

func TestCompactingKeepsRedrawingSoItAnimates(t *testing.T) {
	_, c := busyChat(t)
	c.state.Busy = false
	c.compacting = true
	c.dirty = false
	c.Update(flushMsg{c.gen})
	if !c.dirty {
		t.Fatal("the transcript should be redrawn each tick while compacting")
	}
	c.compacting, c.dirty = false, false
	c.Update(flushMsg{c.gen})
	if c.dirty {
		t.Fatal("no needless redraws when idle")
	}
}

func TestCompactingEndsOnSuccessAndOnError(t *testing.T) {
	_, c := busyChat(t)
	c.state.Busy = false
	for name, msg := range map[string]tea.Msg{
		"done":  chatNoticeMsg{c.gen, "Conversation compacted"},
		"error": chatErrMsg{c.gen, fmt.Errorf("boom")},
	} {
		c.compacting = true
		c.Update(msg)
		if c.compacting {
			t.Errorf("%s: still shows compacting", name)
		}
		if strings.Contains(plainRow(c.transcript()), "summarizing older") {
			t.Errorf("%s: the compacting line should be gone", name)
		}
	}
	if !strings.Contains(c.state.Notice, "compacted") && c.localErr == "" {
		t.Error("the user should be told how it ended")
	}
}

func TestCompactWhileCompactingDoesNotStartASecond(t *testing.T) {
	a, c := busyChat(t)
	c.state.Busy = false
	c.compacting = true
	c.ta.SetValue("/compact")
	if cmd := a.key(tea.KeyMsg{Type: tea.KeyEnter}); cmd != nil {
		t.Fatal("a second compaction must not be started")
	}
	if !strings.Contains(c.state.Notice, "already") {
		t.Fatalf("notice %q", c.state.Notice)
	}
	// Same for the alt+c button path.
	c.station.TopBarActions = []string{"compact"}
	if cmd := c.runAction("compact"); cmd != nil {
		t.Fatal("runAction must not start a second compaction either")
	}
}

func TestStepLineShowsTheSameNumberAsTheTopBar(t *testing.T) {
	_, c := busyChat(t)
	c.state.Busy = false
	// The top bar's ctx and the step line both read the step's tokens.ctx.
	c.station.TopBarActions = []string{"tokens"}
	tokens := `{"input":1000,"output":2000,"reasoning":7500,"cacheRead":69000,"cacheWrite":600,"ctx":72600}`
	for _, raw := range []string{
		`{"type":"part","messageID":"m","partID":"m/step","kind":"step","tokens":` + tokens + `}`,
		`{"type":"usage","tokens":` + tokens + `,"cost":0.5,"contextLimit":128000}`,
	} {
		e, _ := chat.ParseEvent([]byte(raw))
		c.pending = append(c.pending, e)
	}
	c.flush()
	top, step := plainRow(c.topBar()), plainRow(c.transcript())
	if !strings.Contains(top, "ctx 72.6k/128.0k") {
		t.Fatalf("top bar should show ctx 72.6k/128.0k:\n%s", top)
	}
	if !strings.Contains(step, "72.6k context") || !strings.Contains(step, "7.5k thinking") {
		t.Fatalf("the step line should show the same 72.6k plus the 7.5k thinking:\n%s", step)
	}
}

func TestUsageEventsUpdateTheGaugeLive(t *testing.T) {
	_, c := busyChat(t)
	c.station.TopBarActions = []string{"tokens"}
	// The REST snapshot on open.
	c.Update(usageMsg{c.gen, api.TokenUsage{Tokens: &api.Tokens{Ctx: 7100}, ContextLimit: 12000}})
	if top := plainRow(c.topBar()); !strings.Contains(top, "ctx 7.1k/12.0k") {
		t.Fatalf("REST usage not shown:\n%s", top)
	}
	// A live event without contextLimit keeps the known limit.
	e, _ := chat.ParseEvent([]byte(`{"type":"usage","tokens":{"ctx":9500},"cost":0.1}`))
	c.pending = append(c.pending, e)
	c.flush()
	if top := plainRow(c.topBar()); !strings.Contains(top, "ctx 9.5k/12.0k") {
		t.Fatalf("live usage not shown:\n%s", top)
	}
	// A compaction makes the old figure stale: the gauge hides until the
	// next step reports.
	e, _ = chat.ParseEvent([]byte(`{"type":"compaction","phase":"ended","reason":"auto"}`))
	c.pending = append(c.pending, e)
	c.flush()
	if top := plainRow(c.topBar()); strings.Contains(top, "ctx ") {
		t.Fatalf("stale ctx after compaction:\n%s", top)
	}
}

func TestServerCompactionShowsTheCompactingLine(t *testing.T) {
	_, c := busyChat(t)
	c.state.Busy = false
	e, _ := chat.ParseEvent([]byte(`{"type":"compaction","phase":"started","reason":"auto"}`))
	c.pending = append(c.pending, e)
	c.flush()
	if !c.isCompacting() || !strings.Contains(plainRow(c.transcript()), "summarizing older") {
		t.Fatal("a server-reported compaction should show the compacting line")
	}
	e, _ = chat.ParseEvent([]byte(`{"type":"compaction","phase":"ended","reason":"auto"}`))
	c.pending = append(c.pending, e)
	c.flush()
	if c.isCompacting() || strings.Contains(plainRow(c.transcript()), "summarizing older") {
		t.Fatal("the compacting line should go when it ends")
	}
	// History's compaction marker renders as one dim line, not a message.
	c.state.Seed([]json.RawMessage{
		json.RawMessage(`{"type":"msg","messageID":"c1","role":"assistant","done":true}`),
		json.RawMessage(`{"type":"part","messageID":"c1","partID":"c1/compaction","kind":"compaction","status":"completed","reason":"auto"}`),
	})
	tr := plainRow(c.transcript())
	if !strings.Contains(tr, "◆ Conversation compacted") || strings.Contains(tr, "◆ "+c.station.Name) {
		t.Fatalf("compaction marker:\n%s", tr)
	}
}

func TestResyncFrameRebuildsFromHistory(t *testing.T) {
	_, c := busyChat(t)
	// The page loaded on open, then a turn the gap will make stale.
	c.Update(historyMsg{gen: c.gen, seq: c.histSeq, page: api.HistoryPage{Events: []json.RawMessage{
		json.RawMessage(`{"type":"msg","messageID":"u0","role":"user","done":true}`),
	}}})
	c.state.AddLocalUserTurn("stale", "from before the gap")
	c.state.PendingPermission = &chat.PendingPermission{ID: "r1", Permission: "bash"}
	cmd := c.Update(wsMsg{c.gen, ws.Msg{Frame: json.RawMessage(`{"type":"resync"}`)}})
	if cmd == nil {
		t.Fatal("resync should fetch history and status")
	}
	if len(c.pending) != 0 {
		t.Fatal("resync is a control frame, not a transcript event")
	}
	// The fetch's result replaces the transcript but keeps prompts.
	c.Update(historyMsg{gen: c.gen, seq: c.histSeq, rebuild: true, page: api.HistoryPage{Events: []json.RawMessage{
		json.RawMessage(`{"type":"msg","messageID":"u9","role":"user","done":true}`),
		json.RawMessage(`{"type":"part","messageID":"u9","partID":"u9/text/0","kind":"text","text":"fresh"}`),
	}}})
	if c.state.Turn("stale") != nil || c.state.Turn("u9") == nil {
		t.Fatalf("transcript not rebuilt: %d turns", len(c.state.Turns))
	}
	if c.state.PendingPermission == nil {
		t.Fatal("a pending permission must survive the rebuild")
	}
	c.Update(runStatusMsg{c.gen, "idle"})
	if c.state.Busy {
		t.Fatal("re-fetched status should drive busy")
	}
}

func TestMultiQuestionAnswersAreSentTogether(t *testing.T) {
	_, c := busyChat(t)
	e, _ := chat.ParseEvent([]byte(`{"type":"question.asked","id":"q1","questions":[
		{"key":"lang","question":"Language?","header":"Lang","options":[{"label":"Go","value":"go"},{"label":"Rust","value":"rust"}]},
		{"key":"why","question":"Why?","header":"Why","options":[{"label":"speed"}]}]}`))
	c.state.Apply(e)
	q := c.state.PendingQuestion
	c.answerQuestion(q, []string{"Go"})
	if c.state.PendingQuestion == nil || q.Key != "why" || q.Index() != 1 {
		t.Fatalf("should move on to the second question: %+v", q)
	}
	if !strings.Contains(plainRow(c.bottom()), "(2/2)") {
		t.Fatalf("progress not shown:\n%s", plainRow(c.bottom()))
	}
	c.answerQuestion(q, []string{"speed"})
	if c.state.PendingQuestion != nil {
		t.Fatal("answering the last question should close the prompt")
	}
}

// ---- word jumps and line jumps in the message box ----

func cursor(c *chatModel) int { return c.ta.LineInfo().CharOffset }

func atStartOf(c *chatModel, text string, col int) {
	c.ta.SetValue(text)
	c.ta.SetCursor(col)
}

func TestWordJumpKeysMoveByWord(t *testing.T) {
	const text = "hello brave new world"
	for _, tc := range []struct {
		name string
		key  tea.KeyMsg
		from int
		want int
	}{
		// forward: from the start of "brave" to just after it
		{"ctrl+right", tea.KeyMsg{Type: tea.KeyCtrlRight}, 6, 11},
		{"alt+right", tea.KeyMsg{Type: tea.KeyRight, Alt: true}, 6, 11},
		{"alt+f", tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("f"), Alt: true}, 6, 11},
		// backward: from the start of "brave" to the start of "hello"
		{"ctrl+left", tea.KeyMsg{Type: tea.KeyCtrlLeft}, 6, 0},
		{"alt+left", tea.KeyMsg{Type: tea.KeyLeft, Alt: true}, 6, 0},
		{"alt+b", tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("b"), Alt: true}, 6, 0},
		// from mid-word, jump to the end / start of that word
		{"ctrl+right mid-word", tea.KeyMsg{Type: tea.KeyCtrlRight}, 8, 11},
		{"ctrl+left mid-word", tea.KeyMsg{Type: tea.KeyCtrlLeft}, 8, 6},
		// and across the end / start of the text
		{"ctrl+right at end", tea.KeyMsg{Type: tea.KeyCtrlRight}, len(text), len(text)},
		{"ctrl+left at start", tea.KeyMsg{Type: tea.KeyCtrlLeft}, 0, 0},
	} {
		a, c := busyChat(t)
		c.state.Busy = false
		atStartOf(c, text, tc.from)
		a.key(tc.key)
		if got := cursor(c); got != tc.want {
			t.Errorf("%s from %d: cursor at %d, want %d", tc.name, tc.from, got, tc.want)
		}
		if c.ta.Value() != text {
			t.Errorf("%s changed the text: %q", tc.name, c.ta.Value())
		}
		if a.sub != nil || c.menu {
			t.Errorf("%s triggered a shortcut instead of moving the cursor", tc.name)
		}
	}
}

func TestCtrlLeftRightDoNotRollStationsWhenThereIsText(t *testing.T) {
	// Plain ←/→ roll stations only on an empty box; ctrl+←/→ must never do so.
	a, c := busyChat(t)
	c.state.Busy = false
	a.stations = []api.Station{{ID: 1, Name: "a"}, {ID: 2, Name: "b"}}
	c.station = a.stations[0]
	c.ta.SetValue("")
	a.key(tea.KeyMsg{Type: tea.KeyCtrlRight})
	if a.chat.station.ID != 1 {
		t.Fatal("ctrl+right must not switch stations, even on an empty box")
	}
}

func TestAltDeleteRemovesTheNextWord(t *testing.T) {
	a, c := busyChat(t)
	c.state.Busy = false
	atStartOf(c, "hello brave new world", 6)
	a.key(tea.KeyMsg{Type: tea.KeyDelete, Alt: true})
	if c.ta.Value() != "hello  new world" {
		t.Fatalf("alt+delete gave %q", c.ta.Value())
	}
}

func TestHomeAndEndMoveTheCursorWhenThereIsText(t *testing.T) {
	a, c := busyChat(t)
	c.state.Busy = false
	atStartOf(c, "hello brave new world", 8)
	a.key(tea.KeyMsg{Type: tea.KeyHome})
	if cursor(c) != 0 {
		t.Fatalf("home: cursor at %d, want 0", cursor(c))
	}
	a.key(tea.KeyMsg{Type: tea.KeyEnd})
	if cursor(c) != len("hello brave new world") {
		t.Fatalf("end: cursor at %d", cursor(c))
	}
}

func TestHomeAndEndStillScrollTheTranscriptOnAnEmptyBox(t *testing.T) {
	a, c := busyChat(t)
	c.state.Busy = false
	var long strings.Builder
	for i := 0; i < 120; i++ {
		long.WriteString(fmt.Sprintf("line %d\n", i))
	}
	c.vp.Height = 10
	c.vp.SetContent(long.String())
	c.ta.SetValue("")
	a.key(tea.KeyMsg{Type: tea.KeyHome})
	if !c.vp.AtTop() {
		t.Fatal("home on an empty box should scroll to the top")
	}
	a.key(tea.KeyMsg{Type: tea.KeyEnd})
	if !c.vp.AtBottom() {
		t.Fatal("end on an empty box should scroll to the bottom")
	}
	// With text, the transcript stays put.
	c.vp.GotoTop()
	c.ta.SetValue("draft")
	a.key(tea.KeyMsg{Type: tea.KeyEnd})
	if !c.vp.AtTop() {
		t.Fatal("end with text in the box must not scroll the transcript")
	}
}

func TestSplashPicksTheFullArtWhenItFitsAndTheCompactOneOtherwise(t *testing.T) {
	if compactSplash.w > 80 || compactSplash.h > 24 {
		t.Fatalf("compact art is %dx%d; it must fit 80x24", compactSplash.w, compactSplash.h)
	}
	if fullSplash.h <= compactSplash.h {
		t.Fatalf("full art (%d rows) should be taller than the compact one (%d)", fullSplash.h, compactSplash.h)
	}
	a := testApp(80, 24)
	if a.splashArt() != compactSplash {
		t.Fatal("80x24 should get the compact art")
	}
	a = testApp(120, fullSplash.h+2)
	if a.splashArt() != fullSplash {
		t.Fatal("a tall terminal should get the full art")
	}
	a = testApp(40, 10)
	if a.splashArt() != nil {
		t.Fatal("a tiny terminal fits neither art")
	}
}

func TestWindowFrameTopEdgeIsAContinuousBorderWithNoDots(t *testing.T) {
	for _, w := range []int{40, 80, 100, 132} {
		a := testApp(w, 24)
		top := strings.Split(ansi.ReplaceAllString(a.View(), ""), "\n")[0]
		if strings.ContainsAny(top, "●•○") {
			t.Fatalf("width %d: the top edge should have no dots: %q", w, top)
		}
		if lipgloss.Width(top) != w {
			t.Fatalf("width %d: top edge is %d wide: %q", w, lipgloss.Width(top), top)
		}
		if !strings.HasPrefix(top, "╭─") || !strings.HasSuffix(top, "─╮") {
			t.Fatalf("width %d: the border should run right up to both corners: %q", w, top)
		}
		if !strings.Contains(top, " super galleon ") {
			t.Fatalf("width %d: the title is missing: %q", w, top)
		}
		// Everything except the title and its two spaces is the border line.
		rest := strings.Replace(top, " super galleon ", "", 1)
		if strings.Trim(rest, "╭╮─") != "" {
			t.Fatalf("width %d: something other than border line in the top edge: %q", w, top)
		}
	}
}

// ---- desktop notifications ----

// fakeDesk records the notifications it is asked to send.
type fakeDesk struct {
	sent []string
	err  error
}

func (f *fakeDesk) Name() string { return "fake-send" }
func (f *fakeDesk) Notify(_ context.Context, title, body string) error {
	f.sent = append(f.sent, title+" | "+body)
	return f.err
}

func deskApp(t *testing.T) (*App, *fakeDesk) {
	t.Helper()
	a, _ := busyChat(t)
	a.chat.state.Busy = false
	a.stations = []api.Station{{ID: 1, Name: "alpha", Reachable: true}, {ID: 2, Name: "beta", Reachable: true}}
	a.cfg.Notifications = true
	a.cfg.DesktopNotifications = true
	f := &fakeDesk{}
	a.desk, a.deskWhy = f, nil
	return a, f
}

// event feeds one notification frame through the real handler and runs the
// command it returns (the send), feeding the result back like the runtime does.
func event(t *testing.T, a *App, typ string, stationID uint, name string) {
	t.Helper()
	raw := fmt.Sprintf(`{"type":%q,"station_id":%d,"station_name":%q}`, typ, stationID, name)
	cmd := a.onNotification([]byte(raw))
	if cmd == nil {
		return
	}
	a.Update(cmd())
}

func TestOtherStationEventGivesAToastAndADesktopNotification(t *testing.T) {
	a, f := deskApp(t)
	event(t, a, "agent_idle", 2, "beta") // current station is 1
	if len(f.sent) != 1 || !strings.Contains(f.sent[0], "beta finished") {
		t.Fatalf("desktop: %v", f.sent)
	}
	if !strings.Contains(a.toast, "beta finished") {
		t.Fatalf("toast: %q", a.toast)
	}
}

func TestEachEventTypeHasItsOwnText(t *testing.T) {
	for typ, want := range map[string]string{
		"agent_idle":           "finished",
		"permission_requested": "needs permission",
		"question_requested":   "has a question",
	} {
		a, f := deskApp(t)
		event(t, a, typ, 2, "beta")
		if len(f.sent) != 1 || !strings.Contains(f.sent[0], "beta "+want) {
			t.Errorf("%s: %v", typ, f.sent)
		}
	}
	a, f := deskApp(t)
	raw := `{"type":"datapoint_threshold","station_id":2,"station_name":"beta","key":"gpu_temp_c","label":"GPU °C","decimals":1,"value":83.25,"direction":"above"}`
	if cmd := a.onNotification([]byte(raw)); cmd != nil {
		a.Update(cmd())
	}
	if len(f.sent) != 1 || !strings.Contains(f.sent[0], "GPU °C") || !strings.Contains(f.sent[0], "above") || !strings.Contains(f.sent[0], "83.2") {
		t.Fatalf("threshold: %v", f.sent)
	}
	// An event type we don't know is ignored, not sent as a blank popup.
	a, f = deskApp(t)
	event(t, a, "something_new", 2, "beta")
	if len(f.sent) != 0 {
		t.Fatalf("unknown event sent: %v", f.sent)
	}
}

func TestNoPopupForTheStationYouAreLookingAt(t *testing.T) {
	// current station (1), terminal known to be focused
	a, f := deskApp(t)
	a.Update(tea.FocusMsg{})
	event(t, a, "agent_idle", 1, "alpha")
	if len(f.sent) != 0 {
		t.Fatalf("popped up about the screen in front of you: %v", f.sent)
	}
	// ...but once the terminal loses focus, it should.
	a.Update(tea.BlurMsg{})
	event(t, a, "agent_idle", 1, "alpha")
	if len(f.sent) != 1 || !strings.Contains(f.sent[0], "alpha finished") {
		t.Fatalf("blurred: %v", f.sent)
	}
}

func TestWithoutFocusReportingItNotifiesRatherThanStayingSilent(t *testing.T) {
	a, f := deskApp(t) // no FocusMsg/BlurMsg ever arrives (terminal doesn't report)
	if a.focusKnown {
		t.Fatal("focus should start unknown")
	}
	event(t, a, "agent_idle", 1, "alpha")
	if len(f.sent) != 1 {
		t.Fatalf("with unknown focus the current station's completion should still notify: %v", f.sent)
	}
}

func TestOtherStationsNotifyEvenWhenFocused(t *testing.T) {
	a, f := deskApp(t)
	a.Update(tea.FocusMsg{})
	event(t, a, "agent_idle", 2, "beta")
	if len(f.sent) != 1 {
		t.Fatalf("beta finishing while you look at alpha should notify: %v", f.sent)
	}
}

func TestTheDesktopSettingIsIndependentOfTheToastSetting(t *testing.T) {
	a, f := deskApp(t)
	a.cfg.DesktopNotifications = false
	event(t, a, "agent_idle", 2, "beta")
	if len(f.sent) != 0 || !strings.Contains(a.toast, "beta") {
		t.Fatalf("desktop off, toasts on: sent=%v toast=%q", f.sent, a.toast)
	}
	a, f = deskApp(t)
	a.cfg.Notifications = false
	event(t, a, "agent_idle", 2, "beta")
	if len(f.sent) != 1 || a.toast != "" {
		t.Fatalf("toasts off, desktop on: sent=%v toast=%q", f.sent, a.toast)
	}
	// The feed itself runs if either is on.
	a.cfg.ServerURL = "http://127.0.0.1:1"
	a.cfg.Notifications, a.cfg.DesktopNotifications = false, false
	if a.startNotifications() != nil {
		t.Fatal("no feed needed when both are off")
	}
	a.cfg.DesktopNotifications = true
	if a.startNotifications() == nil {
		t.Fatal("the feed must run for desktop notifications alone")
	}
	a.notif.Close()
}

func TestRepeatedIdenticalEventsAreCoalesced(t *testing.T) {
	a, f := deskApp(t)
	event(t, a, "agent_idle", 2, "beta")
	event(t, a, "agent_idle", 2, "beta")
	event(t, a, "agent_idle", 2, "beta")
	if len(f.sent) != 1 {
		t.Fatalf("a burst should send one popup, got %d", len(f.sent))
	}
	event(t, a, "permission_requested", 2, "beta") // a different event still goes through
	if len(f.sent) != 2 {
		t.Fatalf("a different event must not be swallowed: %v", f.sent)
	}
	a.deskLast["agent_idle/2"] = time.Now().Add(-desktopDedupe - time.Second)
	event(t, a, "agent_idle", 2, "beta")
	if len(f.sent) != 3 {
		t.Fatalf("after the window it should notify again: %v", f.sent)
	}
}

func TestNoNotifierMeansOneClearWarningNotACrash(t *testing.T) {
	a, _ := deskApp(t)
	a.desk = nil
	a.deskWhy = &notify.Unavailable{Reason: "notify-send was not found — install libnotify"}
	event(t, a, "agent_idle", 2, "beta")
	if !strings.Contains(a.toast, "desktop notifications unavailable") || !strings.Contains(a.toast, "notify-send") || !strings.Contains(a.toast, "/settings") {
		t.Fatalf("the warning should say what's wrong and how to turn it off: %q", a.toast)
	}
	// Later events don't nag again.
	a.toast = ""
	event(t, a, "permission_requested", 2, "beta")
	if strings.Contains(a.toast, "unavailable") {
		t.Fatalf("warned twice: %q", a.toast)
	}
	if !strings.Contains(a.toast, "needs permission") {
		t.Fatalf("the ordinary in-terminal toast must still work without a notifier: %q", a.toast)
	}
}

func TestAFailingSendIsReportedOnceThenStops(t *testing.T) {
	a, f := deskApp(t)
	f.err = fmt.Errorf("notify-send: exit status 1 (Cannot autolaunch D-Bus)")
	event(t, a, "agent_idle", 2, "beta")
	if !a.deskFailed || !strings.Contains(a.toast, "desktop notification failed") || !strings.Contains(a.toast, "D-Bus") {
		t.Fatalf("failed=%v toast=%q", a.deskFailed, a.toast)
	}
	n := len(f.sent)
	a.toast = ""
	event(t, a, "permission_requested", 2, "beta")
	if len(f.sent) != n {
		t.Fatal("must stop trying after a failure instead of failing on every event")
	}
	if strings.Contains(a.toast, "failed") {
		t.Fatalf("reported the failure twice: %q", a.toast)
	}
	// Changing settings gives it another chance.
	f.err = nil
	a.onSettingsChanged()
	event(t, a, "question_requested", 2, "beta")
	if len(f.sent) != n+1 || a.deskFailed {
		t.Fatalf("after a settings change it should retry: sent=%d failed=%v", len(f.sent), a.deskFailed)
	}
}

func TestSettingsShowsAvailabilityAndTheTestButtonReportsBothOutcomes(t *testing.T) {
	cfg := config.Default()
	f := &fakeDesk{}
	m := newSettings(&cfg, api.New("http://127.0.0.1:1", ""), NewStyles("harbor"), f, nil)
	if !strings.Contains(m.form.View(m.st), "via fake-send") {
		t.Fatalf("settings should say which tool is used:\n%s", m.form.View(m.st))
	}
	press := func(m *settingsModel, field string) tea.Cmd {
		for i, fd := range m.form.fields {
			if fd.key == field {
				m.form.cursor = i
			}
		}
		_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		return cmd
	}
	cmd := press(m, "desktest")
	if cmd == nil {
		t.Fatal("the test button should run something")
	}
	res := cmd().(deskTestDoneMsg)
	m.Update(res)
	if res.err != nil || !strings.Contains(m.msg, "✓") || len(f.sent) != 1 || !strings.Contains(f.sent[0], "working") {
		t.Fatalf("success: %+v msg=%q sent=%v", res, m.msg, f.sent)
	}
	f.err = fmt.Errorf("boom")
	res = press(m, "desktest")().(deskTestDoneMsg)
	m.Update(res)
	if !strings.Contains(m.msg, "✗") || !strings.Contains(m.msg, "boom") {
		t.Fatalf("failure: %q", m.msg)
	}

	// With no notifier the switch says why, and the test button reports it.
	un := newSettings(&cfg, api.New("http://127.0.0.1:1", ""), NewStyles("harbor"), nil, &notify.Unavailable{Reason: "notify-send was not found"})
	if !strings.Contains(un.form.View(un.st), "unavailable") || !strings.Contains(un.form.View(un.st), "notify-send was not found") {
		t.Fatalf("settings should explain the missing tool:\n%s", un.form.View(un.st))
	}
	res = press(un, "desktest")().(deskTestDoneMsg)
	un.Update(res)
	if res.err == nil || !strings.Contains(un.msg, "✗") || !strings.Contains(un.msg, "notify-send was not found") {
		t.Fatalf("unavailable test: %+v %q", res, un.msg)
	}
}

func TestATestThatWorksReEnablesNotificationsAfterAFailure(t *testing.T) {
	a, f := deskApp(t)
	a.deskFailed = true
	a.Update(deskTestDoneMsg{err: nil, name: f.Name()})
	if a.deskFailed {
		t.Fatal("a successful test should clear the failure")
	}
	a.deskFailed = true
	a.Update(deskTestDoneMsg{err: fmt.Errorf("still broken")})
	if !a.deskFailed {
		t.Fatal("a failed test must not clear it")
	}
}

func TestFocusMessagesAreTracked(t *testing.T) {
	a, _ := deskApp(t)
	if a.focusKnown {
		t.Fatal("unknown at first")
	}
	a.Update(tea.BlurMsg{})
	if !a.focusKnown || a.focused {
		t.Fatal("blur")
	}
	a.Update(tea.FocusMsg{})
	if !a.focusKnown || !a.focused {
		t.Fatal("focus")
	}
}

func TestDesktopNotificationsAreOnByDefault(t *testing.T) {
	if !config.Default().DesktopNotifications {
		t.Fatal("default should be on")
	}
}

func TestResetCommandAsksFirst(t *testing.T) {
	a, c := busyChat(t)
	c.ta.SetValue("/reset")
	if cmd := a.key(tea.KeyMsg{Type: tea.KeyEnter}); cmd != nil {
		t.Fatal("/reset should only ask, not reset yet")
	}
	if c.confirm != "reset" || len(c.allQueued()) != 0 || c.ta.Value() != "" {
		t.Fatalf("confirm=%q queued=%d input=%q", c.confirm, len(c.allQueued()), c.ta.Value())
	}
	// Anything but y backs out.
	a.key(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("n")})
	if c.confirm != "" {
		t.Fatal("n should cancel the reset")
	}
	c.ta.SetValue("/reset")
	a.key(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd := a.key(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")}); cmd == nil || c.confirm != "" {
		t.Fatal("y should run the reset")
	}
}

func TestKillAbortsEvenWhenIdle(t *testing.T) {
	// Busy is false when the run was started before this client connected;
	// /kill must still reach the server.
	a, c := busyChat(t)
	c.state.Busy = false
	c.queue = []queued{{id: 1, text: "follow-up"}}
	c.ta.SetValue("/kill")
	if cmd := a.key(tea.KeyMsg{Type: tea.KeyEnter}); cmd == nil {
		t.Fatal("/kill should issue the abort regardless of Busy")
	}
	if len(c.allQueued()) != 0 || c.ta.Value() != "" {
		t.Fatalf("queued=%d input=%q", len(c.allQueued()), c.ta.Value())
	}
	c.state.Busy = true
	c.Update(killedMsg{c.gen})
	if c.state.Busy || c.state.Notice != "agent killed" {
		t.Fatalf("busy=%v notice=%q", c.state.Busy, c.state.Notice)
	}
}

func TestKillTopBarButton(t *testing.T) {
	_, c := busyChat(t)
	c.key(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("k"), Alt: true})
	if c.state.Notice == "killing…" {
		t.Fatal("alt+k should do nothing unless kill is on the top bar")
	}
	c.station.TopBarActions = []string{"kill"}
	if !strings.Contains(plainRow(c.topBar()), "kill ⌥k") {
		t.Fatalf("top bar should show the kill button:\n%s", plainRow(c.topBar()))
	}
	if cmd := c.key(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("k"), Alt: true}); cmd == nil {
		t.Fatal("alt+k should kill once enabled")
	}
}

// An older history page lands above the transcript without moving the lines
// being read, and is requested only once the view reaches the top.
func TestOlderHistoryPrependsAndKeepsViewAnchored(t *testing.T) {
	st := NewStyles("harbor")
	m := newChat(api.New("http://127.0.0.1:1", ""), st, api.Station{ID: 1, Name: "alpha", Reachable: true}, 0, 1)
	defer m.Close()
	m.resize(70, 20)

	page := func(from, to int) api.HistoryPage {
		var p api.HistoryPage
		for i := from; i < to; i++ {
			p.Events = append(p.Events,
				[]byte(fmt.Sprintf(`{"type":"msg","messageID":"m%02d","role":"assistant","done":true}`, i)),
				[]byte(fmt.Sprintf(`{"type":"part","messageID":"m%02d","partID":"p%02d","kind":"text","text":"line %02d"}`, i, i, i)))
		}
		p.Cursor = fmt.Sprintf("m%02d", from)
		p.HasMore = from > 0
		return p
	}

	m.Update(historyMsg{gen: m.gen, page: page(10, 20)})
	m.View()
	if m.loadOlder() != nil {
		t.Fatal("must not page while pinned to the bottom")
	}
	m.vp.GotoTop()
	m.stick = false
	if m.loadOlder() == nil || !m.loadingOlder {
		t.Fatal("reaching the top with more history should fetch a page")
	}
	topLine := func() string {
		return strings.TrimSpace(ansi.ReplaceAllString(strings.Split(m.vp.View(), "\n")[0], ""))
	}
	before := topLine()
	if before == "" {
		t.Fatal("expected visible transcript at the top")
	}

	m.Update(historyMsg{gen: m.gen, page: page(0, 10), older: true})
	m.View()
	if m.state.Turns[0].MessageID != "m00" || len(m.state.Turns) != 20 {
		t.Fatalf("older page not prepended: first=%s n=%d", m.state.Turns[0].MessageID, len(m.state.Turns))
	}
	if got := topLine(); got != before {
		t.Fatalf("view jumped: top line %q, was %q", got, before)
	}
	if m.histMore || m.loadingOlder {
		t.Fatal("last page should clear hasMore and the in-flight flag")
	}
}

func TestSailingLineOnlyWhileThinking(t *testing.T) {
	reply := func(done bool, parts ...*chat.Part) *chat.Turn {
		t := &chat.Turn{Role: "assistant", Done: done, Parts: map[string]*chat.Part{}}
		for _, p := range parts {
			t.PartOrder = append(t.PartOrder, p.ID)
			t.Parts[p.ID] = p
		}
		return t
	}
	think := &chat.Part{Kind: chat.KindReasoning, ID: "r"}
	text := &chat.Part{Kind: chat.KindText, ID: "x"}
	tool := &chat.Part{Kind: chat.KindTool, ID: "t", Status: "running"}
	step := &chat.Part{Kind: chat.KindStepFinish, ID: "s"}
	user := &chat.Turn{Role: "user"}
	cases := []struct {
		name  string
		turns []*chat.Turn
		busy  bool
		want  bool
	}{
		{"sent, nothing back yet", []*chat.Turn{user}, true, true},
		{"thinking", []*chat.Turn{user, reply(false, think)}, true, true},
		// Busy comes from the server's status events (sent on connect too),
		// so an unfinished turn alone no longer means a reply is running.
		{"unfinished turn, not busy", []*chat.Turn{user, reply(false, think)}, false, false},
		{"text output", []*chat.Turn{user, reply(false, think, text)}, true, false},
		{"tool call hanging", []*chat.Turn{user, reply(false, think, tool)}, true, false},
		{"step done, next not started", []*chat.Turn{user, reply(true, tool, step)}, true, true},
		{"finished reply", []*chat.Turn{user, reply(true, think)}, false, false},
		{"idle", []*chat.Turn{user}, false, false},
	}
	for _, c := range cases {
		if got := thinking(c.turns, c.busy); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// A frame taller or wider than the terminal makes it scroll, which tears the
// layout and shows the shell behind it. Long bash commands were the trigger:
// unbounded in the permission prompt, and tabs / carriage returns in the
// transcript that lipgloss.Width under-counts.
func TestLongBashCommandsStayInsideTheFrame(t *testing.T) {
	const w, h = 70, 30
	commands := map[string]string{
		"spaces":  "echo " + strings.Repeat("abcdefghij ", 200),
		"nospace": "curl https://example.com/" + strings.Repeat("x", 2000),
		"tabs":    "cat <<EOF\n\t\tindented\t" + strings.Repeat("y", 60) + "\nEOF",
		"cr":      "printf 'a\rb' " + strings.Repeat("z", 100),
	}
	for name, cmd := range commands {
		for _, asking := range []bool{false, true} {
			m := newChat(api.New("http://127.0.0.1:1", ""), NewStyles("harbor"), api.Station{ID: 1, Name: "a", Reachable: true}, 0, 1)
			m.resize(w, h)
			m.showTools = true
			in, _ := json.Marshal(map[string]any{"command": cmd})
			out, _ := json.Marshal(cmd)
			for _, raw := range []string{
				`{"type":"msg","messageID":"a1","role":"assistant"}`,
				`{"type":"part","messageID":"a1","partID":"t1","kind":"tool","tool":"bash","status":"running","input":` + string(in) + `,"output":` + string(out) + `}`,
			} {
				e, _ := chat.ParseEvent([]byte(raw))
				m.state.Apply(e)
			}
			if asking {
				m.state.PendingPermission = &chat.PendingPermission{ID: "p", Permission: "bash", Patterns: []string{cmd}}
				m.state.Error = cmd
			}
			lines := strings.Split(m.View(), "\n")
			if len(lines) != h {
				t.Errorf("%s (asking=%v): frame is %d lines, want %d", name, asking, len(lines), h)
			}
			for i, l := range lines {
				if strings.ContainsAny(l, "\t\r") || lipgloss.Width(l) > w {
					t.Errorf("%s (asking=%v): line %d overflows: %q", name, asking, i, l)
				}
			}
			m.Close()
		}
	}
}

// Messages sent while the agent is busy sit in opencode's inbox until its
// next step: they must show stacked as waiting (not vanish), ahead of the
// server's queue, and a click must not pretend to remove them.
func TestInboxFrameShowsSentMessagesWaiting(t *testing.T) {
	_, c := busyChat(t)
	if !c.applyQueueFrame([]byte(`{"type":"inbox","items":[{"id":"msg_a","text":"sent while thinking"},{"id":"msg_b","text":"and another"}]}`)) {
		t.Fatal("inbox frame not recognised")
	}
	c.applyQueueFrame([]byte(`{"type":"queue","items":[{"id":7,"text":"still queued"}]}`))
	view := ansi.ReplaceAllString(c.View(), "")
	a, b, q := strings.Index(view, "sent while thinking"), strings.Index(view, "and another"), strings.Index(view, "still queued")
	if a < 0 || b < 0 || q < 0 || !(a < b && b < q) {
		t.Fatalf("want both sent messages stacked before the queued one:\n%s", view)
	}
	if !strings.Contains(view, "waiting for the agent") {
		t.Fatalf("sent messages not labelled as waiting:\n%s", view)
	}

	var row int
	for i, l := range strings.Split(view, "\n") {
		if strings.Contains(l, "sent while thinking") {
			row = i
		}
	}
	c.Update(tea.MouseMsg{X: 5, Y: row, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	if len(c.allQueued()) != 3 {
		t.Fatalf("clicking a sent message removed something: %+v", c.allQueued())
	}

	// Delivered: the next snapshot is empty and they're gone from the stack.
	c.applyQueueFrame([]byte(`{"type":"inbox"}`))
	if all := c.allQueued(); len(all) != 1 || all[0].text != "still queued" {
		t.Fatalf("after delivery, queue = %+v", all)
	}
}

func TestServerQueueFrameIsShownAndClickRemovesIt(t *testing.T) {
	_, c := busyChat(t)
	if !c.applyQueueFrame([]byte(`{"type":"queue","items":[{"id":7,"text":"first follow-up"},{"id":9,"text":"second follow-up"}]}`)) {
		t.Fatal("queue frame not recognised")
	}
	if c.applyQueueFrame([]byte(`{"type":"msg","messageID":"m"}`)) {
		t.Fatal("non-queue frames must fall through to the event stream")
	}
	view := ansi.ReplaceAllString(c.View(), "")
	if !strings.Contains(view, "first follow-up") || !strings.Contains(view, "click to remove") {
		t.Fatalf("queued messages not shown:\n%s", view)
	}

	// Click on the second queued block's text row.
	var row int
	for i, l := range strings.Split(view, "\n") {
		if strings.Contains(l, "second follow-up") {
			row = i
		}
	}
	c.Update(tea.MouseMsg{X: 5, Y: row, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	if q := c.allQueued(); len(q) != 1 || q[0].id != 7 {
		t.Fatalf("click should remove only the clicked message, queue = %+v", q)
	}

	// A click outside any queued block leaves the queue alone.
	c.View()
	c.Update(tea.MouseMsg{X: 5, Y: 0, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	if len(c.allQueued()) != 1 {
		t.Fatal("a click elsewhere removed a queued message")
	}
}

func TestUnqueueCommand(t *testing.T) {
	a, c := busyChat(t)
	c.queue = []queued{{id: 1, text: "one"}, {id: 2, text: "two"}, {id: 3, text: "three"}}
	c.ta.SetValue("/unqueue 1")
	a.key(tea.KeyMsg{Type: tea.KeyEnter})
	c.ta.SetValue("/unqueue")
	a.key(tea.KeyMsg{Type: tea.KeyEnter})
	if q := c.allQueued(); len(q) != 1 || q[0].text != "two" {
		t.Fatalf("queue = %+v, want just \"two\"", q)
	}
	c.ta.SetValue("/unqueue 5")
	a.key(tea.KeyMsg{Type: tea.KeyEnter})
	if len(c.allQueued()) != 1 || !strings.Contains(c.state.Notice, "1–1") {
		t.Fatalf("out-of-range /unqueue: queue=%+v notice=%q", c.allQueued(), c.state.Notice)
	}
}

func TestSendWhileDisconnectedWaitsForConnection(t *testing.T) {
	a, c := busyChat(t)
	c.ta.SetValue("hello")
	a.key(tea.KeyMsg{Type: tea.KeyEnter})
	if q := c.allQueued(); len(q) != 1 || !q[0].local {
		t.Fatalf("queue = %+v, want one local message", q)
	}
	if !strings.Contains(ansi.ReplaceAllString(c.View(), ""), "waiting for connection") {
		t.Fatal("an unsent message should say it's waiting for the connection")
	}
}

func TestModeLineUnderChat(t *testing.T) {
	for _, tc := range []struct {
		auto bool
		want string
	}{{false, "normal mode"}, {true, "auto mode"}} {
		m := newChat(api.New("http://127.0.0.1:1", ""), NewStyles("harbor"), api.Station{ID: 1, Name: "alpha", Reachable: true, AutoMode: tc.auto}, 0, 1)
		m.resize(70, 30)
		lines := strings.Split(ansi.ReplaceAllString(m.View(), ""), "\n")
		last := lines[len(lines)-1]
		m.Close()
		if !strings.Contains(last, tc.want) {
			t.Errorf("auto=%v: last line %q, want it to say %q", tc.auto, last, tc.want)
		}
	}
}

func TestStationSettingsShowsAndSetsTheModelContextLimit(t *testing.T) {
	var put map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/limits" && r.Method == "PUT":
			b, _ := io.ReadAll(r.Body)
			json.Unmarshal(b, &put)
			w.WriteHeader(204)
		case r.URL.Path == "/limits":
			w.Write([]byte(`[{"provider_id":"local","model_id":"qwen","name":"Qwen","context":32768,"output":4096,"detected":32768,"override":null,"source":"detected"}]`))
		default:
			w.Write([]byte(`[]`))
		}
	}))
	defer srv.Close()
	st := NewStyles("harbor")
	m := newStationSettings(api.New(srv.URL, ""), st, api.Station{ID: 1, Name: "a", ProviderID: "local", ModelID: "qwen", Color: "#34C759"})
	m.resize(140, 40)
	m.Update(m.loadLimit()())
	view := ansi.ReplaceAllString(m.View(), "")
	for _, want := range []string{"every station on local/qwen", "in use 32.8k · detected", "Context override"} {
		if !strings.Contains(view, want) {
			t.Fatalf("missing %q:\n%s", want, view)
		}
	}
	if strings.Contains(view, "Clear override") {
		t.Fatal("nothing to clear without an override")
	}
	// Type an override into the context field and commit it.
	for m.form.fields[m.form.cursor].key != "lim:context" {
		m.form.move(1)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m.form.ti.SetValue("16k")
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("committing the override should save it")
	}
	m.Update(cmd())
	if put["context"] != float64(16000) || put["output"] != nil || put["provider_id"] != "local" {
		t.Fatalf("put = %v", put)
	}
	if !strings.Contains(m.msg, "every station") {
		t.Fatalf("msg = %q", m.msg)
	}
	// A bad value is refused without a request.
	put = nil
	m.form.set("lim:context", func(f *field) { f.value = "lots" })
	if m.saveLimit() != nil || put != nil || m.err == "" {
		t.Fatalf("bad value: err=%q", m.err)
	}
}

func TestStaleOlderPageAfterRebuildIsDropped(t *testing.T) {
	_, c := busyChat(t)
	c.Update(historyMsg{gen: c.gen, seq: c.histSeq, page: api.HistoryPage{Cursor: "deep", HasMore: true, Events: []json.RawMessage{
		json.RawMessage(`{"type":"msg","messageID":"m5","role":"user","done":true}`),
	}}})
	// An older-page fetch goes out, then a resync replaces the transcript
	// before it returns.
	staleSeq := c.histSeq
	c.Update(wsMsg{c.gen, ws.Msg{Frame: json.RawMessage(`{"type":"resync"}`)}})
	c.Update(historyMsg{gen: c.gen, seq: c.histSeq, rebuild: true, page: api.HistoryPage{Cursor: "c9", HasMore: true, Events: []json.RawMessage{
		json.RawMessage(`{"type":"msg","messageID":"m9","role":"user","done":true}`),
	}}})
	c.Update(historyMsg{gen: c.gen, seq: staleSeq, older: true, page: api.HistoryPage{Cursor: "c0", Events: []json.RawMessage{
		json.RawMessage(`{"type":"msg","messageID":"m0","role":"user","done":true}`),
	}}})
	if c.state.Turn("m0") != nil {
		t.Fatal("an older page fetched before the rebuild was spliced in")
	}
	if c.histCursor != "c9" {
		t.Fatalf("cursor = %q, want the rebuild's c9", c.histCursor)
	}
}

func TestSessionResetFrameClearsAndReloads(t *testing.T) {
	_, c := busyChat(t)
	c.Update(historyMsg{gen: c.gen, seq: c.histSeq, page: api.HistoryPage{Cursor: "old", HasMore: true, Events: []json.RawMessage{
		json.RawMessage(`{"type":"msg","messageID":"o1","role":"user","done":true}`),
	}}})
	c.state.Usage.ContextLimit = 32768
	seq := c.histSeq
	cmd := c.Update(wsMsg{c.gen, ws.Msg{Frame: json.RawMessage(`{"type":"session_reset"}`)}})
	if cmd == nil || c.histSeq == seq {
		t.Fatal("session_reset should reload history")
	}
	if len(c.state.Turns) != 0 || c.histCursor != "" || c.histMore {
		t.Fatalf("old session left over: turns=%d cursor=%q more=%v", len(c.state.Turns), c.histCursor, c.histMore)
	}
	if c.state.Usage.ContextLimit != 32768 {
		t.Fatal("the context limit should survive a session reset")
	}
	// The new session's history: the carried-over context.
	c.Update(historyMsg{gen: c.gen, seq: c.histSeq, rebuild: true, page: api.HistoryPage{Events: []json.RawMessage{
		json.RawMessage(`{"type":"msg","messageID":"s1","role":"user","done":true}`),
		json.RawMessage(`{"type":"part","messageID":"s1","partID":"s1/notice","kind":"notice","text":"Context carried over from the previous session"}`),
	}}})
	if c.state.Turn("s1") == nil {
		t.Fatal("new session history not shown")
	}
}

// The terminal theme leaves the page to the terminal (so its background and
// transparency show through) and colors only from the terminal's palette.
func TestTerminalThemeUsesTheHostColors(t *testing.T) {
	lipgloss.SetColorProfile(termenv.TrueColor)
	st := NewStyles("terminal")
	if !st.T.Host {
		t.Fatal(`"terminal" should select the host theme`)
	}
	m := newChat(api.New("http://127.0.0.1:1", ""), st, api.Station{ID: 1, Name: "alpha", Color: "#34C759", Reachable: true}, 0, 1)
	defer m.Close()
	m.resize(70, 30)
	m.state.AddLocalUserTurn("u1", "hello")
	for _, raw := range []string{
		`{"type":"msg","messageID":"a1","role":"assistant"}`,
		`{"type":"part","messageID":"a1","partID":"p1","kind":"text","text":"some ` + "`code`" + ` and:\n` + "```go" + `\nx := 1\n` + "```" + `"}`,
	} {
		e, _ := chat.ParseEvent([]byte(raw))
		m.state.Apply(e)
	}
	m.dirty = true
	out := st.Paint(m.View(), 70, 30)
	// Strip the station chip, which keeps the station's own color.
	out = strings.ReplaceAll(out, chip(m.station.Name, st.T.Bg, m.station.Color), "")
	for _, seq := range ansi.FindAllString(out, -1) {
		if strings.Contains(seq, "48;") || strings.Contains(seq, ";2;") || strings.HasPrefix(seq, "\x1b[38;2") {
			t.Fatalf("terminal theme emitted a background or truecolor sequence %q", seq)
		}
	}
	if !strings.Contains(ansi.ReplaceAllString(out, ""), "hello") {
		t.Fatal("transcript missing")
	}
}

// Secondary text has to stay clearly readable: Muted well over WCAG AA 4.5:1
// against the page, and Soft a clear step above it.
func TestSecondaryTextIsReadable(t *testing.T) {
	lum := func(h string) float64 {
		r, g, b := rgb(h)
		c := func(x int) float64 {
			f := float64(x) / 255
			if f <= 0.03928 {
				return f / 12.92
			}
			return math.Pow((f+0.055)/1.055, 2.4)
		}
		return 0.2126*c(r) + 0.7152*c(g) + 0.0722*c(b)
	}
	contrast := func(a, b string) float64 {
		x, y := lum(a), lum(b)
		return (max(x, y) + 0.05) / (min(x, y) + 0.05)
	}
	for name, th := range themes {
		if c := contrast(th.Bg, th.Muted); c < 5.8 {
			t.Errorf("%s: muted contrast %.2f, want >= 5.8", name, c)
		}
		if c := contrast(th.Bg, th.Soft); c < 8 {
			t.Errorf("%s: soft contrast %.2f, want >= 8", name, c)
		}
	}
}

// Under the terminal theme the logo is drawn with no page: the art's navy
// background becomes the terminal's own, and only the picture is colored.
func TestTerminalThemeSplashHasNoPage(t *testing.T) {
	for _, art := range []*splashArtT{fullSplash, compactSplash} {
		for _, n := range []int{0, 7, blinkFrames, 40} {
			drawn := 0
			for y, row := range art.forTheme(hostTheme).frame(n) {
				clear := clearSplashPage(row)
				if lipgloss.Width(clear) != lipgloss.Width(row) {
					t.Fatalf("frame %d row %d: width %d, want %d", n, y, lipgloss.Width(clear), lipgloss.Width(row))
				}
				for _, s := range splashSGR.FindAllStringSubmatch(clear, -1) {
					// Neither the page nor its dark outline may be drawn, as a
					// cell background or as a glyph's color (inverted letters).
					if nearPage(s[2] + ";" + s[3] + ";" + s[4]) {
						t.Fatalf("frame %d row %d still draws the page color: %q", n, y, s[0])
					}
				}
				drawn += strings.Count(clear, "\x1b[38;2;")
			}
			if drawn < 100 {
				t.Fatalf("frame %d: only %d colored cells left, the picture is gone", n, drawn)
			}
		}
	}
}

func TestInvertGlyphCoversTheOtherCells(t *testing.T) {
	for p := 1; p <= 62; p++ {
		if p == 21 || p == 42 {
			continue
		}
		g := sextantGlyph(p)
		if q, ok := sextantBits(g); !ok || q != p {
			t.Fatalf("sextant %d round-trips to %d", p, q)
		}
	}
	for in, want := range map[string]string{
		"🬎": "🬭", // top two rows ↔ bottom row
		"🬀": "🬻", // top-left only ↔ all but top-left
		"🬕": "🬦", // pattern 23 (both top, mid-left, bottom-left) ↔ 40
		"▌": "▐", "▀": "▄",
	} {
		if got, ok := invertGlyph(in); !ok || got != want {
			t.Errorf("invertGlyph(%q) = %q, want %q", in, got, want)
		}
	}
}

// Up/down (which is also the mouse wheel, via alternate scroll mode) scroll
// the transcript, except inside a multi-line draft where they move the cursor.
func TestArrowsScrollTheTranscript(t *testing.T) {
	m := newChat(api.New("http://127.0.0.1:1", ""), NewStyles("harbor"), api.Station{ID: 1, Name: "alpha", Reachable: true}, 0, 1)
	defer m.Close()
	m.resize(70, 20)
	for i := 0; i < 30; i++ {
		m.state.AddLocalUserTurn(fmt.Sprintf("u%d", i), fmt.Sprintf("message number %d", i))
	}
	m.dirty = true
	m.View()
	m.vp.GotoBottom()
	bottom := m.vp.YOffset
	if bottom == 0 {
		t.Fatal("transcript should be taller than the view")
	}

	m.key(tea.KeyMsg{Type: tea.KeyUp})
	if m.vp.YOffset != bottom-arrowScroll {
		t.Fatalf("up: offset %d, want %d", m.vp.YOffset, bottom-arrowScroll)
	}
	if m.stick {
		t.Fatal("scrolled up: should stop following new output")
	}
	m.key(tea.KeyMsg{Type: tea.KeyDown})
	if m.vp.YOffset != bottom || !m.stick {
		t.Fatalf("down: offset %d, want %d and following again", m.vp.YOffset, bottom)
	}

	m.ta.SetValue("line one\nline two")
	m.key(tea.KeyMsg{Type: tea.KeyUp})
	if m.vp.YOffset != bottom {
		t.Fatal("up in a multi-line draft should not scroll")
	}
	if m.ta.Line() != 0 {
		t.Fatalf("up in a multi-line draft should move to line 0, at %d", m.ta.Line())
	}
}

func selChat(t *testing.T) *chatModel {
	t.Helper()
	m := newChat(api.New("http://127.0.0.1:1", ""), NewStyles("harbor"), api.Station{ID: 1, Name: "alpha", Reachable: true}, 0, 1)
	t.Cleanup(m.Close)
	m.resize(60, 24)
	return m
}

func press(m *chatModel, keys ...tea.KeyMsg) {
	for _, k := range keys {
		m.key(k)
	}
}

var (
	kShiftLeft  = tea.KeyMsg{Type: tea.KeyShiftLeft}
	kShiftRight = tea.KeyMsg{Type: tea.KeyShiftRight}
	kShiftUp    = tea.KeyMsg{Type: tea.KeyShiftUp}
	kShiftHome  = tea.KeyMsg{Type: tea.KeyShiftHome}
)

func TestShiftArrowsSelectInTheInput(t *testing.T) {
	m := selChat(t)
	m.ta.SetValue("hello world")
	press(m, kShiftLeft, kShiftLeft, kShiftLeft, kShiftLeft, kShiftLeft)
	if got := m.selectedText(); got != "world" {
		t.Fatalf("selected %q, want world", got)
	}
	press(m, kShiftRight)
	if got := m.selectedText(); got != "orld" {
		t.Fatalf("shrunk selection %q, want orld", got)
	}
	// Typing replaces the selection.
	press(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("X")})
	if v := m.ta.Value(); v != "hello wX" {
		t.Fatalf("after typing over: %q", v)
	}
	if m.hasSelection() {
		t.Fatal("typing should end the selection")
	}

	// By word, then to the line start; backspace deletes.
	m.ta.SetValue("one two three")
	press(m, tea.KeyMsg{Type: tea.KeyCtrlShiftLeft})
	if got := m.selectedText(); got != "three" {
		t.Fatalf("word select %q, want three", got)
	}
	press(m, kShiftHome)
	if got := m.selectedText(); got != "one two three" {
		t.Fatalf("shift+home %q", got)
	}
	press(m, tea.KeyMsg{Type: tea.KeyBackspace})
	if v := m.ta.Value(); v != "" {
		t.Fatalf("backspace should delete the selection, left %q", v)
	}

	// A plain arrow drops the selection without editing.
	m.ta.SetValue("abc")
	press(m, kShiftLeft, tea.KeyMsg{Type: tea.KeyLeft})
	if m.hasSelection() || m.ta.Value() != "abc" {
		t.Fatalf("plain arrow: selection %v, value %q", m.hasSelection(), m.ta.Value())
	}
}

func TestShiftUpSelectsAcrossLines(t *testing.T) {
	m := selChat(t)
	m.ta.SetValue("first line\nsecond")
	press(m, kShiftUp)
	if got := m.selectedText(); got != "line\nsecond" {
		t.Fatalf("shift+up selected %q", got)
	}
	press(m, kShiftUp) // already on the first line: extends to its start
	if got := m.selectedText(); got != "first line\nsecond" {
		t.Fatalf("second shift+up selected %q", got)
	}
	press(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("new")})
	if v := m.ta.Value(); v != "new" {
		t.Fatalf("typing over a multi-line selection left %q", v)
	}
	// The cursor ends up after the typed text, on the one remaining line.
	if p := m.cursorPos(); p != (taPos{0, 3}) {
		t.Fatalf("cursor at %+v", p)
	}
}

// msgRecorder keeps the first input message a Program delivers, then quits.
type msgRecorder struct{ got tea.Msg }

func (r *msgRecorder) Init() tea.Cmd { return nil }
func (r *msgRecorder) View() string  { return "" }
func (r *msgRecorder) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg.(type) {
	case tea.WindowSizeMsg:
		return r, nil
	}
	if r.got == nil {
		r.got = msg
	}
	return r, tea.Quit
}

// kittyCtrlShiftC is what Bubble Tea itself makes of the bytes kitty sends
// for ctrl+shift+c when copy_or_noop passes it on (kitty's own encoder gives
// CSI 99;6u), read through a real Program's input reader.
func kittyCtrlShiftC(t *testing.T) tea.Msg {
	t.Helper()
	rec := &msgRecorder{}
	p := tea.NewProgram(rec, tea.WithInput(strings.NewReader("\x1b[99;6u")), tea.WithOutput(io.Discard),
		tea.WithoutRenderer(), tea.WithoutSignalHandler())
	go func() { time.Sleep(3 * time.Second); p.Kill() }()
	if _, err := p.Run(); err != nil && rec.got == nil {
		t.Fatalf("program: %v", err)
	}
	if rec.got == nil {
		t.Fatal("no message for the key")
	}
	return rec.got
}

func TestCtrlShiftCCopiesTheSelection(t *testing.T) {
	csc := kittyCtrlShiftC(t)
	if !isCtrlShiftC(csc) {
		t.Fatalf("kitty's ctrl+shift+c (%T %v) not recognised", csc, csc)
	}
	if isCtrlShiftC(tea.KeyMsg{Type: tea.KeyCtrlC}) {
		t.Fatal("plain ctrl+c is not ctrl+shift+c")
	}

	var clip bytes.Buffer
	old := clipboardOut
	clipboardOut = &clip
	defer func() { clipboardOut = old }()

	a := testApp(80, 24)
	a.splash = false
	a.stations = []api.Station{{ID: 1, Name: "alpha", Reachable: true}}
	a.chat = newChat(a.client, a.st, a.stations[0], 0, 1)
	defer a.chat.Close()
	a.chat.resize(78, 20)
	a.chat.ta.SetValue("copy me")
	a.chat.key(kShiftHome)

	a.Update(csc)
	want := "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte("copy me")) + "\a"
	if clip.String() != want {
		t.Fatalf("clipboard got %q, want %q", clip.String(), want)
	}
	if a.chat.ta.Value() != "copy me" || !a.chat.hasSelection() {
		t.Fatal("copy should leave the draft and selection alone")
	}

	// ctrl+c never copies: it quits, selection or not.
	clip.Reset()
	cmd := a.key(tea.KeyMsg{Type: tea.KeyCtrlC})
	if cmd == nil || clip.Len() != 0 {
		t.Fatal("ctrl+c should quit and copy nothing")
	}
	if _, quit := cmd().(tea.QuitMsg); !quit {
		t.Fatal("ctrl+c should quit")
	}

	a.chat.key(tea.KeyMsg{Type: tea.KeyCtrlX})
	if a.chat.ta.Value() != "" {
		t.Fatalf("ctrl+x should cut, left %q", a.chat.ta.Value())
	}
}

// The highlighted box is drawn by us; it must wrap and show exactly the
// text the textarea would, so selecting never makes the box jump.
func TestSelectionViewWrapsLikeTheTextarea(t *testing.T) {
	m := selChat(t)
	for _, v := range []string{
		"short",
		"a much longer draft that has to wrap across the width of the input box at least once",
		"line one\nline two is here",
		"verylongwordwithoutanyspacesthatcannotwrapnicelyatallbecauseitisjustoneword end",
	} {
		m.selAnchor = nil
		m.ta.SetValue(v)
		want := strings.Split(ansi.ReplaceAllString(m.ta.View(), ""), "\n")
		press(m, kShiftLeft)
		if !m.hasSelection() {
			t.Fatalf("%q: no selection", v)
		}
		got := strings.Split(ansi.ReplaceAllString(m.drawInput(), ""), "\n")
		if len(got) != len(want) {
			t.Fatalf("%q: %d rows, textarea has %d", v, len(got), len(want))
		}
		for i := range want {
			if strings.TrimRight(got[i], " ") != strings.TrimRight(want[i], " ") {
				t.Fatalf("%q row %d:\n got %q\nwant %q", v, i, got[i], want[i])
			}
			if lipgloss.Width(got[i]) != lipgloss.Width(want[i]) {
				t.Errorf("%q row %d: width %d, textarea %d", v, i, lipgloss.Width(got[i]), lipgloss.Width(want[i]))
			}
		}
	}
}

func TestCtrlASelectsTheWholeDraft(t *testing.T) {
	m := selChat(t)
	m.ta.SetValue("first line\nsecond line")
	m.moveCursorTo(taPos{0, 3})
	press(m, tea.KeyMsg{Type: tea.KeyCtrlA})
	if got := m.selectedText(); got != "first line\nsecond line" {
		t.Fatalf("ctrl+a selected %q", got)
	}
	press(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	if v := m.ta.Value(); v != "x" {
		t.Fatalf("typing over select-all left %q", v)
	}
	m.ta.Reset()
	press(m, tea.KeyMsg{Type: tea.KeyCtrlA})
	if m.hasSelection() {
		t.Fatal("ctrl+a on an empty box selects nothing")
	}
}

// An unsent draft outlives the chat: closing (or just typing, for a killed
// window) stores it, and reopening that station puts it back.
func TestDraftSurvivesReopening(t *testing.T) {
	draftsOn = true
	defer func() { draftsOn = false }()
	c := api.New("http://drafts.test", "")
	st := api.Station{ID: 7, Name: "alpha", Reachable: true}

	m := newChat(c, NewStyles("harbor"), st, 0, 1)
	m.ta.SetValue("half-written thought\nsecond line")
	m.Close()

	m2 := newChat(c, NewStyles("harbor"), st, 0, 1)
	defer m2.Close()
	if v := m2.ta.Value(); v != "half-written thought\nsecond line" {
		t.Fatalf("reopened draft %q", v)
	}
	other := newChat(c, NewStyles("harbor"), api.Station{ID: 8, Name: "beta"}, 0, 1)
	defer other.Close()
	if other.ta.Value() != "" {
		t.Fatal("a draft belongs to its own station")
	}

	// Saved on each key through the app, so a killed terminal keeps it.
	a := testApp(80, 24)
	a.splash = false
	a.client = c
	a.stations = []api.Station{st}
	a.chat = newChat(c, a.st, st, 0, 1)
	a.chat.ta.Reset()
	a.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	if d := loadDraft(draftKey(c, 7)).Text; d != "x" {
		t.Fatalf("draft on disk after a key: %q", d)
	}
	// Sending (or clearing) forgets it.
	a.chat.ta.Reset()
	a.chat.saveDraftIfChanged()
	if d := loadDraft(draftKey(c, 7)).Text; d != "" {
		t.Fatalf("cleared draft still stored: %q", d)
	}
	a.chat.Close()
	if p, _ := draftsPath(); !strings.HasPrefix(p, os.Getenv("XDG_CONFIG_HOME")) {
		t.Fatalf("tests must not touch the real config dir: %s", p)
	}
}

func pasteMsg(s string) tea.KeyMsg {
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s), Paste: true}
}

// A big multi-line paste shows as one highlighted chip; the real text goes
// out when the message is sent.
func TestBigPasteCollapsesToAChip(t *testing.T) {
	m := selChat(t)
	big := "l1\nl2\nl3\nl4\nl5\nl6\nl7\nl8\nl9\nl10"
	m.ta.SetValue("look at this: ")
	press(m, pasteMsg(big), tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(" thanks")})
	if v := m.ta.Value(); v != "look at this: [pasted #1: 10 lines] thanks" {
		t.Fatalf("box shows %q", v)
	}
	// Highlighted: the chip is drawn in its own style, not as plain text.
	view := m.inputView()
	if !strings.Contains(ansi.ReplaceAllString(view, ""), "[pasted #1: 10 lines]") {
		t.Fatalf("chip not drawn:\n%s", view)
	}
	chipStyled := m.st.Primary.Bold(true).Background(lipgloss.Color(m.st.T.Panel)).Render("[")
	if !strings.Contains(view, chipStyled) {
		t.Fatal("chip is not highlighted")
	}

	// A short paste is just text.
	press(m, pasteMsg("a\nb"))
	if !strings.HasSuffix(m.ta.Value(), "thanksa\nb") {
		t.Fatalf("short paste should go in as text: %q", m.ta.Value())
	}

	press(m, tea.KeyMsg{Type: tea.KeyEnter})
	if len(m.unsent) != 1 {
		t.Fatalf("want one message sent, got %d", len(m.unsent))
	}
	if got, want := m.unsent[0].text, "look at this: "+big+" thanksa\nb"; got != want {
		t.Fatalf("sent %q, want %q", got, want)
	}
	if m.hasChips() {
		t.Fatal("sending should clear the pastes")
	}
}

func TestPasteChipIsOneUnit(t *testing.T) {
	m := selChat(t)
	big := strings.Repeat("row\n", 6)
	press(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x ")}, pasteMsg(big))
	tok := pasteToken(1, 6)
	if m.ta.Value() != "x "+tok {
		t.Fatalf("box %q", m.ta.Value())
	}
	// Left from the end jumps the whole chip; right jumps back over it.
	press(m, tea.KeyMsg{Type: tea.KeyLeft})
	if p := m.cursorPos(); p.col != 2 {
		t.Fatalf("left over chip: col %d, want 2", p.col)
	}
	press(m, tea.KeyMsg{Type: tea.KeyRight})
	if p := m.cursorPos(); p.col != 2+len([]rune(tok)) {
		t.Fatalf("right over chip: col %d", p.col)
	}
	// One backspace removes it all.
	press(m, tea.KeyMsg{Type: tea.KeyBackspace})
	if m.ta.Value() != "x " || m.hasChips() {
		t.Fatalf("backspace left %q", m.ta.Value())
	}
	// Delete in front of a chip removes it too.
	press(m, pasteMsg(big), tea.KeyMsg{Type: tea.KeyLeft}, tea.KeyMsg{Type: tea.KeyDelete})
	if m.ta.Value() != "x " {
		t.Fatalf("delete left %q", m.ta.Value())
	}
	// Two pastes get their own numbers; copying a selection expands them.
	var clip bytes.Buffer
	old := clipboardOut
	clipboardOut = &clip
	defer func() { clipboardOut = old }()
	press(m, pasteMsg(big), pasteMsg(big))
	if want := "x " + pasteToken(1, 6) + pasteToken(2, 6); m.ta.Value() != want {
		t.Fatalf("two chips: %q", m.ta.Value())
	}
	press(m, tea.KeyMsg{Type: tea.KeyCtrlA})
	m.copySelection()
	want := "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte("x "+big+big)) + "\a"
	if clip.String() != want {
		t.Fatal("copying a selection should copy the pasted text, not the chips")
	}
}

func TestDraftKeepsItsPasteChips(t *testing.T) {
	draftsOn = true
	defer func() { draftsOn = false }()
	c := api.New("http://chips.test", "")
	st := api.Station{ID: 3, Name: "alpha", Reachable: true}
	big := strings.Repeat("line\n", 8)

	m := newChat(c, NewStyles("harbor"), st, 0, 1)
	m.key(pasteMsg(big))
	m.Close()

	m2 := newChat(c, NewStyles("harbor"), st, 0, 1)
	defer m2.Close()
	if m2.ta.Value() != pasteToken(1, 8) || !m2.hasChips() {
		t.Fatalf("reopened box %q, chips %v", m2.ta.Value(), m2.hasChips())
	}
	if m2.expandPastes(m2.ta.Value()) != big {
		t.Fatal("reopened chip lost its pasted text")
	}
}

// Word-delete keys (ctrl+w, which kitty's ctrl+backspace sends here, and
// alt+backspace) take a chip out whole rather than its last word.
func TestWordDeleteRemovesAWholeChip(t *testing.T) {
	big := strings.Repeat("row\n", 7)
	for _, k := range []tea.KeyMsg{{Type: tea.KeyCtrlW}, {Type: tea.KeyBackspace, Alt: true}} {
		m := selChat(t)
		press(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("see: ")}, pasteMsg(big), k)
		if v := m.ta.Value(); v != "see: " {
			t.Fatalf("%s after a chip left %q", k, v)
		}
	}
	m := selChat(t)
	press(m, pasteMsg(big), tea.KeyMsg{Type: tea.KeyHome}, tea.KeyMsg{Type: tea.KeyDelete, Alt: true})
	if v := m.ta.Value(); v != "" {
		t.Fatalf("alt+delete before a chip left %q", v)
	}
}

// With the terminal's own colors known (here base16-hardhacker, whose color 8
// is ~1.6:1 on its page), the terminal theme's dim text and borders are
// readable blends of them instead of palette color 8; still no backgrounds.
func TestTerminalThemeDerivesDimShadesFromTheHost(t *testing.T) {
	defer func() { hostFG, hostBG = "", "" }()
	SetHostColors("not a color", "#211e2a")
	if NewStyles("terminal").T.Muted != "8" {
		t.Fatal("without real host colors the palette fallback should stay")
	}
	SetHostColors("#e4dee9", "#211e2a")
	st := NewStyles("terminal")
	if c := contrastRatio("#211e2a", st.T.Muted); c < 4.5 {
		t.Fatalf("muted %s contrast %.2f, want >= 4.5", st.T.Muted, c)
	}
	if c := contrastRatio("#211e2a", st.T.Border); c < 3 || c >= 4.5 {
		t.Fatalf("border %s contrast %.2f, want 3..4.5", st.T.Border, c)
	}
	if m, s, x := contrastRatio("#211e2a", st.T.Muted), contrastRatio("#211e2a", st.T.Soft), contrastRatio("#211e2a", "#e4dee9"); !(m < s && s < x && s >= 5.5) {
		t.Fatalf("want muted < soft (thinking, >= 5.5) < text, got %.2f / %.2f / %.2f", m, s, x)
	}
	if c := contrastRatio("#211e2a", st.T.Muted); c >= contrastRatio("#211e2a", "#e4dee9") {
		t.Fatal("muted should stay dimmer than the text")
	}
	out := st.Paint(st.Muted.Render("tool title")+" "+st.Border.Render("│"), 40, 2)
	for _, seq := range ansi.FindAllString(out, -1) {
		if strings.Contains(seq, "48;") {
			t.Fatalf("terminal theme painted a background: %q", seq)
		}
	}
	if NewStyles("harbor").T.Muted != themes["harbor"].Muted {
		t.Fatal("host colors must not touch the other themes")
	}
}
