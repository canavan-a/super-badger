package ui

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"superbadger-tui/internal/api"
	"superbadger-tui/internal/chat"
	"superbadger-tui/internal/ws"
)

// A fast token stream delivers many deltas a second; they're buffered and
// applied in one batch per tick (see useStationChat.ts FLUSH_INTERVAL_MS).
const (
	flushInterval = 150 * time.Millisecond
	pollInterval  = 15 * time.Second
)

// Messages owned by one chat instance; gen lets the root drop stragglers from
// a chat the user has since switched away from.
type (
	wsMsg struct {
		gen int
		m   ws.Msg
	}
	flushMsg   struct{ gen int }
	pollMsg    struct{ gen int }
	historyMsg struct {
		gen int
		// seq is chatModel.histSeq when the fetch was made: a page fetched
		// before the latest rebuild belongs to a transcript that's gone.
		seq   int
		page  api.HistoryPage
		older bool // a scroll-up page, to go above what's shown
		// rebuild: a resync's fresh newest page, replacing the transcript
		rebuild bool
		err     error
	}
	runStatusMsg struct {
		gen    int
		status string
	}
	dpMsg struct {
		gen int
		dps []api.DataPoint
	}
	usageMsg struct {
		gen int
		u   api.TokenUsage
	}
	stationMsg struct {
		gen int
		s   api.Station
	}
	chatErrMsg struct {
		gen int
		err error
	}
	chatNoticeMsg struct {
		gen  int
		text string
	}
	// killedMsg reports that a force stop landed on the server.
	killedMsg struct{ gen int }
	// Asks the root to change screens / stations.
	deletedMsg struct{ id uint }
)

// queued is one message waiting to go to opencode. The queue lives on the
// server (server/station/queue.go): shared with every other app/TUI on the
// station, kept across restarts, and sent by the server straight away, even
// mid-reply (opencode picks it up between tool calls). local ones were
// typed while disconnected and are handed over when the socket reopens.
type queued struct {
	id    uint
	text  string
	local bool
	// sent ones opencode already holds for the agent's next step (between
	// tool calls): shown waiting until they land in the transcript, and not
	// removable.
	sent bool
}

// queueRow is where one queued block sits in the transcript, in transcript
// lines, so a click can be mapped back to the message it hit.
type queueRow struct {
	start, end int // [start, end)
	idx        int // index into allQueued()
}

type chatModel struct {
	gen     int
	client  *api.Client
	st      Styles
	station api.Station
	pos     [2]int // index, total (for the station position indicator)

	conn    *ws.Conn
	status  string
	state   *chat.State
	pending []chat.Event // buffered until the next flush

	inbox     []queued // sent, waiting for the agent; replaced by every "inbox" frame
	queue     []queued // the server's, replaced by every "queue" frame
	unsent    []queued // typed while disconnected
	queueRows []queueRow
	vpTop     int // screen row the transcript viewport starts on

	vp         viewport.Model
	ta         textarea.Model
	selAnchor  *taPos            // keyboard selection in ta: where it started (see selection.go)
	savedDraft string            // the draft as last stored in drafts.json (see drafts.go)
	pastes     map[string]string // collapsed big pastes: chip text -> pasted text (see pastes.go)
	stick      bool
	dirty      bool
	showTools  bool
	showThink  bool

	dps        []api.DataPoint
	compacting bool
	opened     bool // the socket has been open before (so "open" is a reconnect)

	// History paging: only the newest page is fetched on open; older pages
	// come in as the transcript is scrolled to its top (see loadOlder).
	histCursor   string
	histMore     bool
	loadingOlder bool
	anchor       bool // keep the view put across the next prepend
	// histSeq counts transcript rebuilds requested (resync); history pages
	// fetched before the latest one are dropped on arrival.
	histSeq int

	menu bool
	help bool // the /help command list is showing

	// Tab-completion state: the text the user typed before the first Tab of a
	// run, the last completion we inserted, and how far through the matches.
	tabBase, tabLast string
	tabIdx           int
	menuCur          int
	confirm          string // "reset"|"delete" awaiting y/n
	localErr         string

	// question prompt state
	qCur    int
	qSel    map[int]bool
	qTyping bool
	qInput  textinput.Model

	w, h int
}

var genCounter int

func newChat(c *api.Client, st Styles, s api.Station, idx, total int) *chatModel {
	genCounter++
	ta := textarea.New()
	ta.Placeholder = "message  ·  enter sends  ·  alt+enter newline  ·  /help"
	ta.ShowLineNumbers = false
	ta.SetPromptFunc(2, func(line int) string {
		if line == 0 {
			return "❯ "
		}
		return "  "
	})
	ta.SetHeight(3)
	ta.CharLimit = 0
	ta.KeyMap.InsertNewline = key.NewBinding(key.WithKeys("alt+enter", "ctrl+j"))
	// ctrl+a selects the whole draft (selection.go); home still goes to the
	// line start.
	ta.KeyMap.LineStart = key.NewBinding(key.WithKeys("home"))
	// Word jumps: the textarea only binds alt+←/→ and alt+b/f. Most terminals
	// (kitty, alacritty, foot, gnome-terminal, Windows Terminal...) send ctrl+←/→
	// for "jump a word", so those are added.
	ta.KeyMap.WordForward = key.NewBinding(key.WithKeys("alt+right", "alt+f", "ctrl+right"))
	ta.KeyMap.WordBackward = key.NewBinding(key.WithKeys("alt+left", "alt+b", "ctrl+left"))
	ta.Focus()
	qi := textinput.New()
	qi.Prompt = "other: "
	m := &chatModel{
		gen: genCounter, client: c, st: st, station: s, pos: [2]int{idx, total},
		state: chat.New(), status: "connecting", vp: viewport.New(80, 10), ta: ta,
		stick: true, dirty: true, showTools: true, showThink: true, qSel: map[int]bool{}, qInput: qi,
	}
	m.applyStyles()
	m.restoreDraft()
	m.conn = ws.Dial(c.WSURL(fmt.Sprintf("/stations/%d/ws", s.ID)))
	return m
}

func (m *chatModel) Init() tea.Cmd {
	return tea.Batch(m.waitFrame(), m.flushTick(), m.pollTick(), m.fetchHistory(""), m.fetchTop(), textarea.Blink)
}

func (m *chatModel) Close() {
	m.saveDraftIfChanged()
	m.conn.Close()
}

func (m *chatModel) waitFrame() tea.Cmd {
	conn, gen := m.conn, m.gen
	return func() tea.Msg {
		msg, ok := <-conn.Out()
		if !ok {
			return nil
		}
		return wsMsg{gen, msg}
	}
}

func (m *chatModel) flushTick() tea.Cmd {
	gen := m.gen
	return tea.Tick(flushInterval, func(time.Time) tea.Msg { return flushMsg{gen} })
}

func (m *chatModel) pollTick() tea.Cmd {
	gen := m.gen
	return tea.Tick(pollInterval, func(time.Time) tea.Msg { return pollMsg{gen} })
}

// historyPageSize is how many messages one history fetch carries. The whole
// server cache can be several MB of tool output, so opening a station only
// pulls the newest page; older ones follow on scroll-up (see loadOlder).
const historyPageSize = 5

// arrowScroll is how many lines one up/down scrolls the transcript. Terminals
// send a few of these per wheel notch, so this stays small.
const arrowScroll = 2

func (m *chatModel) fetchHistory(before string) tea.Cmd {
	c, id, gen, seq := m.client, m.station.ID, m.gen, m.histSeq
	return func() tea.Msg {
		p, err := c.History(id, before, historyPageSize)
		return historyMsg{gen: gen, seq: seq, page: p, older: before != "", err: err}
	}
}

// resync rebuilds the transcript from a fresh newest history page and
// re-reads the run status: after a "resync" event (the server's upstream
// stream reconnected), this socket reconnecting, or the station moving to a
// new session, when events may have been missed.
func (m *chatModel) resync() tea.Cmd {
	m.histSeq++
	c, id, gen, seq := m.client, m.station.ID, m.gen, m.histSeq
	return tea.Batch(
		func() tea.Msg {
			p, err := c.History(id, "", historyPageSize)
			return historyMsg{gen: gen, seq: seq, page: p, rebuild: true, err: err}
		},
		func() tea.Msg {
			if st, err := c.RunStatus(id); err == nil && st != "" {
				return runStatusMsg{gen, st}
			}
			return nil
		},
	)
}

// loadOlder fetches the next older page once the transcript is scrolled to
// its very top and the server still has more. Called after every scroll.
func (m *chatModel) loadOlder() tea.Cmd {
	if !m.vp.AtTop() || !m.histMore || m.loadingOlder || m.histCursor == "" {
		return nil
	}
	m.loadingOlder = true
	return m.fetchHistory(m.histCursor)
}

// fetchTop refreshes everything the top bar shows: station, data points, usage.
func (m *chatModel) fetchTop() tea.Cmd {
	c, id, gen := m.client, m.station.ID, m.gen
	return tea.Batch(
		func() tea.Msg {
			if s, err := c.GetStation(id); err == nil {
				return stationMsg{gen, s}
			}
			return nil
		},
		func() tea.Msg {
			if d, err := c.DataPoints(id); err == nil {
				return dpMsg{gen, d}
			}
			return nil
		},
		func() tea.Msg {
			if u, err := c.Usage(id); err == nil {
				return usageMsg{gen, u}
			}
			return nil
		},
	)
}

func (m *chatModel) resize(w, h int) {
	m.w, m.h = w, h
	m.ta.SetWidth(max(20, w-4))
	m.vp.Width = w
	m.dirty = true
}

// blocked reports whether a permission/question prompt owns the keyboard.
func (m *chatModel) blocked() bool {
	return m.state.PendingPermission != nil || m.state.PendingQuestion != nil
}

func (m *chatModel) overlay() bool { return m.menu || m.confirm != "" || m.help }

func (m *chatModel) Update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case wsMsg:
		if msg.m.Frame != nil {
			if !m.applyQueueFrame(msg.m.Frame) {
				if e, err := chat.ParseEvent(msg.m.Frame); err == nil {
					if e.Type == "resync" {
						// The server's inbox tracking restarted with its stream.
						m.inbox = nil
						// The server's upstream stream reconnected and may
						// have dropped events: rebuild from history.
						return tea.Batch(m.waitFrame(), m.resync())
					}
					if e.Type == "session_reset" {
						m.inbox = nil
						// The station moved to a new session. Applied now with
						// whatever is buffered (not at the next flush), so it
						// can't land after — and wipe — the new session's
						// history fetched below. That history has what was sent
						// before this arrived (the carried-over context, a
						// continue prompt); the old session's paging cursor is
						// meaningless.
						m.pending = append(m.pending, e)
						m.flush()
						m.histCursor, m.histMore, m.anchor = "", false, false
						return tea.Batch(m.waitFrame(), m.resync(), m.fetchTop())
					}
					m.pending = append(m.pending, e)
				}
			}
		} else {
			m.status = msg.m.Status
			if m.status == "open" {
				m.sendUnsent()
				if m.opened {
					// Events sent while the socket was down are gone.
					return tea.Batch(m.waitFrame(), m.resync())
				}
				m.opened = true
			}
		}
		return m.waitFrame()

	case flushMsg:
		// Re-render each tick while either animated status line is up.
		if m.isCompacting() || thinking(m.state.Turns, m.state.Busy) {
			m.dirty = true
		}
		cmd := m.flush()
		return tea.Batch(m.flushTick(), cmd)

	case pollMsg:
		return tea.Batch(m.pollTick(), m.fetchTop())

	case historyMsg:
		if msg.seq != m.histSeq {
			// Fetched against a transcript a rebuild has since replaced:
			// splicing it in would leave a gap or misorder turns. (The
			// rebuild already cleared loadingOlder.)
			return nil
		}
		if msg.older {
			m.loadingOlder = false
		}
		if msg.err != nil {
			return nil // no history yet is not an error worth surfacing
		}
		m.histCursor, m.histMore = msg.page.Cursor, msg.page.HasMore
		if msg.older {
			m.state.Prepend(msg.page.Events)
			m.anchor = !m.stick
		} else {
			// The first page on open, or a resync's: either way built fresh,
			// keeping what arrived live meanwhile after it (see Rebuilt).
			m.state = m.state.Rebuilt(msg.page.Events)
			m.loadingOlder, m.anchor = false, false
		}
		m.dirty = true
		// Pages are small, so one may not fill the screen — then there's
		// nothing to scroll and loadOlder's scroll trigger is unreachable.
		// Keep pulling pages until the transcript overflows or runs out.
		if m.histMore && !m.loadingOlder && lipgloss.Height(m.transcript()) <= m.vp.Height {
			m.loadingOlder = true
			return m.fetchHistory(m.histCursor)
		}
	case dpMsg:
		sort.SliceStable(msg.dps, func(i, j int) bool {
			if msg.dps[i].Order != msg.dps[j].Order {
				return msg.dps[i].Order < msg.dps[j].Order
			}
			return msg.dps[i].Key < msg.dps[j].Key
		})
		m.dps = msg.dps
	case usageMsg:
		limit := m.state.Usage.ContextLimit
		m.state.Usage = msg.u
		if m.state.Usage.ContextLimit == 0 {
			m.state.Usage.ContextLimit = limit
		}
	case runStatusMsg:
		m.state.Apply(chat.Event{Type: "status", Status: msg.status})
		m.dirty = true
	case stationMsg:
		m.station = msg.s
	case chatErrMsg:
		m.localErr = msg.err.Error()
		m.compacting = false
	case chatNoticeMsg:
		m.state.Notice = msg.text
		m.compacting = false
		m.dirty = true
	case killedMsg:
		// Don't wait on opencode's turn-finished event: a force stop is for
		// when this client's idea of the run can't be trusted.
		m.state.Busy = false
		m.state.Notice = "agent killed"
		m.dirty = true

	case tea.MouseMsg:
		// Clicking a queued message removes it from the queue.
		if msg.Action == tea.MouseActionPress && msg.Button == tea.MouseButtonLeft {
			if i, ok := m.queuedAt(msg.Y); ok {
				m.removeQueued(i)
				return nil
			}
		}
		var cmd tea.Cmd
		m.vp, cmd = m.vp.Update(msg)
		m.stick = m.vp.AtBottom()
		return tea.Batch(cmd, m.loadOlder())

	case tea.KeyMsg:
		return m.key(msg)
	}
	return nil
}

// flush applies buffered events in one batch.
func (m *chatModel) flush() tea.Cmd {
	if len(m.pending) == 0 {
		return nil
	}
	wasBusy := m.state.Busy
	for _, e := range m.pending {
		m.state.Apply(e)
	}
	m.pending = nil
	m.dirty = true
	if wasBusy && !m.state.Busy {
		// Usage is pushed live; this refreshes the station's own status and
		// data points when a reply completes.
		return m.fetchTop()
	}
	return nil
}

// applyQueueFrame takes a {"type":"queue","items":[...]} snapshot of the
// server's queue, or an {"type":"inbox"} one of what opencode holds for the
// agent's next step, reporting false for any other frame.
func (m *chatModel) applyQueueFrame(frame []byte) bool {
	// The type first: queue items have numeric ids, inbox items string ones.
	var head struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(frame, &head) != nil {
		return false
	}
	if head.Type == "inbox" {
		var in struct {
			Items []struct {
				Text string `json:"text"`
			} `json:"items"`
		}
		if json.Unmarshal(frame, &in) != nil {
			return false
		}
		m.inbox = m.inbox[:0]
		for _, it := range in.Items {
			m.inbox = append(m.inbox, queued{text: it.Text, sent: true})
		}
		m.dirty = true
		return true
	}
	var f struct {
		Type  string `json:"type"`
		Items []struct {
			ID   uint   `json:"id"`
			Text string `json:"text"`
		} `json:"items"`
	}
	if head.Type != "queue" || json.Unmarshal(frame, &f) != nil {
		return false
	}
	m.queue = m.queue[:0]
	for _, it := range f.Items {
		m.queue = append(m.queue, queued{id: it.ID, text: it.Text})
	}
	m.dirty = true
	return true
}

// send hands text to the server's queue, which sends it straight away,
// even while a reply is running. While disconnected it's held here and handed over on
// reconnect.
func (m *chatModel) send(text string) tea.Cmd {
	m.state.Error = ""
	m.stick, m.dirty = true, true
	if m.status != "open" || !m.conn.Send(ws.Prompt(text)) {
		m.unsent = append(m.unsent, queued{text: text, local: true})
	}
	return nil
}

func (m *chatModel) sendUnsent() {
	var still []queued
	for _, q := range m.unsent {
		if !m.conn.Send(ws.Prompt(q.text)) {
			still = append(still, q)
		}
	}
	m.unsent = still
	m.dirty = true
}

// allQueued is everything shown as queued, in display order.
func (m *chatModel) allQueued() []queued {
	return append(append(append([]queued(nil), m.inbox...), m.queue...), m.unsent...)
}

// removeQueued drops allQueued()[i] — from the server's queue for every
// client on this station, or from the local unsent list. Hidden right away;
// the server's next snapshot confirms it (one already sent stays sent).
func (m *chatModel) removeQueued(i int) {
	if i < len(m.inbox) {
		m.state.Notice = "already sent: the agent picks it up at its next step"
		m.dirty = true
		return
	}
	i -= len(m.inbox)
	if i < len(m.queue) {
		q := m.queue[i]
		m.queue = append(m.queue[:i:i], m.queue[i+1:]...)
		m.conn.Send(ws.QueueRemove(q.id))
	} else if j := i - len(m.queue); j < len(m.unsent) {
		m.unsent = append(m.unsent[:j:j], m.unsent[j+1:]...)
	}
	m.state.Notice = "removed from the queue"
	m.dirty = true
}

// queuedAt maps a screen row to the queued message drawn there, if any.
func (m *chatModel) queuedAt(y int) (int, bool) {
	line := y - m.vpTop
	if line < 0 || line >= m.vp.Height {
		return 0, false
	}
	line += m.vp.YOffset
	for _, r := range m.queueRows {
		if line >= r.start && line < r.end {
			return r.idx, true
		}
	}
	return 0, false
}

func (m *chatModel) key(k tea.KeyMsg) tea.Cmd {
	s := k.String()
	m.localErr = ""
	if s != "tab" {
		m.tabBase = ""
	}

	if m.help {
		m.help = false // any key closes the command list
		return nil
	}
	if m.confirm != "" {
		switch s {
		case "y", "Y", "enter":
			what := m.confirm
			m.confirm = ""
			return m.runAction(what)
		default:
			m.confirm = ""
		}
		return nil
	}
	if m.menu {
		return m.menuKey(s)
	}
	if p := m.state.PendingPermission; p != nil {
		switch s {
		case "o", "y", "1":
			m.conn.Send(ws.PermissionReply(p.ID, "once"))
			m.state.PendingPermission = nil
		case "a", "2":
			m.conn.Send(ws.PermissionReply(p.ID, "always"))
			m.state.PendingPermission = nil
		case "r", "n", "3", "esc":
			m.conn.Send(ws.PermissionReply(p.ID, "reject"))
			m.state.PendingPermission = nil
		}
		m.dirty = true
		return nil
	}
	if q := m.state.PendingQuestion; q != nil {
		return m.questionKey(q, k)
	}
	// Selection first (typing or pasting over one deletes it), then paste
	// chips (a big paste collapses; a chip is deleted/stepped over whole).
	if cmd, done := m.selectionKey(k); done {
		return cmd
	}
	if cmd, done := m.pasteKey(k); done {
		return cmd
	}

	switch s {
	case "tab":
		m.completeSlash() // no-op unless a /command is being typed
		return nil
	case "esc":
		// Deliberately does nothing here: stopping a reply is the explicit
		// /stop command, so a stray Esc can't cancel work in progress.
		return nil
	case "ctrl+k":
		m.menu, m.menuCur = true, 0
		return nil
	case "ctrl+o":
		m.showTools = !m.showTools
		m.dirty = true
		return nil
	case "alt+c":
		if m.station.HasAction("compact") {
			return m.runAction("compact")
		}
	case "alt+r":
		if m.station.HasAction("reset") {
			m.confirm = "reset"
			return nil
		}
	case "alt+k":
		if m.station.HasAction("kill") {
			return m.kill()
		}
	case "alt+d":
		if m.station.HasAction("delete") {
			m.confirm = "delete"
			return nil
		}
	case "enter":
		text := strings.TrimSpace(m.expandPastes(m.ta.Value())) // chips back to the pasted text
		if text == "" {
			return nil
		}
		if cmd, ok := m.localCommand(strings.ToLower(text)); ok {
			m.ta.Reset()
			return cmd
		}
		if to, ok := slashCommands[strings.ToLower(text)]; ok {
			// A known /command is run locally, not sent to the model.
			m.ta.Reset()
			return func() tea.Msg { return navMsg{to} }
		}
		m.ta.Reset()
		return m.send(text)
	case "home", "end":
		// With text in the box these move the cursor to the start/end of the
		// line, as in any editor; only on an empty box do they scroll the
		// transcript to the top/bottom.
		if m.ta.Value() != "" {
			break
		}
		if s == "home" {
			m.vp.GotoTop()
		} else {
			m.vp.GotoBottom()
		}
		m.stick = m.vp.AtBottom()
		return m.loadOlder()
	case "up", "down":
		// Scroll the transcript unless there's a multi-line draft to move
		// around in. This is also the mouse wheel: the mouse is left to the
		// terminal (for native selection), which turns wheel turns into
		// up/down on our full screen (alternate scroll mode, see main).
		if m.ta.LineCount() > 1 {
			break
		}
		if s == "up" {
			m.vp.ScrollUp(arrowScroll)
		} else {
			m.vp.ScrollDown(arrowScroll)
		}
		m.stick = m.vp.AtBottom()
		return m.loadOlder()
	case "pgup", "pgdown", "ctrl+u", "ctrl+d":
		var cmd tea.Cmd
		switch s {
		case "ctrl+u":
			m.vp.HalfViewUp()
		case "ctrl+d":
			m.vp.HalfViewDown()
		default:
			m.vp, cmd = m.vp.Update(k)
		}
		m.stick = m.vp.AtBottom()
		return tea.Batch(cmd, m.loadOlder())
	}
	var cmd tea.Cmd
	m.ta, cmd = m.ta.Update(k)
	return cmd
}

var menuItems = []struct{ key, label string }{
	{"compact", "Compact context"},
	{"kill", "Kill agent (force stop)"},
	{"reset", "Reset session (clears history)"},
	{"delete", "Delete station"},
}

func (m *chatModel) menuKey(s string) tea.Cmd {
	switch s {
	case "esc", "ctrl+k", "q":
		m.menu = false
	case "up", "k":
		m.menuCur = (m.menuCur + len(menuItems) - 1) % len(menuItems)
	case "down", "j":
		m.menuCur = (m.menuCur + 1) % len(menuItems)
	case "enter":
		m.menu = false
		what := menuItems[m.menuCur].key
		if what == "reset" || what == "delete" {
			m.confirm = what
			return nil
		}
		if what == "kill" {
			return m.kill()
		}
		return m.runAction(what)
	}
	return nil
}

// kill force-stops the station's agent. Unlike /stop it doesn't check Busy:
// it's for when this client's idea of the run can't be trusted (a missed
// status event), which would otherwise leave a run unstoppable.
func (m *chatModel) kill() tea.Cmd {
	// The server empties its queue as part of the abort; clearing here too
	// just saves waiting for its snapshot.
	m.queue, m.unsent = nil, nil
	m.state.Notice = "killing…"
	m.dirty = true
	return m.runAction("kill")
}

func (m *chatModel) runAction(what string) tea.Cmd {
	c, id, gen := m.client, m.station.ID, m.gen
	fail := func(err error) tea.Msg { return chatErrMsg{gen, err} }
	switch what {
	case "abort":
		return func() tea.Msg {
			if err := c.AbortStation(id); err != nil {
				return fail(err)
			}
			return nil
		}
	case "kill":
		return func() tea.Msg {
			if err := c.AbortStation(id); err != nil {
				return fail(err)
			}
			return killedMsg{gen}
		}
	case "compact":
		if m.compacting {
			return nil // one at a time
		}
		m.compacting = true
		return func() tea.Msg {
			if err := c.CompactStation(id); err != nil {
				return fail(err)
			}
			return chatNoticeMsg{gen, "Conversation compacted"}
		}
	case "reset":
		return func() tea.Msg {
			s, err := c.ResetStation(id)
			if err != nil {
				return fail(err)
			}
			return resetDoneMsg{gen, s}
		}
	case "delete":
		return func() tea.Msg {
			if err := c.DeleteStation(id); err != nil {
				return fail(err)
			}
			return deletedMsg{id}
		}
	}
	return nil
}

type resetDoneMsg struct {
	gen int
	s   api.Station
}

// afterReset drops the old transcript and re-dials so the server resolves the
// station's new session on connect.
func (m *chatModel) afterReset(s api.Station) {
	m.station = s
	m.state = chat.New()
	m.pending, m.inbox, m.queue, m.unsent = nil, nil, nil, nil
	m.histCursor, m.histMore, m.anchor = "", false, false
	// An older page still in flight belongs to the old session.
	m.histSeq++
	m.loadingOlder = false
	m.dirty, m.stick = true, true
	m.conn.Reconnect()
}

func (m *chatModel) questionKey(q *chat.PendingQuestion, k tea.KeyMsg) tea.Cmd {
	s := k.String()
	if m.qTyping {
		switch s {
		case "enter":
			if v := strings.TrimSpace(m.qInput.Value()); v != "" {
				m.answerQuestion(q, []string{v})
			}
			return nil
		case "esc":
			m.qTyping = false
			m.qInput.Blur()
			return nil
		}
		var cmd tea.Cmd
		m.qInput, cmd = m.qInput.Update(k)
		return cmd
	}
	switch s {
	case "up", "k":
		m.qCur = max(0, m.qCur-1)
	case "down", "j":
		m.qCur = min(len(q.Options)-1, m.qCur+1)
	case " ":
		if q.Multiple {
			m.qSel[m.qCur] = !m.qSel[m.qCur]
		}
	case "enter":
		var picked []string
		if q.Multiple {
			for i, o := range q.Options {
				if m.qSel[i] {
					picked = append(picked, o.Label)
				}
			}
		}
		if len(picked) == 0 && m.qCur < len(q.Options) {
			picked = []string{q.Options[m.qCur].Label}
		}
		if len(picked) > 0 {
			m.answerQuestion(q, picked)
		}
	case "c", "tab":
		if q.Custom {
			m.qTyping = true
			return m.qInput.Focus()
		}
	case "esc":
		m.conn.Send(ws.QuestionReject(q.ID))
		m.resetQuestion()
	}
	return nil
}

// answerQuestion records the answer to the question showing and moves on to
// the next; once all are answered they go to the server together.
func (m *chatModel) answerQuestion(q *chat.PendingQuestion, answers []string) {
	all, done := q.Answer(answers)
	if !done {
		m.qCur, m.qSel, m.qTyping = 0, map[int]bool{}, false
		m.qInput.SetValue("")
		m.qInput.Blur()
		m.dirty = true
		return
	}
	m.conn.Send(ws.QuestionReply(q.ID, all))
	m.resetQuestion()
}

func (m *chatModel) resetQuestion() {
	m.state.PendingQuestion = nil
	m.qCur, m.qSel, m.qTyping = 0, map[int]bool{}, false
	m.qInput.SetValue("")
	m.qInput.Blur()
	m.dirty = true
}

// ---- rendering ----
//
// Visual language (see superbadger.ans): a navy page, dusty-blue chrome, and
// one cyan accent. Your messages are raised cyan-railed panels; the model's
// are flat, blue-railed text — so who said what is obvious at a glance.

func (m *chatModel) applyStyles() {
	s := m.st
	fg := fgStyle
	for _, st := range []*textarea.Style{&m.ta.FocusedStyle, &m.ta.BlurredStyle} {
		st.Base = lipgloss.NewStyle()
		st.CursorLine = lipgloss.NewStyle()
		st.CursorLineNumber = lipgloss.NewStyle()
		st.EndOfBuffer = lipgloss.NewStyle()
		st.Prompt = fg(s.T.Accent).Bold(true)
		st.Text = fg(s.T.Text)
		st.Placeholder = fg(s.T.Muted)
	}
	m.ta.Cursor.Style = fg(s.T.Accent)
	m.qInput.PromptStyle = fg(s.T.Accent)
	m.qInput.TextStyle = fg(s.T.Text)
}

func (m *chatModel) statusLabel() (string, lipgloss.Style) {
	switch {
	case !m.station.Reachable:
		return "unreachable", m.st.Danger
	case m.status != "open":
		return "reconnecting…", m.st.Muted
	case m.station.Status == "active":
		return "active", m.st.Success
	case m.station.Status == "error":
		return "error", m.st.Danger
	}
	return "idle", m.st.Soft
}

// hint is the key hint on the window's bottom edge. The chat leaves it empty:
// /help lists the keys instead (see keyHelp).
func (m *chatModel) hint() string { return "" }

func (m *chatModel) topBar() string {
	s := m.st
	name := chip(m.station.Name, s.T.Bg, m.station.Color)
	txt, style := m.statusLabel()
	parts := []string{name + "  " + style.Render("● "+txt)}

	metric := func(label, value string) string {
		return s.Muted.Render(label+" ") + s.Primary.Bold(true).Render(value)
	}
	if m.station.HasAction("tokens") {
		if ctx := m.state.Usage.Context(); ctx > 0 {
			v := api.FormatTokens(ctx)
			if lim := m.state.Usage.ContextLimit; lim > 0 {
				v += "/" + api.FormatTokens(lim)
			}
			parts = append(parts, metric("ctx", v))
		}
	}
	for _, d := range m.dps {
		if !d.ShowOnTopBar {
			continue
		}
		label := d.Label
		if label == "" {
			label = d.Key
		}
		parts = append(parts, metric(label, api.FormatValue(d.Value, d.Decimals)))
	}
	left := " " + strings.Join(parts, s.Border.Render("  │  "))
	right := s.Soft.Render(fmt.Sprintf("‹ %d/%d › ", m.pos[0]+1, m.pos[1]))
	gap := max(1, m.w-lipgloss.Width(left)-lipgloss.Width(right))
	line1 := left + strings.Repeat(" ", gap) + right

	var acts []string
	if m.station.HasAction("compact") && !m.compacting {
		acts = append(acts, "compact ⌥c")
	}
	if m.station.HasAction("reset") {
		acts = append(acts, "reset ⌥r")
	}
	// Second row: directory + enabled action buttons. No model/provider here
	// (wasted space), and the row is dropped entirely when there's nothing.
	var row2 []string
	if m.isCompacting() {
		// Shown regardless of the station's top-bar buttons: compaction is a
		// long silent wait on the server, so it must never go unannounced.
		row2 = append(row2, s.Primary.Bold(true).Render("◆ compacting…"))
	}
	if m.station.Directory != "" {
		row2 = append(row2, s.Muted.Render(m.station.Directory))
	}
	if len(acts) > 0 {
		row2 = append(row2, s.Soft.Render(strings.Join(acts, "  ")))
	}
	if m.station.HasAction("kill") {
		row2 = append(row2, s.Danger.Render("kill ⌥k"))
	}
	if m.station.HasAction("delete") {
		row2 = append(row2, s.Danger.Render("delete ⌥d"))
	}
	out := []string{line1}
	if len(row2) > 0 {
		out = append(out, truncate(" "+strings.Join(row2, "   "), m.w))
	}
	if !m.station.Reachable {
		out = append(out, " "+s.Danger.Render("the model behind this station isn't responding — is it running?"))
	}
	out = append(out, s.Border.Render(strings.Repeat("─", m.w)))
	return strings.Join(out, "\n")
}

func truncate(s string, w int) string {
	if lipgloss.Width(s) <= w {
		return s
	}
	return lipgloss.NewStyle().MaxWidth(w).Render(s)
}

// clip wraps s to w columns and keeps at most n lines, noting how many were
// cut. For text of unbounded length (a bash command awaiting permission, a
// server error) that would otherwise grow the bottom panel past the screen.
func clip(s string, w, n int) string {
	lines := strings.Split(lipgloss.NewStyle().Width(w).Render(clean(s)), "\n")
	if len(lines) > n {
		lines = append(lines[:n-1], fmt.Sprintf("… %d more lines", len(lines)-n+1))
	}
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " ")
	}
	return strings.Join(lines, "\n")
}

// clean replaces the characters lipgloss.Width under-counts but a terminal
// moves the cursor for: a tab jumps to the next tab stop and a carriage
// return back to column 0, so either can push a line past the edge or
// overwrite the rail.
func clean(s string) string {
	return strings.NewReplacer("\t", "    ", "\r", "").Replace(s)
}

// fit cuts a whole frame to w×h. Every part of the view is meant to size
// itself already; this is the backstop, because a frame taller or wider than
// the terminal makes it scroll, which tears the alt-screen layout and leaves
// the shell behind it showing through.
func fit(s string, w, h int) string {
	lines := strings.Split(s, "\n")
	if len(lines) > h {
		lines = lines[:h]
	}
	for i, l := range lines {
		lines[i] = truncate(l, w)
	}
	return strings.Join(lines, "\n")
}

// panelLine renders one row of a raised panel: rail + text on the panel
// background, padded to the full width. Each segment carries its own
// background because a nested reset would otherwise punch holes in the fill.
func (m *chatModel) panelLine(rail, text string) string {
	t := m.st.T
	seg := func(txt, fg string) string {
		st := fgStyle(fg)
		if t.Panel != "" { // the terminal theme has no panel: just the rail
			st = st.Background(lipgloss.Color(t.Panel))
		}
		return st.Render(txt)
	}
	pad := max(0, m.w-1-lipgloss.Width(rail)-lipgloss.Width(text))
	return " " + seg(rail, t.Accent) + seg(text+strings.Repeat(" ", pad), t.Text)
}

func (m *chatModel) transcript() string {
	tw := max(10, m.w-6)
	wrap := lipgloss.NewStyle().Width(tw)
	var b strings.Builder
	for _, t := range m.state.Turns {
		if t.Marker() {
			// Compaction markers and synthetic turns ("context carried
			// over"): one dim line each, not a message. A running
			// compaction is shown by the compacting line below instead.
			for _, id := range t.PartOrder {
				if p := t.Parts[id]; p != nil && p.Text != "" && p.Status != "running" {
					b.WriteString(" " + m.st.Muted.Render("◆ "+p.Text) + "\n\n")
				}
			}
			continue
		}
		if len(t.PartOrder) == 0 && t.Error == "" {
			continue
		}
		if t.Role == "assistant" {
			b.WriteString(m.assistantTurn(t, wrap) + "\n\n")
		} else {
			// Messages the server queue sent together arrive as one user
			// message with a text part each — shown apart, as they were typed.
			for _, id := range t.PartOrder {
				if p := t.Parts[id]; p != nil && p.Kind == chat.KindText && p.Text != "" {
					b.WriteString(m.userBlock(p.Text, wrap) + "\n\n")
				}
			}
		}
	}
	m.queueRows = m.queueRows[:0]
	for i, q := range m.allQueued() {
		label := "❯ you · queued · click to remove"
		if q.local {
			label = "❯ you · waiting for connection · click to remove"
		} else if q.sent {
			label = "❯ you · sent · waiting for the agent"
		}
		block := m.userBlockLabeled(label, q.text, wrap)
		start := strings.Count(b.String(), "\n")
		m.queueRows = append(m.queueRows, queueRow{start, start + lipgloss.Height(block), i})
		b.WriteString(block + "\n\n")
	}
	// Compacting replaces the sailing line: an auto-compaction's empty reply
	// otherwise looks just like a reply that hasn't started thinking yet.
	if m.isCompacting() {
		dots := strings.Repeat(".", int(time.Now().UnixMilli()/400%4))
		b.WriteString(" " + m.st.Primary.Render("◆ ") + m.st.Text.Render("compacting") + m.st.Muted.Render(dots+"  summarizing older messages to free up context") + "\n")
	} else if thinking(m.state.Turns, m.state.Busy) {
		now := time.Now()
		wake := m.st.Soft.Render(sprayDots(now))
		b.WriteString(" " + m.st.Primary.Render("◆ ") + m.st.Muted.Italic(true).Render(sailWord(now)) + " " + wake + "\n")
	}
	if b.Len() == 0 {
		b.WriteString("\n " + m.st.Muted.Render("nothing here yet — say something."))
	}
	return b.String()
}

// isCompacting covers both a compaction this view started (/compact, ⌥c)
// and any the server reports (compaction events, or a running compaction in
// history), whoever started it.
func (m *chatModel) isCompacting() bool {
	return m.compacting || m.state.Compacting
}

// userBlock is "my" text: a full-width raised panel with a cyan rail.
func (m *chatModel) userBlock(text string, wrap lipgloss.Style) string {
	return m.userBlockLabeled("❯ you", text, wrap)
}

func (m *chatModel) userBlockLabeled(label, text string, wrap lipgloss.Style) string {
	blank := m.panelLine("▎", "")
	lines := []string{blank, m.panelLine("▎ ", lipgloss.NewStyle().Bold(true).Render(label))}
	for _, l := range strings.Split(wrap.Render(text), "\n") {
		lines = append(lines, m.panelLine("▎   ", strings.TrimRight(l, " ")))
	}
	return strings.Join(append(lines, blank), "\n")
}

// assistantTurn is the model's text: no panel, a dim blue rail, its own name
// as the header.
func (m *chatModel) assistantTurn(t *chat.Turn, wrap lipgloss.Style) string {
	s := m.st
	rail := s.Border.Render("▏") + " "
	head := " " + s.Soft.Bold(true).Render("◆ "+m.station.Name)
	out := []string{head}
	for _, id := range t.PartOrder {
		r := m.renderPart(t.Parts[id], wrap)
		if r == "" {
			continue
		}
		for _, l := range strings.Split(r, "\n") {
			out = append(out, " "+rail+l)
		}
	}
	// A failed step's error, in place: the banner only holds the latest.
	if t.Error != "" && t.Finish != "aborted" {
		for _, l := range strings.Split(wrap.Render("✗ "+clean(t.Error)), "\n") {
			out = append(out, " "+rail+s.Danger.Render(strings.TrimRight(l, " ")))
		}
	}
	return strings.Join(out, "\n")
}

func (m *chatModel) renderPart(p *chat.Part, wrap lipgloss.Style) string {
	if p == nil {
		return ""
	}
	tw := max(10, m.w-6)
	switch p.Kind {
	case chat.KindText:
		return m.renderText(p.Text, wrap)
	case chat.KindReasoning:
		if !m.showThink {
			return m.st.Muted.Render("· thinking  (/show to expand)")
		}
		return m.st.Soft.Italic(true).Render(wrap.Render(p.Text))
	case chat.KindTool:
		icon := map[string]string{"pending": "○", "running": "◔", "completed": "●", "error": "✗"}[p.Status]
		st := m.st.Soft
		if p.Status == "error" {
			st = m.st.Danger
		}
		head := st.Render(icon+" "+p.Tool) + " " + m.st.Muted.Render(p.Title)
		out := truncate(head, tw)
		// A bash call's title is only its description, so show the command
		// itself too, whether or not tool output is shown.
		if in, _ := p.Input.(map[string]any); p.Tool == "bash" && in != nil {
			if cmd, _ := in["command"].(string); cmd != "" {
				lines := strings.Split(strings.TrimRight(clean(cmd), "\n"), "\n")
				if len(lines) > 4 {
					lines = append(lines[:4], fmt.Sprintf("… %d more lines", len(lines)-4))
				}
				for i, l := range lines {
					prefix := "  "
					if i == 0 {
						prefix = "$ "
					}
					out += "\n  " + m.st.Text.Render(truncate(prefix+l, tw-2))
				}
			}
		}
		if !m.showTools {
			return out
		}
		body := p.Output
		if p.Error != "" {
			body = p.Error
		}
		if body != "" {
			lines := strings.Split(strings.TrimRight(clean(body), "\n"), "\n")
			if len(lines) > 8 {
				lines = append(lines[:8], fmt.Sprintf("… %d more lines", len(lines)-8))
			}
			for i, l := range lines {
				lines[i] = "  " + m.st.Muted.Render(truncate(l, tw-2))
			}
			out += "\n" + strings.Join(lines, "\n")
		}
		return out
	case chat.KindStepFinish:
		switch {
		case p.Ctx > 0:
			// The same basis as the top bar's ctx, so the two agree; thinking
			// tokens are billed for the step but aren't part of the context,
			// so they're shown separately rather than folded into one number.
			line := fmt.Sprintf("╌ step done · %s context", api.FormatTokens(p.Ctx))
			if p.Reasoning > 0 {
				line += fmt.Sprintf(" · %s thinking", api.FormatTokens(p.Reasoning))
			}
			return m.st.Muted.Render(line)
		case p.Tokens > 0: // a server that only reports a total
			return m.st.Muted.Render(fmt.Sprintf("╌ step done · %s tokens", api.FormatTokens(p.Tokens)))
		}
		return ""
	case chat.KindFile:
		return m.st.Soft.Render("◇ " + p.Text)
	case chat.KindSubtask:
		return m.st.Soft.Render("⇢ " + p.Text)
	case chat.KindNotice:
		return m.st.Muted.Render(p.Text)
	}
	return ""
}

// renderText does just enough markdown for a terminal: fenced code blocks
// get the theme's code background, headings lose their #s and go bold in
// the accent colour; everything else is wrapped text with its inline
// `code`, **bold**, *italic* and ~~strike~~ styled (see inline.go).
func (m *chatModel) renderText(text string, wrap lipgloss.Style) string {
	var out, plain []string
	inCode := false
	flush := func() {
		if len(plain) > 0 {
			out = append(out, wrap.Render(strings.Join(plain, "\n")))
			plain = nil
		}
	}
	tw := max(10, m.w-6)
	lines := strings.Split(text, "\n")
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			flush()
			inCode = !inCode
			continue
		}
		// A table mid-stream stays plain text until its |---| separator
		// line arrives, then becomes a grid (see table.go).
		if !inCode && i+1 < len(lines) && isTableStart(line, lines[i+1]) {
			flush()
			var grid string
			grid, i = m.parseTable(lines, i, tw)
			out = append(out, grid)
			i--
			continue
		}
		if !inCode {
			if h, ok := headingText(line); ok {
				flush()
				out = append(out, wrap.Render(m.st.Sel.Render(h)))
				continue
			}
		}
		if inCode {
			l := truncate(" "+line, tw)
			out = append(out, m.st.Code.Render(l+strings.Repeat(" ", max(0, tw-lipgloss.Width(l)))))
		} else {
			plain = append(plain, m.renderInline(line))
		}
	}
	flush()
	return strings.Join(out, "\n")
}

// headingText returns an ATX heading's text ("## Title" -> "Title"), with
// any closing #s and **bold** markers dropped. "#tag" (no space) isn't one.
func headingText(line string) (string, bool) {
	t := strings.TrimSpace(line)
	n := 0
	for n < len(t) && t[n] == '#' {
		n++
	}
	if n == 0 || n > 6 || (n < len(t) && t[n] != ' ' && t[n] != '\t') {
		return "", false
	}
	h := strings.TrimSpace(strings.TrimRight(strings.TrimSpace(t[n:]), "#"))
	return cellText(h), true
}

func (m *chatModel) bottom() string {
	s := m.st
	var lines []string
	if m.state.Notice != "" {
		lines = append(lines, s.Soft.PaddingLeft(1).Render(clip(m.state.Notice, m.w-2, 3)))
	}
	if e := m.state.Error; e != "" {
		lines = append(lines, s.Danger.PaddingLeft(1).Render(clip("error: "+e, m.w-2, 3)))
	}
	if m.localErr != "" {
		lines = append(lines, s.Danger.PaddingLeft(1).Render(clip(m.localErr, m.w-2, 3)))
	}
	iw := max(10, m.w-4)
	wrap := lipgloss.NewStyle().Width(iw)
	var panel []string
	color := s.T.Accent
	switch {
	case m.help:
		w := 0
		for _, c := range commandHelp {
			w = max(w, len(c.cmd))
		}
		// The close hint shares the title row so the whole list fits a
		// 30-row terminal.
		title, closer := s.Primary.Bold(true).Render("commands"), s.Muted.Render("any key to close")
		panel = append(panel, title+strings.Repeat(" ", max(2, iw-lipgloss.Width(title)-lipgloss.Width(closer)))+closer)
		for _, c := range commandHelp {
			panel = append(panel, s.Primary.Render(c.cmd)+strings.Repeat(" ", w-len(c.cmd)+2)+s.Soft.Render(c.desc))
		}
		panel = append(panel, "", s.Primary.Bold(true).Render("keys"))
		panel = append(panel, m.keyGrid(iw)...)
	case m.confirm != "":
		color = s.T.Danger
		panel = append(panel, s.Danger.Render(fmt.Sprintf("%s this station? (y/N)", strings.Title(m.confirm)))) //nolint:staticcheck
	case m.menu:
		for i, it := range menuItems {
			cur, line := "  ", it.label
			if i == m.menuCur {
				cur, line = s.Primary.Render("▸ "), s.Sel.Render(it.label)
			}
			panel = append(panel, cur+line)
		}
		panel = append(panel, s.Muted.Render("enter select · esc close"))
	case m.state.PendingPermission != nil:
		color = s.T.Danger
		p := m.state.PendingPermission
		panel = append(panel,
			s.Danger.Bold(true).Render("permission requested  ")+s.Bold.Render(p.Permission),
			s.Muted.Render(clip(strings.Join(p.Patterns, ", "), iw, 6)),
			"",
			s.Primary.Render("[o]")+" allow once   "+s.Primary.Render("[a]")+" always allow   "+s.Danger.Render("[r]")+" reject")
	case m.state.PendingQuestion != nil:
		q := m.state.PendingQuestion
		header := q.Header
		if n := q.Count(); n > 1 {
			header = strings.TrimSpace(fmt.Sprintf("%s  (%d/%d)", header, q.Index()+1, n))
		}
		if header != "" {
			panel = append(panel, s.Primary.Bold(true).Render(header))
		}
		panel = append(panel, wrap.Render(q.Question), "")
		for i, o := range q.Options {
			cur, mark := "  ", ""
			if q.Multiple {
				mark = "[ ] "
				if m.qSel[i] {
					mark = "[x] "
				}
			}
			line := mark + o.Label
			if i == m.qCur {
				cur, line = s.Primary.Render("▸ "), s.Sel.Render(line)
			}
			if o.Description != "" {
				line += "  " + s.Muted.Render(o.Description)
			}
			panel = append(panel, cur+line)
		}
		hint := "↑/↓ move · enter answer · esc reject"
		if q.Multiple {
			hint = "space toggle · " + hint
		}
		if q.Custom {
			hint += " · c other"
		}
		if m.qTyping {
			panel = append(panel, m.qInput.View())
			hint = "enter send · esc back"
		}
		panel = append(panel, "", s.Muted.Render(hint))
	default:
		lines = append(lines, box(m.inputView(), m.w, s.T.Accent), m.modeLine())
		return strings.Join(lines, "\n")
	}
	lines = append(lines, box(strings.Join(panel, "\n"), m.w, color), m.modeLine())
	return strings.Join(lines, "\n")
}

// modeLine sits under the message box: whether this station is in auto mode
// (the server compacts and continues by itself when a reply runs out of
// context) or normal mode (it stops on the error). The explanation is
// dropped on terminals too narrow for it rather than wrapping.
func (m *chatModel) modeLine() string {
	s := m.st
	if !m.station.AutoMode {
		return s.Muted.PaddingLeft(1).Render("○ normal mode")
	}
	label := s.Success.PaddingLeft(1).Render("● auto mode")
	const why = " · compacts and continues at the context limit"
	if lipgloss.Width(label)+len(why) <= m.w {
		label += s.Muted.Render(why)
	}
	return label
}

func (m *chatModel) View() string {
	top, bottom := m.topBar(), m.bottom()
	m.vp.Width = m.w
	m.vp.Height = max(1, m.h-lipgloss.Height(top)-lipgloss.Height(bottom))
	m.vpTop = lipgloss.Height(top)
	if m.dirty {
		// After an older page is prepended, shift the offset by however many
		// lines it added so the lines being read stay put instead of the view
		// jumping to the new top.
		before, off := m.vp.TotalLineCount(), m.vp.YOffset
		m.vp.SetContent(m.transcript())
		m.dirty = false
		if m.anchor {
			m.anchor = false
			m.vp.SetYOffset(off + m.vp.TotalLineCount() - before)
		}
		if m.stick {
			m.vp.GotoBottom()
		}
	}
	return fit(top+"\n"+m.vp.View()+"\n"+bottom, m.w, m.h)
}

// slashCommands are typed into the message box and handled locally. Anything
// else starting with "/" is sent to the model like normal text.
// localCommand runs the /commands that act on this chat itself. ok is false
// for anything else, which falls through to the navigation commands and then
// to being sent to the model as ordinary text.
func (m *chatModel) localCommand(text string) (cmd tea.Cmd, ok bool) {
	if text == "/unqueue" || strings.HasPrefix(text, "/unqueue ") {
		return nil, m.unqueue(strings.TrimSpace(strings.TrimPrefix(text, "/unqueue")))
	}
	switch text {
	case "/help":
		m.help = true
		return nil, true
	case "/compact":
		if m.state.Busy {
			// Folding history into a summary while a reply is streaming would
			// race the reply; make the user stop it (or wait) first.
			m.state.Notice = "a reply is running — wait for it, or /stop it, then /compact"
			return nil, true
		}
		if m.compacting {
			m.state.Notice = "already compacting"
			return nil, true
		}
		m.state.Notice = "compacting…"
		return m.runAction("compact"), true
	case "/show":
		m.showThink = !m.showThink
		m.dirty = true
		if m.showThink {
			m.state.Notice = "thinking shown"
		} else {
			m.state.Notice = "thinking hidden"
		}
		return nil, true
	case "/reset":
		// Same y/n confirm as alt+r and the ^k menu: it throws away the
		// session's history, so a typo shouldn't be enough.
		m.confirm = "reset"
		return nil, true
	case "/stop":
		// Stop drops the follow-ups queued behind the reply too — the server
		// clears its queue as part of the abort, for every client.
		queued := len(m.allQueued())
		m.queue, m.unsent = nil, nil
		m.dirty = true
		switch {
		case m.state.Busy:
			m.state.Notice = "stopping…"
			return m.runAction("abort"), true
		case queued > 0:
			m.state.Notice = "cleared the queued messages"
			return m.runAction("abort"), true
		default:
			m.state.Notice = "nothing to stop (/kill force-stops the agent anyway)"
		}
		return nil, true
	case "/kill":
		return m.kill(), true
	}
	return nil, false
}

// unqueue handles "/unqueue [n]": drops the nth queued message (1 = the
// oldest), or the newest with no n — the keyboard route to what clicking a
// queued block does, for terminals where clicks don't get through. Always
// reports ok: anything starting with /unqueue is meant for this.
func (m *chatModel) unqueue(arg string) bool {
	all := m.allQueued()
	if len(all) == 0 {
		m.state.Notice = "nothing queued"
		return true
	}
	i := len(all) - 1
	if arg != "" {
		n, err := strconv.Atoi(arg)
		if err != nil || n < 1 || n > len(all) {
			m.state.Notice = fmt.Sprintf("/unqueue takes 1–%d", len(all))
			return true
		}
		i = n - 1
	}
	m.removeQueued(i)
	return true
}

// commandHelp is what /help lists — every typed command, in the order shown.
// (TestHelpListsEveryCommand keeps it in step with the commands that exist.)
var commandHelp = []struct{ cmd, desc string }{
	{"/help", "show this list"},
	{"/stop", "cancel the running reply (and drop messages queued behind it)"},
	{"/unqueue", "drop a queued message: /unqueue N (1 = oldest), or the newest; clicking one works too"},
	{"/kill", "force-stop the agent, even if this client didn't start the run"},
	{"/compact", "summarize older messages to free up context"},
	{"/show", "hide or show the model's thinking (shown by default)"},
	{"/reset", "clear this station's session and start fresh"},
	{"/settings", "open settings"},
	{"/stations", "pick or create a station"},
	{"/station", "settings for this station"},
	{"/splash", "replay the title screen"},
	{"/quit", "quit (also /exit)"},
}

// keyHelp is the keyboard half of /help (the window's bottom edge used to
// carry these as a hint line).
var keyHelp = []struct{ key, desc string }{
	{"ctrl+s", "pick or create a station"},
	{"ctrl+p/n", "prev/next station (or ←/→)"},
	{"ctrl+k", "station actions menu"},
	{"ctrl+e", "settings for this station"},
	{"ctrl+g", "settings"},
	{"ctrl+o", "show or hide tool calls"},
	{"alt+c/r/k/d", "compact · reset · kill · delete"},
	{"alt+enter", "newline (also ctrl+j)"},
	{"↑/↓ · wheel", "scroll (pgup/pgdn, ctrl+u/d for more)"},
	{"home/end", "top/bottom (empty box)"},
	{"tab", "complete a /command"},
	{"shift+arrows", "select in the box (ctrl+shift+←/→ by word)"},
	{"ctrl+a", "select the whole box"},
	{"ctrl+shift+c", "copy the box selection (ctrl+x cuts)"},
	{"ctrl+q", "quit (also ctrl+c)"},
}

// keyGrid lays keyHelp out in as many columns as fit in width w, filling
// down each column first.
func (m *chatModel) keyGrid(w int) []string {
	s := m.st
	kw, cw := 0, 0
	for _, k := range keyHelp {
		kw = max(kw, lipgloss.Width(k.key))
	}
	for _, k := range keyHelp {
		cw = max(cw, kw+2+lipgloss.Width(k.desc))
	}
	const gap = 4
	cols := max(1, min(len(keyHelp), (w+gap)/(cw+gap)))
	rows := (len(keyHelp) + cols - 1) / cols
	out := make([]string, rows)
	for i, k := range keyHelp {
		cell := s.Primary.Render(k.key) + strings.Repeat(" ", kw-lipgloss.Width(k.key)+2) + s.Soft.Render(k.desc)
		r := i % rows
		if i >= rows { // not the first column: pad the row out to this column
			out[r] += strings.Repeat(" ", max(0, (i/rows)*(cw+gap)-lipgloss.Width(out[r])))
		}
		out[r] += cell
	}
	return out
}

var slashCommands = map[string]string{
	"/splash":   "splash",
	"/settings": "settings",
	"/stations": "picker",
	"/station":  "stationsettings",
	"/quit":     "quit",
	"/exit":     "quit",
}

// ---- /command completion ----

// slashCandidates lists every typed command that Tab can complete to, in the
// order /help shows them (plus the /exit alias).
func slashCandidates() []string {
	out := make([]string, 0, len(commandHelp)+1)
	for _, c := range commandHelp {
		out = append(out, c.cmd)
	}
	return append(out, "/exit")
}

// slashMatches returns the commands that start with typed and are longer than
// it (case-insensitively). A complete command has nothing left to offer.
func slashMatches(typed string) []string {
	if !strings.HasPrefix(typed, "/") || strings.ContainsAny(typed, " \t\n") {
		return nil
	}
	low := strings.ToLower(typed)
	var out []string
	for _, c := range slashCandidates() {
		if len(c) > len(low) && strings.HasPrefix(c, low) {
			out = append(out, c)
		}
	}
	return out
}

// cursorAtEnd reports whether the cursor is at the end of a single-line input.
func (m *chatModel) cursorAtEnd() bool {
	v := m.ta.Value()
	return m.ta.Line() == 0 && !strings.Contains(v, "\n") &&
		m.ta.LineInfo().CharOffset == len([]rune(v))
}

// ghost is the dim completion shown after what has been typed: the rest of
// the first matching command. Empty when there is nothing to suggest.
func (m *chatModel) ghost() string {
	v := m.ta.Value()
	if ms := slashMatches(v); len(ms) > 0 && m.cursorAtEnd() {
		return ms[0][len(v):]
	}
	return ""
}

// completeSlash is Tab: it fills in the ghost, and pressing Tab again cycles
// through the other matches for what was originally typed.
func (m *chatModel) completeSlash() bool {
	v := m.ta.Value()
	base := v
	cycling := m.tabBase != "" && v == m.tabLast
	if cycling {
		base = m.tabBase
	} else if !m.cursorAtEnd() {
		return false
	}
	ms := slashMatches(base)
	if len(ms) == 0 {
		return false
	}
	if cycling {
		m.tabIdx++
	} else {
		m.tabBase, m.tabIdx = v, 0
	}
	choice := ms[m.tabIdx%len(ms)]
	m.ta.SetValue(choice)
	m.tabLast = choice
	return true
}

// inputView is the message box, with the ghost completion drawn after the
// typed text. The textarea has no notion of ghost text, so the first line is
// drawn here (cursor on the first ghost character) and the rest is its own.
func (m *chatModel) inputView() string {
	if m.hasSelection() || m.hasChips() {
		return m.drawInput()
	}
	view := m.ta.View()
	g := m.ghost()
	if g == "" {
		return view
	}
	s := m.st
	lines := strings.Split(view, "\n")
	width := lipgloss.Width(lines[0])
	rs := []rune(g)
	cursor := s.filled(string(rs[0]), s.T.Accent)
	first := s.Primary.Bold(true).Render("❯ ") + s.Text.Render(m.ta.Value()) + cursor + s.Muted.Render(string(rs[1:]))
	if pad := width - lipgloss.Width(first); pad > 0 {
		first += strings.Repeat(" ", pad)
	}
	lines[0] = first
	return strings.Join(lines, "\n")
}
