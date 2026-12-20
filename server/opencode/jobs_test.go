package opencode

import (
	"encoding/json"
	"testing"
)

func env(t *testing.T, typ string, created int64, data any) Envelope {
	t.Helper()
	b, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	return Envelope{Type: typ, Created: created, Data: b}
}

// experimental.job.updated carries the session only inside info; each update
// is a whole snapshot of the session's jobs, labelled.
func TestTranslateJobUpdated(t *testing.T) {
	tr := NewTranslator()
	job := map[string]any{
		"kind": "shell", "id": "job_1", "sessionID": "ses_a", "status": "running",
		"time": map[string]any{"started": 1000}, "shellID": "sh_1", "command": "npm run dev\n--port 3000",
	}
	evs := tr.Translate(env(t, "experimental.job.updated", 1000, map[string]any{"info": job}))
	if len(evs) != 1 || evs[0].Type != "jobs" || evs[0].SessionID != "ses_a" {
		t.Fatalf("events = %+v", evs)
	}
	got := evs[0].Jobs
	if len(got) != 1 || got[0].Label != "npm run dev …" || got[0].Kind != "shell" || got[0].Status != "running" {
		t.Fatalf("jobs = %+v", got)
	}

	sub := map[string]any{
		"kind": "subagent", "id": "job_2", "sessionID": "ses_a", "status": "running",
		"time": map[string]any{"started": 2000}, "childSessionID": "ses_c", "agent": "explore", "description": "find the auth code",
	}
	evs = tr.Translate(env(t, "experimental.job.updated", 2000, map[string]any{"info": sub}))
	got = evs[0].Jobs
	// Running first, newest first.
	if len(got) != 2 || got[0].ID != "job_2" || got[0].Label != "explore: find the auth code" {
		t.Fatalf("jobs = %+v", got)
	}

	job["status"] = "completed"
	job["time"] = map[string]any{"started": 1000, "completed": 3000}
	evs = tr.Translate(env(t, "experimental.job.updated", 3000, map[string]any{"info": job}))
	got = evs[0].Jobs
	if len(got) != 2 || got[0].ID != "job_2" || got[1].Status != "completed" {
		t.Fatalf("after completion jobs = %+v", got)
	}

	// Long finished jobs drop off with the next update.
	evs = tr.Translate(env(t, "experimental.job.updated", 3000+jobKeep+1, map[string]any{"info": sub}))
	if got = evs[0].Jobs; len(got) != 1 || got[0].ID != "job_2" {
		t.Fatalf("after prune jobs = %+v", got)
	}
	if !tr.HasJob("ses_a", "job_2") || tr.HasJob("ses_b", "job_2") {
		t.Fatal("HasJob ownership wrong")
	}
}

// A fetched list replaces running jobs (one that's gone ended unseen) and
// keeps recently finished ones.
func TestSetJobs(t *testing.T) {
	tr := NewTranslator()
	for _, j := range []map[string]any{
		{"kind": "shell", "id": "gone", "sessionID": "s", "status": "running", "time": map[string]any{"started": 1}},
		{"kind": "image", "id": "done", "sessionID": "s", "status": "completed", "path": "/x/cat.png", "time": map[string]any{"started": 1, "completed": 2}},
	} {
		tr.Translate(env(t, "experimental.job.updated", 2, map[string]any{"info": j}))
	}
	ev := tr.SetJobs("s", []Job{{ID: "new", Kind: "codemode", Status: "running", Time: JobTime{Started: 5}}}, 10)
	if len(ev.Jobs) != 2 || ev.Jobs[0].ID != "new" || ev.Jobs[0].Label != "Script" || ev.Jobs[1].Label != "cat.png" {
		t.Fatalf("jobs = %+v", ev.Jobs)
	}
	if ev.Jobs[0].SessionID != "s" {
		t.Fatalf("session not filled in: %+v", ev.Jobs[0])
	}
}

func TestBackgroundToolPart(t *testing.T) {
	tr := NewTranslator()
	base := map[string]any{"sessionID": "s", "assistantMessageID": "m", "id": "call_1"}
	with := func(kv map[string]any) map[string]any {
		out := map[string]any{}
		for k, v := range base {
			out[k] = v
		}
		for k, v := range kv {
			out[k] = v
		}
		return out
	}
	tr.Translate(env(t, "session.tool.input.started", 1, with(map[string]any{"name": "shell"})))
	// A foreground shell's progress has a shellID too: not background yet.
	evs := tr.Translate(env(t, "session.tool.progress", 2, with(map[string]any{"metadata": map[string]any{"shellID": "sh_1"}})))
	if evs[0].Background {
		t.Fatalf("foreground progress marked background: %+v", evs[0])
	}
	// It returned while the command still runs: moved to the background.
	evs = tr.Translate(env(t, "session.tool.success", 3, with(map[string]any{
		"content": []any{map[string]any{"type": "text", "text": "running"}}, "metadata": map[string]any{"shellID": "sh_1"},
	})))
	if !evs[0].Background {
		t.Fatalf("backgrounded shell not marked: %+v", evs[0])
	}

	base["id"] = "call_2"
	evs = tr.Translate(env(t, "session.tool.called", 4, with(map[string]any{"name": "shell", "input": map[string]any{"command": "sleep 99", "background": true}})))
	if !evs[0].Background {
		t.Fatalf("background:true input not marked: %+v", evs[0])
	}

	base["id"] = "call_3"
	evs = tr.Translate(env(t, "session.tool.success", 5, with(map[string]any{
		"name": "shell", "content": []any{map[string]any{"type": "text", "text": "hi"}}, "metadata": map[string]any{"exit": 0},
	})))
	if evs[0].Background {
		t.Fatalf("plain shell marked background: %+v", evs[0])
	}
}

// background.sse is opencode 2.5.1 running a shell command with
// background:true (a fake model asked for it): the call returns at once
// while the command keeps going, a job tracks it to completion, and its
// result comes back as a synthetic message.
func TestTranslateBackgroundShell(t *testing.T) {
	evs := replay(t, "background")
	var tool *Event
	for i := range evs {
		if evs[i].Type == "part" && evs[i].Kind == "tool" && evs[i].Status == "completed" {
			tool = &evs[i]
		}
	}
	if tool == nil || !tool.Background || tool.Tool != "shell" {
		t.Fatalf("tool part = %+v", tool)
	}
	snaps := ofType(evs, "jobs")
	if len(snaps) != 2 {
		t.Fatalf("jobs snapshots = %d, want 2", len(snaps))
	}
	first, last := snaps[0].Jobs, snaps[1].Jobs
	if len(first) != 1 || first[0].Kind != "shell" || first[0].Status != "running" || first[0].Label != "sleep 20; echo done" {
		t.Fatalf("first snapshot = %+v", first)
	}
	if len(last) != 1 || last[0].Status != "completed" || last[0].Time.Completed == 0 {
		t.Fatalf("last snapshot = %+v", last)
	}
	var notice string
	for _, e := range evs {
		if e.Type == "part" && e.Kind == "notice" {
			notice = e.Text
		}
	}
	if notice != "Background shell command finished: sleep 20; echo done" {
		t.Fatalf("result notice = %q", notice)
	}
}

func TestBackgroundResultLabel(t *testing.T) {
	for _, c := range []struct{ meta, want string }{
		{`{"source":"shell","jobID":"sh_1","state":"completed","exit":2}`, "Background shell command failed (exit 2): make"},
		{`{"source":"shell","jobID":"sh_1","state":"cancelled"}`, "Background shell command stopped: make"},
		{`{"source":"subagent","jobID":"j","state":"completed"}`, "Background subagent finished: make"},
	} {
		got, ok := backgroundResultLabel(Message{Description: "make", Metadata: json.RawMessage(c.meta)})
		if !ok || got != c.want {
			t.Errorf("%s: got %q, %v; want %q", c.meta, got, ok, c.want)
		}
	}
	if _, ok := backgroundResultLabel(Message{Description: "x", Metadata: json.RawMessage(`{"source":"compaction"}`)}); ok {
		t.Error("labelled a synthetic message with no job")
	}
}
