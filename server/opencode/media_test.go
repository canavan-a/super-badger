package opencode

import (
	"encoding/json"
	"strings"
	"testing"
)

func imageParts(evs []Event) []Event {
	var out []Event
	for _, e := range evs {
		if e.Type == "part" && e.Kind == "image" {
			out = append(out, e)
		}
	}
	return out
}

func TestFromMessagesImages(t *testing.T) {
	hash := strings.Repeat("ab", 32)
	raw := `[
	 {"id":"u1","type":"user","text":"what is this?","time":{"created":1},
	  "files":[{"data":"iVBORw0KGgo=","mime":"image/png","name":"cat.png","source":{"type":"inline"}},
	           {"data":"JVBERi0=","mime":"application/pdf","name":"doc.pdf","source":{"type":"inline"}}]},
	 {"id":"a1","type":"assistant","finish":"stop","time":{"created":2,"completed":3},
	  "content":[{"type":"tool","id":"call_1","name":"look","state":{"status":"completed","input":{},
	    "content":[{"type":"text","text":"here"},{"type":"file","uri":"media:` + hash + `","mime":"image/webp"}]}}]},
	 {"id":"s1","type":"synthetic","description":"Image generation","time":{"created":4},
	  "metadata":{"source":"generate_image","jobID":"j1","state":"completed","path":"/var/lib/opencode/out/img 1.png"},
	  "text":"<job id=\"j1\" state=\"completed\">Image request finished. Saved image: /var/lib/opencode/out/img 1.png (wrx-comfy/comfy).</job>"},
	 {"id":"s2","type":"synthetic","description":"Image generation","time":{"created":5},
	  "metadata":{"source":"generate_image","jobID":"j2","state":"error","path":"/x.png"},"text":"failed"}
	]`
	var msgs []Message
	if err := json.Unmarshal([]byte(raw), &msgs); err != nil {
		t.Fatal(err)
	}
	evs := FromMessages("s", msgs)
	imgs := imageParts(evs)
	if len(imgs) != 3 {
		t.Fatalf("image parts = %+v", imgs)
	}
	want := []struct{ msg, part, mime string }{
		{"u1", "u1/file/0", "image/png"},
		{"a1", "call_1/file/1", "image/webp"},
		{"s1", "s1/image", "image/png"},
	}
	for i, w := range want {
		e := imgs[i]
		if e.MessageID != w.msg || e.PartID != w.part || e.Mime != w.mime || !strings.HasPrefix(e.URL, "/media/") {
			t.Fatalf("image %d = %+v, want %+v", i, e, w)
		}
	}
	src, ok := LookupMedia(strings.TrimPrefix(imgs[0].URL, "/media/"))
	if !ok || src.Data != "iVBORw0KGgo=" {
		t.Fatalf("u1 image source = %+v", src)
	}
	if src, _ := LookupMedia(strings.TrimPrefix(imgs[1].URL, "/media/")); src.Hash != hash {
		t.Fatalf("tool image source = %+v", src)
	}
	if src, _ := LookupMedia(strings.TrimPrefix(imgs[2].URL, "/media/")); src.Path != "/var/lib/opencode/out/img 1.png" {
		t.Fatalf("generated image source = %+v", src)
	}
	// The pdf is listed, not shown; the failed job says so.
	var notices []string
	for _, e := range evs {
		if e.Kind == "notice" {
			notices = append(notices, e.Text)
		}
	}
	if got := strings.Join(notices, "|"); got != "Attached doc.pdf|Image generation|Image generation error" {
		t.Fatalf("notices = %q", got)
	}
	// Same source, same id: a reloaded history keeps working URLs.
	again := imageParts(FromMessages("s", msgs))
	if again[0].URL != imgs[0].URL || again[2].URL != imgs[2].URL {
		t.Fatal("media ids not stable")
	}
}

func TestLiveInboxImages(t *testing.T) {
	tr := NewTranslator()
	env := func(typ, data string) Envelope {
		return Envelope{Type: typ, Created: 1, Data: json.RawMessage(data)}
	}
	evs := tr.Translate(env("session.inbox.enqueued", `{"sessionID":"s","inboxID":"m1","item":{"type":"user","payload":{"text":"look","files":[{"data":"iVBORw0KGgo=","mime":"image/png"}]}}}`))
	if len(evs) != 1 || evs[0].Type != "inbox" || len(evs[0].Items) != 1 || evs[0].Items[0].Images != 1 {
		t.Fatalf("inbox = %+v", evs)
	}
	evs = tr.Translate(env("session.inbox.delivered", `{"sessionID":"s","inboxID":"m1"}`))
	if imgs := imageParts(evs); len(imgs) != 1 || imgs[0].PartID != "m1/file/0" {
		t.Fatalf("delivered = %+v", evs)
	}
	tr.Translate(env("session.tool.input.started", `{"sessionID":"s","assistantMessageID":"a1","id":"c1","name":"gen"}`))
	evs = tr.Translate(env("session.tool.success", `{"sessionID":"s","assistantMessageID":"a1","id":"c1","content":[{"type":"file","uri":"data:image/jpeg;base64,/9j/","mime":"image/jpeg"}]}`))
	if len(evs) != 2 || evs[0].Kind != "tool" || evs[1].Kind != "image" || evs[1].SessionID != "s" || evs[1].MessageID != "a1" {
		t.Fatalf("tool success = %+v", evs)
	}
}

func TestDecodedImagesFromMetadata(t *testing.T) {
	raw := `[{"id":"u1","type":"user","time":{"created":1},
	  "text":"what is it?\n\n[Image 1, described by ...]\nA red cat.",
	  "metadata":{"superbadger":{"text":"what is it?","images":[{"data":"iVBORw0KGgo=","mime":"image/png","name":"cat.png"}],
	    "decoded":[{"decoder":"VL 8B","text":"A red cat."}]}}}]`
	var msgs []Message
	if err := json.Unmarshal([]byte(raw), &msgs); err != nil {
		t.Fatal(err)
	}
	evs := FromMessages("s", msgs)
	var kinds []string
	for _, e := range evs {
		if e.Type == "part" {
			kinds = append(kinds, e.Kind+":"+e.Text+e.Name)
		}
	}
	if got := strings.Join(kinds, "|"); got != "text:what is it?|image:cat.png|decoded:A red cat.VL 8B" {
		t.Fatalf("parts = %q", got)
	}

	tr := NewTranslator()
	out := tr.Translate(Envelope{Type: "session.inbox.enqueued", Data: json.RawMessage(`{"sessionID":"s","inboxID":"m1","item":{"type":"user","payload":{"text":"long text for the model","metadata":{"superbadger":{"text":"what is it?","images":[{"data":"x","mime":"image/png"}]}}}}}`)})
	if len(out) != 1 || out[0].Items[0].Text != "what is it?" || out[0].Items[0].Images != 1 {
		t.Fatalf("inbox = %+v", out)
	}
}

func TestToolMetadataImages(t *testing.T) {
	tr := NewTranslator()
	out := tr.Translate(Envelope{Type: "session.tool.success", Data: json.RawMessage(`{"sessionID":"s","assistantMessageID":"a1","id":"t1",
	  "content":[{"type":"text","text":"Showed /work/x.png to the user."}],
	  "metadata":{"superbadger":{"images":[{"path":"/work/x.png","mime":"image/png","name":"x.png"}]}},"executed":true}`)})
	var imgs []Event
	for _, e := range out {
		if e.Kind == "image" {
			imgs = append(imgs, e)
		}
	}
	if len(imgs) != 1 || imgs[0].Name != "x.png" || imgs[0].PartID != "t1/image/0" {
		t.Fatalf("events = %+v", out)
	}
	src, ok := LookupMedia(strings.TrimPrefix(imgs[0].URL, "/media/"))
	if !ok || src.Path != "/work/x.png" {
		t.Fatalf("media %+v for %s", src, imgs[0].URL)
	}

	// The same from history.
	raw := `[{"id":"a1","type":"assistant","time":{"created":1,"completed":2},"content":[{"type":"tool","id":"t1","name":"show_image",
	  "state":{"status":"completed","input":{},"content":[{"type":"text","text":"ok"}],
	    "metadata":{"superbadger":{"images":[{"data":"AAAA","mime":"image/png"}]}}}}]}]`
	var msgs []Message
	if err := json.Unmarshal([]byte(raw), &msgs); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range FromMessages("s", msgs) {
		if e.Kind == "image" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("history images = %d", n)
	}
}

func TestToolMetadataVideos(t *testing.T) {
	tr := NewTranslator()
	out := tr.Translate(Envelope{Type: "session.tool.success", Data: json.RawMessage(`{"sessionID":"s","assistantMessageID":"a1","id":"t2",
	  "content":[{"type":"text","text":"Showed it."}],
	  "metadata":{"superbadger":{"videos":[{"path":"/work/clip.mp4","mime":"video/mp4","name":"clip.mp4"}]}},"executed":true}`)})
	var vids []Event
	for _, e := range out {
		if e.Kind == "video" {
			vids = append(vids, e)
		}
	}
	if len(vids) != 1 || vids[0].PartID != "t2/video/0" || vids[0].Mime != "video/mp4" {
		t.Fatalf("events = %+v", out)
	}
	if src, ok := LookupMedia(strings.TrimPrefix(vids[0].URL, "/media/")); !ok || src.Path != "/work/clip.mp4" {
		t.Fatalf("media %+v", src)
	}

	// opencode's own video tool's notice.
	raw := `[{"id":"n1","type":"synthetic","description":"Video generation","text":"Video request finished. Saved video: /work/v.mp4",
	  "metadata":{"source":"x","state":"completed","path":"/work/v.mp4"},"time":{"created":1}}]`
	var msgs []Message
	if err := json.Unmarshal([]byte(raw), &msgs); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range FromMessages("s", msgs) {
		if e.Kind == "video" && e.Name == "v.mp4" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("generated video parts = %d", n)
	}
}
