package station

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"main/database"
)

func TestEditImage(t *testing.T) {
	svc, fake, id := newTestService(t)
	_ = database.UpdateStation(svc.db, id, map[string]any{"directory": "/work"})
	fake.set(func(f *fakeOpencode) { f.files = map[string][]byte{"/work/a.png": pngBytes} })

	var mu sync.Mutex
	var paths []string
	var multipartPrompt string
	var genBody map[string]any
	editsStatus := http.StatusOK
	out := base64.StdEncoding.EncodeToString(pngBytes)
	bridge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		paths = append(paths, r.URL.Path)
		switch r.URL.Path {
		case "/v1/images/edits":
			if editsStatus != http.StatusOK {
				w.WriteHeader(editsStatus)
				return
			}
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Errorf("multipart: %v", err)
			}
			f, _, err := r.FormFile("image")
			if err != nil {
				t.Errorf("no image part: %v", err)
			} else if b, _ := io.ReadAll(f); string(b) != string(pngBytes) {
				t.Errorf("image bytes differ")
			}
			multipartPrompt = r.FormValue("prompt") + "|" + r.FormValue("model") + "|" + r.FormValue("strength")
		case "/v1/images/generations":
			_ = json.NewDecoder(r.Body).Decode(&genBody)
		}
		_, _ = w.Write([]byte(`{"data":[{"b64_json":"` + out + `"}]}`))
	}))
	defer bridge.Close()

	// Not offered until the image model is set up.
	if _, err := runTool(t, svc, ToolEditImage, `{"prompt":"x","image_path":"a.png"}`); err == nil || !strings.Contains(err.Error(), "isn't set up") {
		t.Fatalf("unset: %v", err)
	}
	_ = svc.SaveTool(ToolImageModel, true, map[string]string{"base_url": bridge.URL + "/v1", "model": "comfy"}, nil)

	res, err := runTool(t, svc, ToolEditImage, `{"prompt":"make it green","image_path":"a.png","strength":0.5}`)
	if err != nil {
		t.Fatal(err)
	}
	imgs := res.Metadata[MetadataKey].(map[string]any)["images"].([]ToolImage)
	if len(imgs) != 1 || !strings.HasPrefix(imgs[0].Path, "/work/edited-") || imgs[0].Mime != "image/png" {
		t.Fatalf("result = %+v", res)
	}
	if multipartPrompt != "make it green|comfy|0.5" || strings.Join(paths, ",") != "/v1/images/edits" {
		t.Fatalf("bridge saw %q via %v", multipartPrompt, paths)
	}

	// No /edits on the bridge: generations with image_b64.
	editsStatus = http.StatusNotFound
	paths = nil
	if _, err := runTool(t, svc, ToolEditImage, `{"prompt":"night","image_b64":"`+base64.StdEncoding.EncodeToString(pngBytes)+`"}`); err != nil {
		t.Fatal(err)
	}
	if genBody["image_b64"] != base64.StdEncoding.EncodeToString(pngBytes) || genBody["prompt"] != "night" || genBody["model"] != "comfy" {
		t.Fatalf("generations body = %v", genBody)
	}
	if _, has := genBody["strength"]; has {
		t.Fatalf("strength sent unasked: %v", genBody)
	}

	// A real error is the model's to read, with no second try.
	editsStatus = http.StatusInternalServerError
	paths = nil
	if _, err := runTool(t, svc, ToolEditImage, `{"prompt":"x","image_path":"a.png"}`); err == nil || !strings.Contains(err.Error(), "HTTP 500") || len(paths) != 1 {
		t.Fatalf("err = %v, paths %v", err, paths)
	}

	for in, want := range map[string]string{
		`{"image_path":"a.png"}`: "prompt is required",
		`{"prompt":"x"}`:         "give attachment",
		`{"prompt":"x","image_path":"a.png","strength":2}`: "strength",
		`{"prompt":"x","image_b64":"aGk="}`:                "isn't an image",
	} {
		if _, err := runTool(t, svc, ToolEditImage, in); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", in, err, want)
		}
	}
	_ = context.Background
}
