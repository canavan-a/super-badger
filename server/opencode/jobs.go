package opencode

import (
	"context"
	"encoding/json"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// Job is one of opencode's background jobs (2.5+, experimental): a shell
// command started with background:true or moved there (its timeout, or
// "background blocking tools"), a subagent, an image or video being
// generated, or a code mode script. opencode reports them as
// experimental.job.updated events and lists them at /api/experimental/job.
//
// Clients get them as a jobs snapshot event: {jobs: [Job...]} for the
// station's session, running ones and those that finished a little while
// ago. Label is super-badger's: one line saying what the job is.
type Job struct {
	ID             string  `json:"id"`
	SessionID      string  `json:"sessionID"`
	Kind           string  `json:"kind"`   // shell|subagent|image|video|codemode
	Status         string  `json:"status"` // running|completed|error|cancelled
	Title          string  `json:"title,omitempty"`
	Command        string  `json:"command,omitempty"`
	ShellID        string  `json:"shellID,omitempty"`
	Agent          string  `json:"agent,omitempty"`
	Description    string  `json:"description,omitempty"`
	ChildSessionID string  `json:"childSessionID,omitempty"`
	Path           string  `json:"path,omitempty"`
	Model          string  `json:"model,omitempty"`
	Time           JobTime `json:"time"`
	Label          string  `json:"label"`
}

type JobTime struct {
	Started   int64 `json:"started"`
	Completed int64 `json:"completed,omitempty"`
}

// jobKeep is how long a finished job stays in the snapshot, so its outcome
// can be seen before it drops off.
const jobKeep = 10 * 60 * 1000 // ms

// jobLabel is one line for a job: opencode's title when it gave one, else
// what the job runs.
func jobLabel(j Job) string {
	pick := func(vals ...string) string {
		for _, v := range vals {
			if v = strings.TrimSpace(v); v != "" {
				if i := strings.IndexByte(v, '\n'); i >= 0 {
					v = strings.TrimSpace(v[:i]) + " …"
				}
				return v
			}
		}
		return ""
	}
	var l string
	switch j.Kind {
	case "shell":
		l = pick(j.Title, j.Command)
	case "subagent":
		l = pick(j.Title, j.Description)
		if j.Agent != "" {
			if l == "" {
				l = j.Agent
			} else {
				l = j.Agent + ": " + l
			}
		}
	case "image", "video":
		l = pick(j.Title, baseName(j.Path))
	default:
		l = pick(j.Title)
	}
	if l == "" {
		l = kindName(j.Kind)
	}
	return l
}

func kindName(kind string) string {
	switch kind {
	case "shell":
		return "Shell command"
	case "subagent":
		return "Subagent"
	case "image":
		return "Image"
	case "video":
		return "Video"
	case "codemode":
		return "Script"
	case "":
		return "Background job"
	}
	return kind
}

func baseName(p string) string {
	if i := strings.LastIndexAny(p, `/\`); i >= 0 {
		return p[i+1:]
	}
	return p
}

// putJob records j in the session's job list; finished jobs older than
// jobKeep (by now, opencode's clock in ms) are dropped.
func (s *sessionState) putJob(j Job, now int64) {
	j.Label = jobLabel(j)
	if s.jobs == nil {
		s.jobs = map[string]Job{}
	}
	s.jobs[j.ID] = j
	s.pruneJobs(now)
}

func (s *sessionState) pruneJobs(now int64) {
	if now == 0 {
		return
	}
	for id, j := range s.jobs {
		if j.Status != "running" && j.Time.Completed != 0 && now-j.Time.Completed > jobKeep {
			delete(s.jobs, id)
		}
	}
}

// jobsEvent is the session's jobs snapshot, running first, then newest.
func (s *sessionState) jobsEvent(sid string) Event {
	jobs := make([]Job, 0, len(s.jobs))
	for _, j := range s.jobs {
		jobs = append(jobs, j)
	}
	sort.Slice(jobs, func(a, b int) bool {
		ra, rb := jobs[a].Status == "running", jobs[b].Status == "running"
		if ra != rb {
			return ra
		}
		if jobs[a].Time.Started != jobs[b].Time.Started {
			return jobs[a].Time.Started > jobs[b].Time.Started
		}
		return jobs[a].ID < jobs[b].ID
	})
	return Event{Type: "jobs", SessionID: sid, Jobs: jobs}
}

// Jobs returns sid's jobs snapshot as the translator has it.
func (t *Translator) Jobs(sid string) Event {
	if s := t.sessions[sid]; s != nil {
		return s.jobsEvent(sid)
	}
	return Event{Type: "jobs", SessionID: sid, Jobs: []Job{}}
}

// SetJobs replaces sid's running jobs with those opencode lists (fetched),
// keeping recently finished ones it no longer does.
func (t *Translator) SetJobs(sid string, fetched []Job, now int64) Event {
	s := t.state(sid)
	keep := map[string]Job{}
	for id, j := range s.jobs {
		if j.Status != "running" {
			keep[id] = j
		}
	}
	s.jobs = keep
	for _, j := range fetched {
		if j.SessionID == "" {
			j.SessionID = sid
		}
		s.putJob(j, now)
	}
	s.pruneJobs(now)
	return s.jobsEvent(sid)
}

// HasJob reports whether sid owns job id, as far as the translator knows.
func (t *Translator) HasJob(sid, id string) bool {
	s := t.sessions[sid]
	if s == nil {
		return false
	}
	_, ok := s.jobs[id]
	return ok
}

// ListJobs lists sessionID's background jobs: running ones and finished
// ones the agent hasn't been told about yet. Experimental in opencode: an
// older opencode answers 404.
func (c *Client) ListJobs(ctx context.Context, sessionID string) ([]Job, error) {
	var out []Job
	err := c.do(ctx, "GET", "/api/experimental/job?sessionID="+url.QueryEscape(sessionID), nil, &out)
	return out, err
}

// CancelJob stops a running background job.
func (c *Client) CancelJob(ctx context.Context, id string) error {
	return c.do(ctx, "POST", "/api/experimental/job/"+url.PathEscape(id)+"/cancel", nil, nil)
}

// isBackgroundTool reports whether a tool call runs (or ended up running)
// as a background job: asked for with background:true, reported so in its
// progress (code mode), or finished while its job keeps going (a shell
// result carries shellID only while the command still runs; an image
// generation returns a job ID right away).
func isBackgroundTool(input, metadata json.RawMessage, finished bool) bool {
	var in struct {
		Background bool `json:"background"`
	}
	if len(input) > 0 && json.Unmarshal(input, &in) == nil && in.Background {
		return true
	}
	var meta struct {
		Background bool   `json:"background"`
		ShellID    string `json:"shellID"`
		JobID      string `json:"jobID"`
	}
	if len(metadata) == 0 || json.Unmarshal(metadata, &meta) != nil {
		return false
	}
	if meta.Background {
		return true
	}
	// While a foreground shell runs its progress carries the shellID too,
	// so that only counts once the call has returned.
	return finished && (meta.ShellID != "" || meta.JobID != "")
}

// metadataShellID is the shell ID in a tool call's metadata, if any.
func metadataShellID(metadata json.RawMessage) string {
	var meta struct {
		ShellID string `json:"shellID"`
	}
	if len(metadata) == 0 || json.Unmarshal(metadata, &meta) != nil {
		return ""
	}
	return meta.ShellID
}

// backgroundResultLabel is the transcript notice for the message opencode
// adds when a background job ends (its result, for the agent): which job,
// and how it ended. ok is false for any other synthetic message, and for
// image generations, which media.go shows with their image.
func backgroundResultLabel(m Message) (label string, ok bool) {
	var meta struct {
		Source string `json:"source"`
		JobID  string `json:"jobID"`
		State  string `json:"state"`
		Exit   *int   `json:"exit"`
	}
	if len(m.Metadata) == 0 || json.Unmarshal(m.Metadata, &meta) != nil || meta.JobID == "" {
		return "", false
	}
	switch meta.Source {
	case "generate_image", "experimental_image_generate":
		return "", false
	}
	what := "Background " + strings.ToLower(kindName(meta.Source))
	if meta.Source == "" {
		what = "Background job"
	}
	var how string
	switch meta.State {
	case "completed", "":
		how = "finished"
		if meta.Exit != nil && *meta.Exit != 0 {
			how = "failed"
		}
	case "cancelled", "killed":
		how = "stopped"
	case "timeout":
		how = "timed out"
	default:
		how = meta.State
	}
	if meta.Exit != nil && *meta.Exit != 0 {
		how += " (exit " + strconv.Itoa(*meta.Exit) + ")"
	}
	label = what + " " + how
	if d := strings.TrimSpace(m.Description); d != "" {
		label += ": " + jobLabel(Job{Kind: meta.Source, Title: d})
	}
	return label, true
}
