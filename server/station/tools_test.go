package station

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
	// decode_image needs a decoder; the image model is never a relayed tool.
	if got := toolNames(t, svc); got != "show_image,show_video" {
		t.Fatalf("offered %q", got)
	}
	_ = database.CreateImageDecoder(svc.db, &database.ImageDecoder{Name: "d", ProviderID: "vis", ModelID: "x"})
	if err := svc.SaveTool(ToolImageModel, true, map[string]string{"base_url": "http://img/v1", "model": "z"}, nil); err != nil {
		t.Fatal(err)
	}
	if got := toolNames(t, svc); got != "show_image,show_video,decode_image,edit_image" {
		t.Fatalf("offered %q", got)
	}
	if _, err := runTool(t, svc, ToolImageModel, `{}`); err != ErrUnknownTool {
		t.Fatalf("running the image model: %v", err)
	}
	if err := svc.SaveTool(ToolShowImage, false, map[string]string{"description": "Mine."}, nil); err != nil {
		t.Fatal(err)
	}
	if got := toolNames(t, svc); got != "show_video,decode_image,edit_image" {
		t.Fatalf("offered %q", got)
	}
	if _, err := runTool(t, svc, ToolShowImage, `{"path":"a.png"}`); err == nil || !strings.Contains(err.Error(), "turned off") {
		t.Fatalf("err = %v", err)
	}
}

func TestImageModelSettings(t *testing.T) {
	svc, _, _ := newTestService(t)
	ctx := context.Background()
	if m, err := svc.ImageModel(ctx); err != nil || m != nil {
		t.Fatalf("unset: %+v, %v", m, err)
	}
	// On but missing its endpoint: still nothing, and the app says why.
	_ = svc.SaveTool(ToolImageModel, true, map[string]string{"model": "comfy"}, nil)
	if m, _ := svc.ImageModel(ctx); m != nil {
		t.Fatalf("half set up: %+v", m)
	}
	tools, _ := svc.Tools(ctx)
	if tools[0].Name != ToolImageModel || tools[0].Offered || tools[0].NotReady == "" {
		t.Fatalf("as the app sees it: %+v", tools[0])
	}

	_ = svc.SaveTool(ToolImageModel, true, map[string]string{"base_url": "http://nixllm:8195/v1", "model": "comfy"}, nil)
	m, _ := svc.ImageModel(ctx)
	want := ImageModel{ProviderID: "superbadger-images", Package: "@opencode/ai/providers/openai-compatible/images",
		BaseURL: "http://nixllm:8195/v1", APIKey: apiKeyPlaceholder, ModelID: "comfy", Name: "comfy"}
	if m == nil || *m != want {
		t.Fatalf("model = %+v", m)
	}

	// A secret is never sent back to the app, and saving without it keeps it.
	_ = svc.SaveTool(ToolImageModel, true, map[string]string{"base_url": "http://nixllm:8195/v1", "model": "comfy", "api_key": "k"}, nil)
	tools, _ = svc.Tools(ctx)
	if tools[0].Config["api_key"] != "" || len(tools[0].SecretsSet) != 1 || tools[0].Config["provider_id"] != "superbadger-images" {
		t.Fatalf("as the app sees it: %+v", tools[0])
	}
	_ = svc.SaveTool(ToolImageModel, true, map[string]string{"base_url": "http://nixllm:8195/v1", "model": "comfy2"}, nil)
	if m, _ := svc.ImageModel(ctx); m.APIKey != "k" || m.ModelID != "comfy2" {
		t.Fatalf("after save: %+v", m)
	}
	_ = svc.SaveTool(ToolImageModel, true, map[string]string{"base_url": "http://nixllm:8195/v1", "model": "comfy2"}, []string{"api_key"})
	if m, _ := svc.ImageModel(ctx); m.APIKey != apiKeyPlaceholder {
		t.Fatalf("after clearing the key: %+v", m)
	}
	if err := svc.SaveTool(ToolImageModel, true, map[string]string{"base_url": "nixllm:8195"}, nil); err == nil {
		t.Fatal("a URL without a scheme was accepted")
	}
	_ = svc.SaveTool(ToolImageModel, false, map[string]string{"base_url": "http://nixllm:8195/v1", "model": "comfy"}, nil)
	if m, _ := svc.ImageModel(ctx); m != nil {
		t.Fatalf("off: %+v", m)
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
	// An image image generation made is already in the chat, under its
	// notice: shown once, not again by show_image. A failed job shows
	// nothing, so its path still can be.
	fake.set(func(f *fakeOpencode) {
		f.files["/work/gen.png"] = pngBytes
		f.files["/work/retry.png"] = pngBytes
		f.messages[testSession] = []opencode.Message{
			{ID: "s2", Type: "synthetic", Description: "Image generation",
				Metadata: json.RawMessage(`{"source":"generate_image","state":"error","path":"/work/retry.png"}`)},
			{ID: "s1", Type: "synthetic", Description: "Image generation",
				Metadata: json.RawMessage(`{"source":"generate_image","state":"completed","path":"/work/gen.png"}`),
				Text:     "Image request finished. Saved image: /work/gen.png (comfy)."},
		}
	})
	res, err = runTool(t, svc, ToolShowImage, `{"path":"./gen.png"}`)
	if err != nil || res.Metadata != nil || !strings.Contains(res.Content, "already in the chat") {
		t.Fatalf("generated image: %+v, %v", res, err)
	}
	if res, err = runTool(t, svc, ToolShowImage, `{"path":"retry.png"}`); err != nil || res.Metadata == nil {
		t.Fatalf("failed job's path: %+v, %v", res, err)
	}
	if res, err = runTool(t, svc, ToolShowImage, `{"path":"shot.png"}`); err != nil || res.Metadata == nil {
		t.Fatalf("an image of its own: %+v, %v", res, err)
	}
	fake.set(func(f *fakeOpencode) { f.messages[testSession] = nil })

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

func TestShowVideo(t *testing.T) {
	svc, _, id := newTestService(t)
	dir := t.TempDir()
	_ = database.UpdateStation(svc.db, id, map[string]any{"directory": dir})
	mp4 := append([]byte("\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom"), make([]byte, 64)...)
	_ = os.WriteFile(filepath.Join(dir, "clip.mp4"), mp4, 0o600)
	_ = os.WriteFile(filepath.Join(dir, "clip.mov"), []byte("\x00\x00\x00\x14ftypqt  \x00\x00\x00\x00"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("hello"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "big.mp4"), append(mp4, make([]byte, 2<<20)...), 0o600)

	res, err := runTool(t, svc, ToolShowVideo, `{"path":"clip.mp4"}`)
	if err != nil {
		t.Fatal(err)
	}
	v := res.Metadata[MetadataKey].(map[string]any)["videos"].([]ToolVideo)
	if v[0].Path != filepath.Join(dir, "clip.mp4") || v[0].Mime != "video/mp4" {
		t.Fatalf("result = %+v", res)
	}
	// QuickTime doesn't sniff; its extension is enough.
	if res, err := runTool(t, svc, ToolShowVideo, `{"path":"clip.mov"}`); err != nil ||
		res.Metadata[MetadataKey].(map[string]any)["videos"].([]ToolVideo)[0].Mime != "video/quicktime" {
		t.Fatalf("mov: %+v %v", res, err)
	}
	if _, err := runTool(t, svc, ToolShowVideo, `{"path":"notes.txt"}`); err == nil || !strings.Contains(err.Error(), "isn't a video") {
		t.Fatalf("err = %v", err)
	}
	_ = svc.SaveTool(ToolShowVideo, true, map[string]string{"max_mb": "1"}, nil)
	if _, err := runTool(t, svc, ToolShowVideo, `{"path":"big.mp4"}`); err == nil || !strings.Contains(err.Error(), "over the 1 MB limit") {
		t.Fatalf("err = %v", err)
	}
}
