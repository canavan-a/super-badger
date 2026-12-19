package station

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"main/database"
	"main/opencode"
)

// A Station's outgoing prompts go through a server-side queue rather than
// straight to opencode: every client (app, TUI, web) watching the station
// sees the same queue, and it survives any of them closing. The server sends
// it straight away, even while a reply is running: opencode saves a prompt
// posted to a busy session at once and its run loop picks it up at the next
// step, between tool calls, rather than after the whole turn (confirmed live
// against opencode 1.18.35). So a message only sits in the queue for the
// moment its send takes, or while sending keeps failing (opencode down),
// until the periodic sweep gets it through.

// QueueMsg is the snapshot pushed to a station's subscribers on every queue
// change (see SubscribeStation) — sent as-is over the station WebSocket.
type QueueMsg struct {
	Type  string      `json:"type"` // always "queue"
	Items []QueueItem `json:"items"`
}

// QueueItem is one waiting message as clients see it. State: "queued"
// (still removable), or, once the server has taken it to send, "decoding"
// (its images are being described by the image decode model, which can
// take a while) or "sending".
type QueueItem struct {
	ID        uint     `json:"id"`
	Text      string   `json:"text"`
	Images    int      `json:"images,omitempty"`
	ImageURLs []string `json:"image_urls,omitempty"`
	State     string   `json:"state"`
}

func queueItem(m database.QueuedMessage, state string) QueueItem {
	it := QueueItem{ID: m.ID, Text: m.Text, Images: m.Images, State: state}
	if m.Files != "" {
		var files []opencode.PromptFile
		if json.Unmarshal([]byte(m.Files), &files) == nil {
			for _, f := range files {
				if opencode.IsImageMime(f.Mime) {
					it.ImageURLs = append(it.ImageURLs, opencode.InlineImageURL(f.Mime, f.Data))
				}
			}
		}
	}
	return it
}

// SessionChanged is published (not forwarded to clients) when sending the
// queue had to replace an expired opencode session, so a station WebSocket
// can move its event subscription to the new session ID.
type SessionChanged struct{ SessionID string }

// sweepInterval retries every station with something still queued — a send
// that failed, or whatever was queued before a server restart.
const sweepInterval = 15 * time.Second

type queueState struct {
	locks sync.Map // station id -> *sync.Mutex
	mu    sync.Mutex
	subs  map[uint]map[chan any]struct{}
	// taken: messages drain has taken off the queue and not sent yet, shown
	// ahead of the queue so they don't vanish while their images are decoded.
	taken map[uint][]QueueItem
}

func newQueueState() *queueState {
	return &queueState{subs: map[uint]map[chan any]struct{}{}, taken: map[uint][]QueueItem{}}
}

func (q *queueState) setTaken(id uint, items []QueueItem) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(items) == 0 {
		delete(q.taken, id)
		return
	}
	q.taken[id] = items
}

func (q *queueState) getTaken(id uint) []QueueItem {
	q.mu.Lock()
	defer q.mu.Unlock()
	return append([]QueueItem(nil), q.taken[id]...)
}

func (q *queueState) lock(id uint) *sync.Mutex {
	l, _ := q.locks.LoadOrStore(id, &sync.Mutex{})
	return l.(*sync.Mutex)
}

// SubscribeStation returns a channel of station id's queue snapshots
// (QueueMsg), queue-send errors/notices (forwarded to clients as-is) and
// SessionChanged. The caller must call the returned unsubscribe func.
func (s *Service) SubscribeStation(id uint) (<-chan any, func()) {
	ch := make(chan any, 16)
	s.queue.mu.Lock()
	if s.queue.subs[id] == nil {
		s.queue.subs[id] = map[chan any]struct{}{}
	}
	s.queue.subs[id][ch] = struct{}{}
	s.queue.mu.Unlock()
	return ch, func() {
		s.queue.mu.Lock()
		delete(s.queue.subs[id], ch)
		if len(s.queue.subs[id]) == 0 {
			delete(s.queue.subs, id)
		}
		s.queue.mu.Unlock()
	}
}

func (s *Service) publish(id uint, msg any) {
	s.queue.mu.Lock()
	defer s.queue.mu.Unlock()
	for ch := range s.queue.subs[id] {
		select {
		case ch <- msg:
		default:
		}
	}
}

func (s *Service) publishQueue(id uint) {
	msg, err := s.Queue(id)
	if err != nil {
		log.Printf("[station %d] list queue: %v", id, err)
		return
	}
	s.publish(id, msg)
}

// Queue returns station id's current queue snapshot: the messages being
// sent, then the queue.
func (s *Service) Queue(id uint) (QueueMsg, error) {
	msgs, err := database.ListQueue(s.db, id)
	if err != nil {
		return QueueMsg{}, err
	}
	items := s.queue.getTaken(id)
	for _, m := range msgs {
		items = append(items, queueItem(m, "queued"))
	}
	if items == nil {
		items = []QueueItem{}
	}
	return QueueMsg{Type: "queue", Items: items}, nil
}

// Limits on a prompt's attached files: opencode takes up to 20 MB a file.
const (
	maxPromptFiles    = 8
	maxPromptFileSize = 20 << 20 // decoded bytes
)

// ValidateFiles checks files attached to a prompt: images only, each within
// opencode's size limit.
func ValidateFiles(files []opencode.PromptFile) error {
	if len(files) > maxPromptFiles {
		return fmt.Errorf("at most %d images per message", maxPromptFiles)
	}
	for _, f := range files {
		if !opencode.IsImageMime(f.Mime) {
			return fmt.Errorf("unsupported attachment type %q (images only)", f.Mime)
		}
		if f.Data == "" || strings.ContainsAny(f.Data, ",:") {
			return errors.New("attachment data must be plain base64")
		}
		if len(f.Data)/4*3 > maxPromptFileSize {
			return fmt.Errorf("image %q is over 20 MB", f.Name)
		}
	}
	return nil
}

// Enqueue adds text to station id's queue and sends it right away, whether
// or not a reply is running.
func (s *Service) Enqueue(id uint, text string) error {
	return s.EnqueueFiles(id, text, nil)
}

// EnqueueFiles is Enqueue with images attached (for a model that takes
// image input).
func (s *Service) EnqueueFiles(id uint, text string, files []opencode.PromptFile) error {
	if err := ValidateFiles(files); err != nil {
		return err
	}
	if len(files) > 0 {
		st, err := database.GetStation(s.db, id)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		err = s.checkImages(ctx, st)
		cancel()
		if err != nil {
			return err
		}
	}
	filesJSON := ""
	if len(files) > 0 {
		b, err := json.Marshal(files)
		if err != nil {
			return err
		}
		filesJSON = string(b)
	}
	if _, err := database.EnqueueMessageFiles(s.db, id, text, filesJSON, len(files)); err != nil {
		return err
	}
	s.publishQueue(id)
	go s.drain(context.Background(), id)
	return nil
}

// RemoveQueued drops one queued message. Removing one that's already been
// sent is a harmless no-op.
func (s *Service) RemoveQueued(id, msgID uint) error {
	removed, err := database.DeleteQueued(s.db, id, msgID)
	if err != nil {
		return err
	}
	if removed {
		s.publishQueue(id)
	}
	return nil
}

// clearQueue empties station id's queue — on Stop/Kill (Abort), Reset and
// Delete. Held under the station's send lock so a send already in progress
// finishes first rather than racing the clear.
func (s *Service) clearQueue(id uint) error {
	l := s.queue.lock(id)
	l.Lock()
	defer l.Unlock()
	if err := database.ClearQueue(s.db, id); err != nil {
		return err
	}
	s.publishQueue(id)
	return nil
}

// drain sends everything queued for station id as one prompt (one text part
// per message), busy or not. Safe to call any time, from anywhere: it's
// serialized per station, so messages go out in the order they were queued,
// and does nothing when there's nothing to send.
func (s *Service) drain(ctx context.Context, id uint) {
	l := s.queue.lock(id)
	l.Lock()
	defer l.Unlock()

	st, err := database.GetStation(s.db, id)
	if err != nil {
		return
	}
	msgs, err := database.TakeQueue(s.db, id)
	if err != nil || len(msgs) == 0 {
		return
	}
	// Taken but not sent yet: still shown, until each one reaches opencode
	// (which then shows it in its inbox until the agent takes it).
	taken := make([]QueueItem, len(msgs))
	for i, m := range msgs {
		taken[i] = queueItem(m, "sending")
	}
	s.queue.setTaken(id, taken)
	defer s.queue.setTaken(id, nil)
	s.publishQueue(id)

	// One opencode prompt per queued message, in order, each steered into
	// a running turn at its next step boundary.
	for i, m := range msgs {
		var files []opencode.PromptFile
		if m.Files != "" {
			if err := json.Unmarshal([]byte(m.Files), &files); err != nil {
				log.Printf("[station %d] queue: message %d: bad files: %v", id, m.ID, err)
			}
		}
		// Images for a model that can't see them are described by the
		// station's image decoder first (see decode.go). A decoder that
		// fails leaves the message queued, like a failed send.
		in, err := s.preparePromptReporting(ctx, st, m.Text, files, func() {
			taken[i].State = "decoding"
			s.queue.setTaken(id, taken[i:])
			s.publishQueue(id)
		})
		if err == nil {
			err = s.promptWithRecovery(ctx, &st, in)
		}
		if err != nil {
			log.Printf("[station %d] queue: send: %v", id, err)
			if rerr := database.RestoreQueue(s.db, msgs[i:]); rerr != nil {
				log.Printf("[station %d] queue: restore: %v", id, rerr)
			}
			s.queue.setTaken(id, nil)
			s.publishQueue(id)
			s.publish(id, map[string]any{"type": "error", "error": err.Error()})
			return
		}
		s.queue.setTaken(id, taken[i+1:])
		s.publishQueue(id)
	}
}

// promptWithRecovery sends text, giving the station a session first if it
// has none (the opencode 2 cutover cleared them all). If opencode no longer
// has the session (its storage was reset), it replaces it with a fresh one
// and retries once, telling subscribers what's happening.
func (s *Service) promptWithRecovery(ctx context.Context, st *database.Station, in opencode.PromptInput) error {
	if st.OpencodeSessionID == "" {
		if err := s.activate(ctx, st); err != nil {
			return fmt.Errorf("couldn't start a session: %w", err)
		}
		s.publish(st.ID, SessionChanged{SessionID: st.OpencodeSessionID})
	}
	_, err := s.oc.Prompt(ctx, st.OpencodeSessionID, in, opencode.Steer)
	if err == nil || !opencode.IsSessionNotFound(err) {
		return err
	}
	s.publish(st.ID, map[string]any{"type": "notice", "text": "Session expired — starting a new one…"})
	if err := s.activate(ctx, st); err != nil {
		return fmt.Errorf("session expired and reset failed: %w", err)
	}
	s.publish(st.ID, SessionChanged{SessionID: st.OpencodeSessionID})
	// Tells clients to discard the transcript they're showing — it belongs
	// to the now-dead session, not this new one.
	s.publish(st.ID, map[string]any{"type": "session_reset"})
	_, err = s.oc.Prompt(ctx, st.OpencodeSessionID, in, opencode.Steer)
	return err
}

// RunQueue retries every station's leftover queue on a periodic sweep (sends
// that failed, and whatever was queued before a server restart). Runs for
// the lifetime of the process.
func (s *Service) RunQueue(ctx context.Context) {
	sweep := time.NewTicker(sweepInterval)
	defer sweep.Stop()
	s.sweepQueues(ctx)

	for {
		select {
		case <-ctx.Done():
			return
		case <-sweep.C:
			s.sweepQueues(ctx)
		}
	}
}

func (s *Service) sweepQueues(ctx context.Context) {
	ids, err := database.StationsWithQueue(s.db)
	if err != nil {
		log.Printf("queue sweep: %v", err)
		return
	}
	for _, id := range ids {
		go s.drain(ctx, id)
	}
}
