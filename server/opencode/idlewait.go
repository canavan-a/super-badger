package opencode

import (
	"sort"
	"strings"
	"sync"
	"time"
)

// Idle, but not finished. An agent with nothing left to do until a background
// job ends (a build, an image) ends its turn: opencode reports the session
// idle and wakes it with the job's result later. That idle isn't the user's
// turn, so it must not read as "the agent finished".
//
// The plugin says which jobs are still running just before a session goes
// idle (opencode's experimental.idle hook, POST /internal/idle). The idle
// status that follows is marked Quiet, which the notification feed skips. If
// the session hasn't woken idleGrace after a job was first waited for, the
// alert goes out after all, naming the job: a dev server never ends, and a
// stuck command should be noticed. A job past its grace doesn't hold back
// later alerts.

// idleGrace is how long a background job can hold back the idle alert.
var idleGrace = 2 * time.Minute

// IdleJob is a background job an idle session is still waiting for.
type IdleJob struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

type idleWait struct {
	reported bool                 // a report came in and its idle hasn't yet
	seen     map[string]time.Time // job ID -> when it was first waited for
	labels   map[string]string
	timer    *time.Timer // the held-back alert
}

type idleWaits struct {
	mu       sync.Mutex
	sessions map[string]*idleWait
}

// ReportIdle records the jobs sessionID leaves running as it goes idle.
func (b *EventBroker) ReportIdle(sessionID string, jobs []IdleJob) {
	b.idle.mu.Lock()
	defer b.idle.mu.Unlock()
	old := b.idle.sessions[sessionID]
	old.stop()
	if len(jobs) == 0 {
		delete(b.idle.sessions, sessionID)
		return
	}
	w := &idleWait{reported: true, seen: map[string]time.Time{}, labels: map[string]string{}}
	for _, j := range jobs {
		w.seen[j.ID] = time.Now()
		if old != nil {
			if t, ok := old.seen[j.ID]; ok {
				w.seen[j.ID] = t
			}
		}
		w.labels[j.ID] = jobLabel(Job{Title: j.Label})
	}
	b.idle.sessions[sessionID] = w
}

// markIdle fills in an idle status event: Quiet and WaitingOn when the
// session only waits for background jobs, with the alert scheduled for when
// their grace runs out.
func (b *EventBroker) markIdle(e *Event) {
	b.idle.mu.Lock()
	defer b.idle.mu.Unlock()
	w := b.idle.sessions[e.SessionID]
	if w == nil || !w.reported {
		return
	}
	w.reported = false
	left := time.Duration(0)
	var on []string
	for id, t := range w.seen {
		if d := idleGrace - time.Since(t); d > 0 {
			left = max(left, d)
			on = append(on, w.labels[id])
		}
	}
	if left == 0 {
		return
	}
	sort.Strings(on)
	e.Quiet, e.WaitingOn = true, strings.Join(on, ", ")
	late := *e
	late.Quiet = false
	var t *time.Timer
	t = time.AfterFunc(left, func() {
		b.idle.mu.Lock()
		current := b.idle.sessions[late.SessionID] == w && w.timer == t
		w.timer = nil
		b.idle.mu.Unlock()
		if current {
			b.deliverAll(late) // the station's own clients already know it's idle
		}
	})
	w.timer = t
}

// wake drops sessionID's held-back alert: it's running again.
func (b *EventBroker) wake(sessionID string) {
	b.idle.mu.Lock()
	defer b.idle.mu.Unlock()
	if w := b.idle.sessions[sessionID]; w != nil {
		w.reported = false
		w.stop()
	}
}

func (b *EventBroker) forgetIdle(sessionID string) {
	b.idle.mu.Lock()
	defer b.idle.mu.Unlock()
	b.idle.sessions[sessionID].stop()
	delete(b.idle.sessions, sessionID)
}

func (w *idleWait) stop() {
	if w != nil && w.timer != nil {
		w.timer.Stop()
		w.timer = nil
	}
}
