package station

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"main/database"
	"main/opencode"
)

// A 1x1 PNG.
var pngBytes, _ = base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==")

func toolNames(t *testing.T, svc *Service) string {
	t.Helper()
	defs, err := svc.ToolDefs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, d := range defs {
		names = append(names, d.Name)
	}
	return strings.Join(names, ",")
}

func runTool(t *testing.T, svc *Service, name, input string) (ToolResult, error) {
	t.Helper()
	return svc.RunTool(context.Background(), name, ToolCall{SessionID: testSession, Input: json.RawMessage(input)})
}

func TestToolsOfferedOnlyWhenSetUp(t *testing.T) {
	svc, _, _ := newTestService(t)
	// generate_image needs an endpoint, decode_image a decoder.
	if got := toolNames(t, svc); got != "show_image" {
		t.Fatalf("offered %q", got)
	}
	_ = database.CreateImageDecoder(svc.db, &database.ImageDecoder{Name: "d", ProviderID: "vis", ModelID: "x"})
	if err := svc.SaveTool(ToolGenerateImage, true, map[string]string{"base_url": "http://img/v1", "model": "z", "api_key": "k"}, nil); err != nil {
		t.Fatal(err)
	}
	if got := toolNames(t, svc); got != "generate_image,show_image,decode_image" {
		t.Fatalf("offered %q", got)
	}
	if err := svc.SaveTool(ToolShowImage, false, map[string]string{"description": "Mine."}, nil); err != nil {
		t.Fatal(err)
	}
	if got := toolNames(t, svc); got != "generate_image,decode_image" {
		t.Fatalf("offered %q", got)
	}
	if _, err := runTool(t, svc, ToolShowImage, `{"path":"a.png"}`); err == nil || !strings.Contains(err.Error(), "turned off") {
		t.Fatalf("err = %v", err)
	}

	// The app never gets a secret back, and saving without it keeps it.
	tools, _ := svc.Tools(context.Background())
	if tools[0].Config["api_key"] != "" || len(tools[0].SecretsSet) != 1 || tools[0].Config["size"] != "1024x1024" {
		t.Fatalf("generate_image as the app sees it: %+v", tools[0])
	}
	_ = svc.SaveTool(ToolGenerateImage, true, map[string]string{"base_url": "http://img/v1", "model": "z2"}, nil)
	_, cfg, _ := svc.toolConfig(&toolSpecs[0])
	if cfg["api_key"] != "k" || cfg["model"] != "z2" {
		t.Fatalf("config after save = %v", cfg)
	}
	if err := svc.SaveTool(ToolGenerateImage, true, map[string]string{"base_url": "img"}, nil); err == nil {
		t.Fatal("a URL without a scheme was accepted")
	}
}

func TestGenerateImageSavesAndShows(t *testing.T) {
	svc, fake, id := newTestService(t)
	_ = database.UpdateStation(svc.db, id, map[string]any{"directory": "/work"})
	var asked map[string]any
	img := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/images/generations" || r.Header.Get("Authorization") != "Bearer k" {
			http.Error(w, "bad request", 400)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&asked)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]string{{"b64_json": base64.StdEncoding.EncodeToString(pngBytes)}}})
	}))
	t.Cleanup(img.Close)
	_ = svc.SaveTool(ToolGenerateImage, true, map[string]string{"base_url": img.URL + "/v1", "model": "flux", "api_key": "k", "save_dir": "out"}, nil)

	res, err := runTool(t, svc, ToolGenerateImage, `{"prompt":"A red fox, in snow!"}`)
	if err != nil {
		t.Fatal(err)
	}
	if asked["model"] != "flux" || asked["prompt"] != "A red fox, in snow!" || asked["size"] != "1024x1024" {
		t.Fatalf("asked %v", asked)
	}
	files := fake.get(func(f *fakeOpencode) any { return f.files }).(map[string][]byte)
	var saved string
	for p := range files {
		saved = p
	}
	if len(files) != 1 || !strings.HasPrefix(saved, "/work/out/a-red-fox-in-snow-") || !strings.HasSuffix(saved, ".png") {
		t.Fatalf("files = %v", files)
	}
	imgs := res.Metadata[MetadataKey].(map[string]any)["images"].([]ToolImage)
	if !strings.Contains(res.Content, saved) || len(imgs) != 1 || imgs[0].Path != saved || imgs[0].Mime != "image/png" {
		t.Fatalf("result = %+v", res)
	}
}

func TestShowAndDecodeImage(t *testing.T) {
	svc, fake, id := newTestService(t)
	_ = database.UpdateStation(svc.db, id, map[string]any{"directory": "/work"})
	fake.set(func(f *fakeOpencode) {
		f.files = map[string][]byte{"/work/shot.png": pngBytes, "/work/notes.txt": []byte("hello")}
	})

	res, err := runTool(t, svc, ToolShowImage, `{"path":"shot.png"}`)
	if err != nil {
		t.Fatal(err)
	}
	if imgs := res.Metadata[MetadataKey].(map[string]any)["images"].([]ToolImage); imgs[0].Path != "/work/shot.png" {
		t.Fatalf("result = %+v", res)
	}
	if _, err := runTool(t, svc, ToolShowImage, `{"path":"notes.txt"}`); err == nil || !strings.Contains(err.Error(), "isn't an image") {
		t.Fatalf("err = %v", err)
	}
	if _, err := runTool(t, svc, ToolShowImage, `{"path":"gone.png"}`); err == nil || !strings.Contains(err.Error(), "no such file") {
		t.Fatalf("err = %v", err)
	}

	// decode_image: by path, and the user's attachment, through the
	// station's decoder with the model's question.
	var prompts []string
	var urls []string
	dec := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			MaxTokens int `json:"max_tokens"`
			Messages  []struct {
				Content []struct {
					Text     string `json:"text"`
					ImageURL struct {
						URL string `json:"url"`
					} `json:"image_url"`
				} `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		prompts = append(prompts, body.Messages[0].Content[0].Text)
		urls = append(urls, body.Messages[0].Content[1].ImageURL.URL)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"A tiny dot."}}]}`))
	}))
	t.Cleanup(dec.Close)
	fake.set(func(f *fakeOpencode) {
		f.providers = []map[string]any{{"id": "vis", "settings": map[string]any{"baseURL": dec.URL + "/v1"}}}
		f.messages[testSession] = []opencode.Message{
			{ID: "m2", Type: "assistant"},
			{ID: "m1", Type: "user", Metadata: json.RawMessage(`{"superbadger":{"text":"hi","images":[{"data":"AAAA","mime":"image/jpeg","name":"cat.jpg"},{"data":"BBBB","mime":"image/png","name":"dog.png"}]}}`)},
		}
	})
	_ = database.CreateImageDecoder(svc.db, &database.ImageDecoder{Name: "VL", ProviderID: "vis", ModelID: "vl"})

	res, err = runTool(t, svc, ToolDecodeImage, `{"path":"shot.png","question":"what colour?"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Content, "A tiny dot.") || !strings.HasSuffix(prompts[0], "The question about it: what colour?") ||
		urls[0] != "data:image/png;base64,"+base64.StdEncoding.EncodeToString(pngBytes) {
		t.Fatalf("result %q, prompt %q, url %q", res.Content, prompts[0], urls[0])
	}
	if _, err = runTool(t, svc, ToolDecodeImage, `{"attachment":2}`); err != nil {
		t.Fatal(err)
	}
	if urls[1] != "data:image/png;base64,BBBB" {
		t.Fatalf("attachment 2 sent %q", urls[1])
	}
	if _, err = runTool(t, svc, ToolDecodeImage, `{"attachment":3}`); err == nil || !strings.Contains(err.Error(), "has 2 image") {
		t.Fatalf("err = %v", err)
	}
}
