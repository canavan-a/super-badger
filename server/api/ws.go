package api

import (
	"context"
	"log"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"

	"main/database"
	"main/notify"
	"main/opencode"
	"main/station"
)

// No auth yet (see README) and this is a local dev tool, so any origin is
// accepted — matches the blanket CORS policy already set for the REST API.
var wsUpgrader = websocket.Upgrader{
	CheckOrigin: func(r *http.Request) bool { return true },
}

// Keepalive for both sockets. A phone that changes network or sleeps can
// leave a connection half-open: neither end gets a close, the client keeps
// showing it as open and nothing ever arrives again. The ping frame lets this
// side notice (client libraries answer pings with pongs on their own, and the
// read deadline fails the reader once they stop). JavaScript can't see ping
// frames, so a {"type":"heartbeat"} text frame rides along for the app's own
// watchdog (see useStationChat and BackgroundMonitorService), which
// reconnects after a long enough silence. Clients ignore the unknown type.
//
// The station socket is only open while its chat screen is in front of
// someone, so it can afford a quick 20s beat. The notifications socket is
// held open all day by the Android background service, where every frame
// wakes the cellular radio — 60s still sits under typical carrier NAT idle
// timeouts without keeping the radio up most of the time.
const (
	wsStationHeartbeat       = 20 * time.Second
	wsNotificationsHeartbeat = 60 * time.Second
	// Generous: a single frame can carry a multi-MB tool output, and a slow
	// cellular link must not be mistaken for a dead client. Dead clients
	// are caught by the pong deadline instead.
	wsWriteWait = 30 * time.Second
)

var wsHeartbeat = gin.H{"type": "heartbeat"}

// armKeepalive must run before the connection's reader goroutine starts.
// Three missed pongs fail the reader. It returns a func the reader calls
// before each read: pongs are only processed while a read is in progress,
// so a reader that spent a while handling the last message (stationWS waits
// on opencode for permission/question replies) would otherwise come back to
// an already-expired deadline and fail on the spot.
func armKeepalive(conn *websocket.Conn, interval time.Duration) (beforeRead func()) {
	pongWait := 3 * interval
	extend := func() error { return conn.SetReadDeadline(time.Now().Add(pongWait)) }
	_ = extend()
	conn.SetPongHandler(func(string) error { return extend() })
	return func() { _ = extend() }
}

// wsWrite bounds every write, so a client that stopped reading can't block
// the writer loop forever once the socket buffer fills.
func wsWrite(conn *websocket.Conn, v any) error {
	_ = conn.SetWriteDeadline(time.Now().Add(wsWriteWait))
	return conn.WriteJSON(v)
}

func wsSendHeartbeat(conn *websocket.Conn) error {
	if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(wsWriteWait)); err != nil {
		return err
	}
	return wsWrite(conn, wsHeartbeat)
}

// wsClientMessage is what the app sends over a station's WebSocket:
// {"type":"prompt","text":"...","files":[{data,mime,name}]} to queue a
// message (sent right away, even mid-reply — see station.Service.Enqueue;
// files are base64 images, for a model that takes image input),
// {"type":"queue_remove","id":N} to drop a queued one,
// {"type":"permission_reply","request_id":"...","reply":"once"|"always"|"reject"}
// to answer a pending tool-permission request, or
// {"type":"question_reply","request_id":"...","answers":[["label"]]} /
// {"type":"question_reject","request_id":"..."} to answer opencode's
// separate AskUserQuestion-style question mechanism (see question.asked
// events — without a reply, opencode pauses that session's agent loop the
// same way an unanswered permission does), or
// {"type":"job_cancel","request_id":"<job ID>"} to stop one of the session's
// background jobs (see the jobs event). Everything else on the wire
// flows server -> client (opencode.Event JSON, forwarded as-is from the
// shared EventBroker).
type wsClientMessage struct {
	Type      string                `json:"type"`
	Text      string                `json:"text"`
	ID        uint                  `json:"id"`
	RequestID string                `json:"request_id"`
	Reply     string                `json:"reply"`
	Answers   [][]string            `json:"answers"`
	Files     []opencode.PromptFile `json:"files"`
}

// stationWS is one persistent, bidirectional connection per Station: the app
// sends {"type":"prompt","text":"..."} to start a reply, and receives every
// opencode event for that Station's session (message.part.updated as
// reasoning/text streams in, message.updated on completion) as it happens —
// this is what lets the chat UI show live streaming instead of blocking on
// one long HTTP call (see opencode.EventBroker for why one shared upstream
// connection to opencode backs every station's socket).
func stationWS(svc *station.Service, broker *opencode.EventBroker) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := parseID(c)
		if !ok {
			return
		}
		st, err := svc.Get(id)
		if err != nil {
			c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
			return
		}
		if st.OpencodeSessionID == "" {
			// No session yet (opencode was down at create, or the opencode 2
			// cutover cleared it): start one now.
			if st, err = svc.EnsureSession(c.Request.Context(), id); err != nil {
				c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
				return
			}
		}

		conn, err := wsUpgrader.Upgrade(c.Writer, c.Request, nil)
		if err != nil {
			return
		}
		defer conn.Close()

		// gorilla/websocket connections aren't safe for concurrent writes,
		// so every write — forwarded opencode events and our own
		// error/notice messages alike — goes through this channel to a
		// single writer (the loop below), never conn.WriteJSON called
		// directly from more than one goroutine.
		writes := make(chan any, 16)

		// The station's own feed: queue snapshots, errors/notices from
		// sending the queue, and station.SessionChanged when that send had to
		// replace an expired session — without following that, a station
		// whose opencode session went stale (e.g. opencode itself restarted,
		// which drops all sessions from memory — confirmed live) would stay
		// subscribed to a dead session forever. Subscribed before the
		// snapshot below so no change can slip in between.
		stationMsgs, unsubscribeStation := svc.SubscribeStation(id)
		defer unsubscribeStation()
		done := make(chan struct{})

		beforeRead := armKeepalive(conn, wsStationHeartbeat)
		heartbeat := time.NewTicker(wsStationHeartbeat)
		defer heartbeat.Stop()

		// Reads run on their own goroutine so a slow/blocked write below
		// never stalls picking up the next incoming prompt.
		go func() {
			defer close(done)
			for {
				var msg wsClientMessage
				beforeRead()
				if err := conn.ReadJSON(&msg); err != nil {
					return
				}
				sendErr := func(source string, err error) {
					log.Printf("[station %d] %s error: %v", id, source, err)
					select {
					case writes <- gin.H{"type": "error", "error": err.Error()}:
					case <-done:
					}
				}
				switch {
				case msg.Type == "prompt" && (msg.Text != "" || len(msg.Files) > 0):
					if err := svc.EnqueueFiles(id, msg.Text, msg.Files); err != nil {
						sendErr("prompt", err)
					}
				case msg.Type == "queue_remove" && msg.ID != 0:
					if err := svc.RemoveQueued(id, msg.ID); err != nil {
						sendErr("queue_remove", err)
					}
				case msg.Type == "permission_reply" && msg.RequestID != "" && msg.Reply != "":
					if err := svc.ReplyPermission(c.Request.Context(), id, msg.RequestID, msg.Reply); err != nil {
						sendErr("permission_reply", err)
					}
				case msg.Type == "question_reply" && msg.RequestID != "":
					if err := svc.ReplyQuestion(c.Request.Context(), id, msg.RequestID, msg.Answers); err != nil {
						sendErr("question_reply", err)
					}
				case msg.Type == "question_reject" && msg.RequestID != "":
					if err := svc.RejectQuestion(c.Request.Context(), id, msg.RequestID); err != nil {
						sendErr("question_reject", err)
					}
				case msg.Type == "job_cancel" && msg.RequestID != "":
					st, err := svc.Get(id)
					if err == nil {
						err = broker.CancelJob(c.Request.Context(), st.OpencodeSessionID, msg.RequestID)
					}
					if err != nil {
						sendErr("job_cancel", err)
					}
				}
			}
		}()

		sessionID := st.OpencodeSessionID
		events, unsubscribe := broker.Subscribe(sessionID)

		// A permission can already be pending before this socket ever
		// connects (e.g. asked while the app was closed, or the page was
		// refreshed with one outstanding) — the live subscription above only
		// sees events from this point forward, so without this a client
		// could be stuck waiting on a request it will never be shown.
		if pending, err := svc.PendingPermissions(c.Request.Context(), id); err == nil {
			for _, evt := range pending {
				select {
				case writes <- evt:
				default:
				}
			}
		}
		// Same reconnect-strand fix, for opencode's separate question
		// mechanism (see station.Service.PendingQuestions).
		if pending, err := svc.PendingQuestions(c.Request.Context(), id); err == nil {
			for _, evt := range pending {
				select {
				case writes <- evt:
				default:
				}
			}
		}

		// Same idea for whether a reply is running: a client that was
		// disconnected (app backgrounded) when one finished never saw the
		// end of it, and would otherwise keep spinning/queueing forever.
		// Shaped like opencode's own session.status event so the app's
		// reducer handles it the same way as a live one.
		if sid, status, err := svc.SessionStatus(c.Request.Context(), id); err == nil && sid != "" {
			select {
			case writes <- opencode.Event{Type: "status", SessionID: sid, Status: status}:
			default:
			}
		} else if err != nil {
			log.Printf("[station %d] session status: %v", id, err)
		}

		// The context gauge, without waiting for the next step to finish.
		if u, err := svc.TokenUsage(c.Request.Context(), id); err == nil {
			select {
			case writes <- u:
			default:
			}
		}

		// The queue as it stands right now; every change after this
		// arrives through stationMsgs.
		if q, err := svc.Queue(id); err == nil {
			select {
			case writes <- q:
			default:
			}
		}
		// And what opencode holds for the agent's next step: sent while it
		// was busy, not in the transcript yet. Changes arrive as inbox events.
		select {
		case writes <- broker.Inbox(sessionID):
		default:
		}
		// The session's background jobs; changes arrive as jobs events.
		select {
		case writes <- broker.Jobs(c.Request.Context(), sessionID):
		default:
		}

		for {
			select {
			case <-done:
				unsubscribe()
				return
			case m := <-stationMsgs:
				if changed, ok := m.(station.SessionChanged); ok {
					unsubscribe()
					sessionID = changed.SessionID
					events, unsubscribe = broker.Subscribe(sessionID)
					if err := wsWrite(conn, broker.Jobs(c.Request.Context(), sessionID)); err != nil {
						unsubscribe()
						return
					}
					continue
				}
				if err := wsWrite(conn, m); err != nil {
					unsubscribe()
					return
				}
			case evt := <-events:
				if evt.Type == "error" {
					log.Printf("[station %d] opencode error (%s): %s", id, evt.Kind, evt.Error)
				}
				if err := wsWrite(conn, evt); err != nil {
					unsubscribe()
					return
				}
				// The translator restarted with the stream, so its jobs
				// are gone: re-read them.
				if evt.Type == "resync" {
					if err := wsWrite(conn, broker.Jobs(c.Request.Context(), sessionID)); err != nil {
						unsubscribe()
						return
					}
				}
			case w := <-writes:
				if err := wsWrite(conn, w); err != nil {
					unsubscribe()
					return
				}
			case <-heartbeat.C:
				if err := wsSendHeartbeat(conn); err != nil {
					unsubscribe()
					return
				}
			}
		}
	}
}

// notificationsWS is a read-only, cross-station feed for exactly the signals
// worth a background push notification: a station going idle (the agent
// finished, it's the user's turn again), a station asking for a tool
// permission decision, and a station asking the user a question (opencode's
// separate AskUserQuestion-style mechanism — see station.Service.PendingQuestions),
// plus auto mode's "compacting" ping (station.Service.RunAutoMode, via hub).
// Unlike stationWS (one connection per Station,
// bidirectional, full event stream) this is one connection for the whole
// app watching every Station at once — a mobile background service holds
// this open instead of opening N per-station sockets, so notification
// support costs one connection regardless of how many Stations exist.
func notificationsWS(svc *station.Service, broker *opencode.EventBroker, hub *notify.Hub) gin.HandlerFunc {
	return func(c *gin.Context) {
		conn, err := wsUpgrader.Upgrade(c.Writer, c.Request, nil)
		if err != nil {
			return
		}
		defer conn.Close()

		beforeRead := armKeepalive(conn, wsNotificationsHeartbeat)
		heartbeat := time.NewTicker(wsNotificationsHeartbeat)
		defer heartbeat.Stop()

		done := make(chan struct{})
		go func() {
			defer close(done)
			for {
				// The client never sends anything meaningful on this socket;
				// this loop exists purely to notice when it disconnects.
				beforeRead()
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
		}()

		events, unsubscribe := broker.SubscribeAll()
		defer unsubscribe()

		// Separate feed for events that don't come from opencode at all
		// (e.g. a data point crossing a configured threshold — see
		// server/metrics.RunSource and notify.Hub).
		extra, unsubscribeExtra := hub.Subscribe()
		defer unsubscribeExtra()

		cache := newStationCache(svc)

		for {
			select {
			case <-done:
				return
			case <-heartbeat.C:
				if err := wsSendHeartbeat(conn); err != nil {
					return
				}
			case msg, ok := <-extra:
				if !ok {
					return
				}
				if err := wsWrite(conn, msg); err != nil {
					return
				}
			case evt := <-events:
				var msg gin.H
				switch evt.Type {
				case "status":
					// Quiet: only waiting for a background job, not done.
					if evt.Status != "idle" || evt.Quiet {
						continue
					}
					msg = gin.H{"type": "agent_idle"}
					if evt.WaitingOn != "" {
						msg["waiting_on"] = evt.WaitingOn
					}
				case "permission.asked":
					msg = gin.H{"type": "permission_requested"}
				case "question.asked":
					msg = gin.H{"type": "question_requested"}
				default:
					continue
				}
				st, found := cache.lookup(c.Request.Context(), evt.SessionID)
				if !found {
					continue // station deleted, or session belongs to nothing we track
				}
				// Mid auto-compaction the session idles between the failed
				// turn, the summary and the continue prompt — not the agent
				// finishing, and the "compacting" ping already went out.
				if evt.Type == "status" && svc.AutoCompacting(st.ID) {
					continue
				}
				msg["station_id"] = st.ID
				msg["station_name"] = st.Name
				msg["station_color"] = st.Color
				if err := wsWrite(conn, msg); err != nil {
					return
				}
			}
		}
	}
}

// stationCache resolves an opencode session ID to its owning Station without
// hitting the DB on every single event — refreshed lazily, bounded by
// cacheTTL, since this is a local single-user tool and staleness of a few
// seconds is harmless (a station created/reset in that window just waits for
// the next refresh to be resolvable).
// Not safe for concurrent use — fine here since exactly one goroutine (the
// select loop in notificationsWS) ever touches a given instance.
type stationCache struct {
	svc       *station.Service
	byID      map[string]database.Station
	refreshed time.Time
}

const cacheTTL = 15 * time.Second

func newStationCache(svc *station.Service) *stationCache {
	return &stationCache{svc: svc, byID: map[string]database.Station{}}
}

func (sc *stationCache) lookup(ctx context.Context, sessionID string) (database.Station, bool) {
	if sessionID == "" {
		return database.Station{}, false
	}
	if st, ok := sc.byID[sessionID]; ok {
		return st, true
	}
	if time.Since(sc.refreshed) < cacheTTL {
		return database.Station{}, false
	}
	sc.refresh()
	st, ok := sc.byID[sessionID]
	return st, ok
}

func (sc *stationCache) refresh() {
	sc.refreshed = time.Now()
	stations, err := sc.svc.List()
	if err != nil {
		return
	}
	sc.byID = make(map[string]database.Station, len(stations))
	for _, st := range stations {
		if st.OpencodeSessionID != "" {
			sc.byID[st.OpencodeSessionID] = st
		}
	}
}
