package station

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"main/database"
	"main/opencode"
)

// fakeOpencode stands in for the opencode 2 HTTP API: a settable run state,
// a record of every prompt, compaction, synthetic message and created
// session, and settable stored messages.
type fakeOpencode struct {
	mu         sync.Mutex
	status     string // "" = idle (absent from /api/session/active)
	fail       bool
	gone       map[string]bool // session IDs that 404
	prompts    [][]string      // one entry per prompt (a single text each)
	promptSess []string
	compacts   int
	background []string // sessions told to background their blocking tools
	synthetic  []string
	created    []string
	messages   map[string][]opencode.Message // newest first
	contextLim int
	modelInput []string          // model m's input modalities (nil: text only)
	providers  []map[string]any  // GET /api/provider
	bodies     []map[string]any  // every prompt body, as sent
	files      map[string][]byte // opencode's file API: absolute path -> bytes
	creds      []map[string]any  // GET /api/credential
}

func (f *fakeOpencode) handler() http.Handler {
	mux := http.NewServeMux()
	wrap := func(w http.ResponseWriter, v any) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": v})
	}
	notFound := func(w http.ResponseWriter, id string) bool {
		if f.gone[id] {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprintf(w, `{"_tag":"SessionNotFoundError","sessionID":%q,"message":"Session not found: %s"}`, id, id)
			return true
		}
		return false
	}
	mux.HandleFunc("GET /api/session/active", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		out := map[string]any{}
		if f.status != "" {
			for _, id := range append([]string{"ses_test"}, f.created...) {
				out[id] = map[string]string{"type": f.status}
			}
		}
		wrap(w, out)
	})
	mux.HandleFunc("POST /api/session", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		id := fmt.Sprintf("ses_new%d", len(f.created)+1)
		f.created = append(f.created, id)
		wrap(w, map[string]any{"id": id})
	})
	mux.HandleFunc("GET /api/session/{id}", func(w http.ResponseWriter, r *http.Request) {
		wrap(w, map[string]any{"id": r.PathValue("id"), "cost": 0.5})
	})
	mux.HandleFunc("POST /api/session/{id}/prompt", func(w http.ResponseWriter, r *http.Request) {
		var raw map[string]any
		_ = json.NewDecoder(r.Body).Decode(&raw)
		var body struct {
			Text     string
			Delivery string
		}
		body.Text, _ = raw["text"].(string)
		body.Delivery, _ = raw["delivery"].(string)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.bodies = append(f.bodies, raw)
		if notFound(w, r.PathValue("id")) {
			return
		}
		if f.fail {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		f.prompts = append(f.prompts, []string{body.Text})
		f.promptSess = append(f.promptSess, r.PathValue("id"))
		f.status = "running"
		wrap(w, map[string]any{"id": fmt.Sprintf("msg_%d", len(f.prompts)), "delivery": body.Delivery})
	})
	mux.HandleFunc("POST /api/session/{id}/compact", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.compacts++
		wrap(w, map[string]any{"id": "msg_compact"})
	})
	mux.HandleFunc("POST /api/session/{id}/background", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.background = append(f.background, r.PathValue("id"))
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /api/session/{id}/synthetic", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Text string `json:"text"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.synthetic = append(f.synthetic, r.PathValue("id")+": "+body.Text)
		wrap(w, map[string]any{"id": "msg_syn"})
	})
	mux.HandleFunc("POST /api/session/{id}/interrupt", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.status = ""
		f.mu.Unlock()
		_, _ = w.Write([]byte(`{"interrupted":true}`))
	})
	mux.HandleFunc("GET /api/session/{id}/message", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		var out []opencode.Message
		for _, m := range f.messages[r.PathValue("id")] {
			if t := r.URL.Query().Get("type"); t == "" || t == m.Type {
				out = append(out, m)
			}
		}
		if out == nil {
			out = []opencode.Message{}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": out, "cursor": map[string]any{"next": nil}})
	})
	mux.HandleFunc("GET /api/model", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		input := f.modelInput
		if input == nil {
			input = []string{"text"}
		}
		wrap(w, []map[string]any{{"id": "m", "providerID": "p", "enabled": true, "limit": map[string]int{"context": f.contextLim, "output": 2048},
			"capabilities": map[string]any{"input": input, "output": []string{"text"}}}})
	})
	// File API: paths resolve against location[directory].
	resolve := func(r *http.Request, p string) string {
		if filepath.IsAbs(p) {
			return filepath.Clean(p)
		}
		return filepath.Join(r.URL.Query().Get("location[directory]"), p)
	}
	mux.HandleFunc("POST /api/experimental/fs/write", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		p := resolve(r, r.URL.Query().Get("path"))
		f.mu.Lock()
		if f.files == nil {
			f.files = map[string][]byte{}
		}
		f.files[p] = b
		f.mu.Unlock()
		wrap(w, map[string]string{"path": p})
	})
	mux.HandleFunc("GET /api/fs/read/{path...}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		b, ok := f.files[resolve(r, r.PathValue("path"))]
		f.mu.Unlock()
		if !ok {
			http.Error(w, `{"_tag":"NotFound"}`, http.StatusNotFound)
			return
		}
		_, _ = w.Write(b)
	})
	mux.HandleFunc("GET /api/credential", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		out := f.creds
		if out == nil {
			out = []map[string]any{}
		}
		wrap(w, out)
	})
	mux.HandleFunc("GET /api/provider", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		out := f.providers
		if out == nil {
			out = []map[string]any{}
		}
		wrap(w, out)
	})
	return mux
}

func (f *fakeOpencode) set(fn func(f *fakeOpencode)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

func (f *fakeOpencode) sent() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][]string(nil), f.prompts...)
}

func (f *fakeOpencode) get(fn func(f *fakeOpencode) any) any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return fn(f)
}

const testSession = "ses_test"

func newTestService(t *testing.T) (*Service, *fakeOpencode, uint) {
	t.Helper()
	db, err := database.Connect(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeOpencode{gone: map[string]bool{}, messages: map[string][]opencode.Message{}, contextLim: 32768}
	srv := httptest.NewServer(fake.handler())
	t.Cleanup(srv.Close)
	oc := opencode.NewClient(srv.URL, "pw")
	svc := NewService(db, oc, opencode.NewEventBroker(oc))
	st := database.Station{Name: "s", ProviderID: "p", ModelID: "m", Agent: agentBuild,
		OpencodeSessionID: testSession, Status: database.StatusActive}
	if err := database.CreateStation(db, &st); err != nil {
		t.Fatal(err)
	}
	return svc, fake, st.ID
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
