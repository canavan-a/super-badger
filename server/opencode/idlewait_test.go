package opencode

import (
	"testing"
	"time"
)

func TestIdleWait(t *testing.T) {
	old := idleGrace
	idleGrace = 100 * time.Millisecond
	defer func() { idleGrace = old }()

	b := NewEventBroker(nil)
	all, stop := b.SubscribeAll()
	defer stop()
	dispatch := func(typ string) {
		t.Helper()
		b.Dispatch(env(t, typ, 1, map[string]any{"sessionID": "s"}))
	}
	next := func() Event {
		t.Helper()
		select {
		case e := <-all:
			return e
		case <-time.After(time.Second):
			t.Fatal("no event")
			return Event{}
		}
	}
	quiet := func(d time.Duration) {
		t.Helper()
		select {
		case e := <-all:
			t.Fatalf("unexpected %+v", e)
		case <-time.After(d):
		}
	}
	job := []IdleJob{{ID: "sh_1", Label: "make test\nmore"}}

	// Nothing running: a plain idle.
	b.ReportIdle("s", nil)
	dispatch("session.execution.succeeded")
	if e := next(); e.Quiet || e.WaitingOn != "" {
		t.Fatalf("plain idle = %+v", e)
	}

	// Waiting for a job that ends in time: held back, and dropped on waking.
	b.ReportIdle("s", job)
	dispatch("session.execution.succeeded")
	if e := next(); e.Status != "idle" || !e.Quiet || e.WaitingOn != "make test …" {
		t.Fatalf("waiting idle = %+v", e)
	}
	dispatch("session.execution.started")
	next()
	quiet(150 * time.Millisecond)

	// The same job again, past its grace now: not held back.
	b.ReportIdle("s", job)
	dispatch("session.execution.succeeded")
	if e := next(); e.Quiet {
		t.Fatalf("old job held back the alert: %+v", e)
	}

	// A new job that never ends: the alert follows late, once.
	b.ReportIdle("s", []IdleJob{{ID: "sh_2", Label: "npm run dev"}})
	dispatch("session.execution.succeeded")
	next()
	if e := next(); e.Quiet || e.Status != "idle" || e.WaitingOn != "npm run dev" {
		t.Fatalf("late alert = %+v", e)
	}
	quiet(150 * time.Millisecond)

	// An interrupted turn isn't waiting, and a forgotten session stays silent.
	b.ReportIdle("s", []IdleJob{{ID: "sh_3", Label: "x"}})
	dispatch("session.execution.interrupted")
	if e := next(); e.Quiet {
		t.Fatalf("interrupted idle = %+v", e)
	}
	b.ReportIdle("s", []IdleJob{{ID: "sh_4", Label: "x"}})
	dispatch("session.execution.succeeded")
	next()
	b.Forget("s")
	quiet(150 * time.Millisecond)
}
