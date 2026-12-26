package station

import (
	"context"
	"log"
	"time"

	"main/database"
	"main/opencode"
)

// Auto-background. opencode runs a step's tool calls together but starts the
// next step only when all of them are done, so one slow build leaves the
// agent (and the GPU) waiting. A shell command still running after a while is
// moved to the background through opencode's own "background blocking tools":
// the agent goes on, and opencode wakes it with the output when the command
// ends. opencode lifts the command's timeout as it does so.

// RunAutoBackground moves stations' shell commands to the background once
// they've run for after; 0 turns it off. Runs for the lifetime of the process.
func (s *Service) RunAutoBackground(ctx context.Context, after time.Duration) {
	if after <= 0 {
		return
	}
	events, unsubscribe := s.broker.SubscribeAll()
	defer unsubscribe()
	timers := map[string]*time.Timer{} // tool part ID -> its command's deadline
	defer func() {
		for _, t := range timers {
			t.Stop()
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case e := <-events:
			if e.Type == "resync" { // ends may have been missed
				for id, t := range timers {
					t.Stop()
					delete(timers, id)
				}
				continue
			}
			if e.Type != "part" || e.Kind != "tool" || e.Tool != "shell" {
				continue
			}
			t, timed := timers[e.PartID]
			switch {
			case e.Status != "running" || e.Background:
				if timed {
					t.Stop()
					delete(timers, e.PartID)
				}
			// The shell ID arrives once the command has really started, so
			// time spent waiting for a permission doesn't count.
			case !timed && e.ShellID != "":
				sid := e.SessionID
				timers[e.PartID] = time.AfterFunc(after, func() { s.background(ctx, sid) })
			}
		}
	}
}

// background moves what blocks sessionID to the background. Only stations'
// own sessions: a subagent that ends its turn to wait for a job would hand
// its parent an unfinished answer.
func (s *Service) background(ctx context.Context, sessionID string) {
	st, err := database.GetStationBySession(s.db, sessionID)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := s.oc.Background(ctx, sessionID); err != nil {
		log.Printf("[station %d] move command to background: %v", st.ID, err)
	}
}

// ReportIdle: see opencode.EventBroker.ReportIdle.
func (s *Service) ReportIdle(sessionID string, jobs []opencode.IdleJob) {
	s.broker.ReportIdle(sessionID, jobs)
}
