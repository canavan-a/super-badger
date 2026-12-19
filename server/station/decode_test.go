package station

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"main/database"
	"main/opencode"
)

var testImage = []opencode.PromptFile{{Data: "iVBORw0KGgo=", Mime: "image/png", Name: "cat.png"}}

func TestImagesWithoutDecoderAreRefused(t *testing.T) {
	svc, fake, id := newTestService(t)
	if err := svc.EnqueueFiles(id, "look", testImage); err != errNoDecoder {
		t.Fatalf("err = %v, want errNoDecoder", err)
	}
	if n := queueLen(t, svc, id); n != 0 || len(fake.sent()) != 0 {
		t.Fatalf("queued %d, sent %d", n, len(fake.sent()))
	}
}

func TestImagesGoStraightToAVisionModel(t *testing.T) {
	svc, fake, id := newTestService(t)
	fake.set(func(f *fakeOpencode) { f.modelInput = []string{"text", "image"} })
	if err := svc.EnqueueFiles(id, "look", testImage); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "prompt", func() bool { return len(fake.sent()) == 1 })
	body := fake.get(func(f *fakeOpencode) any { return f.bodies[0] }).(map[string]any)
	files, _ := body["files"].([]any)
	if body["text"] != "look" || len(files) != 1 || body["metadata"] != nil {
		t.Fatalf("body = %v", body)
	}
}

func TestImagesAreDecodedForATextModel(t *testing.T) {
	svc, fake, id := newTestService(t)
	var mu sync.Mutex
	var asked []map[string]any
	dec := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		// The provider's key lives in opencode's credential store, as
		// nixllm's does: it must be sent all the same.
		if r.Header.Get("Authorization") != "Bearer stored-key" {
			http.Error(w, `{"error":{"message":"Invalid API Key"}}`, http.StatusUnauthorized)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		asked = append(asked, body)
		mu.Unlock()
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"A red cat on a sofa."}}]}`))
	}))
	t.Cleanup(dec.Close)
	fake.set(func(f *fakeOpencode) {
		f.providers = []map[string]any{{"id": "vis", "settings": map[string]any{"baseURL": dec.URL + "/v1"}}}
		f.creds = []map[string]any{
			{"id": "c0", "integrationID": "vis", "label": "old", "active": false, "value": map[string]any{"type": "key", "key": "old-key"}},
			{"id": "c1", "integrationID": "vis", "label": "nixllm", "active": true, "value": map[string]any{"type": "key", "key": "stored-key"}},
		}
	})
	d := database.ImageDecoder{Name: "VL 8B", ProviderID: "vis", ModelID: "qwen3-vl-8b", Prompt: "Say what it is."}
	if err := database.CreateImageDecoder(svc.db, &d); err != nil {
		t.Fatal(err)
	}

	if err := svc.EnqueueFiles(id, "what is it?", testImage); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "prompt", func() bool { return len(fake.sent()) == 1 })

	mu.Lock()
	if len(asked) != 1 || asked[0]["model"] != "qwen3-vl-8b" {
		t.Fatalf("decoder asked %v", asked)
	}
	content := asked[0]["messages"].([]any)[0].(map[string]any)["content"].([]any)
	prompt := content[0].(map[string]any)["text"].(string)
	url := content[1].(map[string]any)["image_url"].(map[string]any)["url"].(string)
	mu.Unlock()
	if !strings.HasPrefix(prompt, "Say what it is.") || !strings.Contains(prompt, "what is it?") || url != "data:image/png;base64,iVBORw0KGgo=" {
		t.Fatalf("prompt %q, url %q", prompt, url)
	}

	body := fake.get(func(f *fakeOpencode) any { return f.bodies[0] }).(map[string]any)
	text, _ := body["text"].(string)
	if !strings.HasPrefix(text, "what is it?") || !strings.Contains(text, "A red cat on a sofa.") || body["files"] != nil {
		t.Fatalf("prompt body = %v", body)
	}
	meta := body["metadata"].(map[string]any)["superbadger"].(map[string]any)
	if meta["text"] != "what is it?" || len(meta["images"].([]any)) != 1 || len(meta["decoded"].([]any)) != 1 {
		t.Fatalf("metadata = %v", meta)
	}

	// A station bound to a decoder that's gone falls back to the default.
	other := database.ImageDecoder{Name: "other", ProviderID: "vis", ModelID: "x"}
	_ = database.CreateImageDecoder(svc.db, &other)
	_ = database.UpdateStation(svc.db, id, map[string]any{"image_decoder_id": other.ID})
	st, _ := database.GetStation(svc.db, id)
	if got, _ := database.ImageDecoderFor(svc.db, st); got == nil || got.ID != other.ID {
		t.Fatalf("bound decoder = %+v", got)
	}
	_ = database.DeleteImageDecoder(svc.db, other.ID)
	st, _ = database.GetStation(svc.db, id)
	if got, _ := database.ImageDecoderFor(svc.db, st); got == nil || got.ID != d.ID || st.ImageDecoderID != nil {
		t.Fatalf("after delete: decoder %+v, station binding %v", got, st.ImageDecoderID)
	}
}
