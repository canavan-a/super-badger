package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"main/opencode"
)

func TestGetMedia(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()
	png := []byte("\x89PNG\r\n\x1a\n0000")
	imgPath := filepath.Join(dir, "gen.png")
	txtPath := filepath.Join(dir, "secret.png")
	_ = os.WriteFile(imgPath, png, 0o600)
	_ = os.WriteFile(txtPath, []byte("not an image at all"), 0o600)

	raw := `[{"id":"u1","type":"user","text":"x","time":{"created":1},"files":[{"data":"iVBORw0KGgo=","mime":"image/png"}]},
	 {"id":"a1","type":"assistant","time":{"created":2},"content":[{"type":"tool","id":"t1","name":"x","state":{"status":"completed","input":{},
	  "content":[{"type":"file","uri":"file://` + imgPath + `","mime":"image/png"},{"type":"file","uri":"file://` + txtPath + `","mime":"image/png"}]}}]}]`
	var msgs []opencode.Message
	if err := json.Unmarshal([]byte(raw), &msgs); err != nil {
		t.Fatal(err)
	}
	var urls []string
	for _, e := range opencode.FromMessages("s", msgs) {
		if e.Kind == "image" {
			urls = append(urls, e.URL)
		}
	}
	if len(urls) != 3 {
		t.Fatalf("urls = %v", urls)
	}
	r := gin.New()
	r.GET("/media/:id", getMedia(opencode.NewClient("http://127.0.0.1:1", "")))
	get := func(u string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", u, nil))
		return w
	}
	if w := get(urls[0]); w.Code != 200 || w.Header().Get("Content-Type") != "image/png" || !strings.HasPrefix(w.Body.String(), "\x89PNG") {
		t.Fatalf("inline: %d %q", w.Code, w.Header())
	}
	if w := get(urls[1]); w.Code != 200 || w.Body.String() != string(png) {
		t.Fatalf("file: %d %s", w.Code, w.Body.String())
	}
	if w := get(urls[2]); w.Code != http.StatusForbidden {
		t.Fatalf("non-image file served: %d", w.Code)
	}
	if w := get("/media/deadbeef"); w.Code != http.StatusNotFound {
		t.Fatalf("unknown id: %d", w.Code)
	}
}

// Videos are served from disk with Range support (how players seek).
func TestGetMediaVideoRange(t *testing.T) {
	gin.SetMode(gin.TestMode)
	p := filepath.Join(t.TempDir(), "clip.mp4")
	body := append([]byte("\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom"), make([]byte, 1000)...)
	_ = os.WriteFile(p, body, 0o600)
	raw := `[{"id":"a1","type":"assistant","time":{"created":2},"content":[{"type":"tool","id":"t1","name":"show_video","state":{"status":"completed","input":{},
	  "content":[{"type":"text","text":"ok"}],"metadata":{"superbadger":{"videos":[{"path":"` + p + `","mime":"video/mp4"}]}}}}]}]`
	var msgs []opencode.Message
	if err := json.Unmarshal([]byte(raw), &msgs); err != nil {
		t.Fatal(err)
	}
	var url string
	for _, e := range opencode.FromMessages("s", msgs) {
		if e.Kind == "video" {
			url = e.URL
		}
	}
	r := gin.New()
	r.GET("/media/:id", getMedia(opencode.NewClient("http://127.0.0.1:1", "")))
	req := httptest.NewRequest("GET", url, nil)
	req.Header.Set("Range", "bytes=100-199")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusPartialContent || w.Body.Len() != 100 || w.Header().Get("Content-Type") != "video/mp4" {
		t.Fatalf("range: %d len=%d %v", w.Code, w.Body.Len(), w.Header())
	}
}
