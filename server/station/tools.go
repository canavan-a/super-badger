package station

// Agent tools super-badger offers opencode's models through its plugin
// (opencode-plugin/index.ts). Everything about a tool lives here: its name,
// what the model is told about it, its input schema, the settings it takes
// and how it runs. The plugin only relays: it registers whatever
// GET /internal/tools lists and sends each call to
// POST /internal/tools/:name. The app renders each tool's settings from
// Settings (GET /tools) and saves them with PUT /tools/:name.
//
// File access goes through opencode's own file API (as the opencode user,
// in the station's directory), so super-badger needs no access to the
// station's files. Images to show in the chat go in the result's
// metadata.superbadger.images (see opencode/translate.go's toolImages), not
// its content: the content goes back to the model, which may not take
// images.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"main/database"
	"main/opencode"
)

const (
	ToolGenerateImage = "generate_image"
	ToolShowImage     = "show_image"
	ToolDecodeImage   = "decode_image"
)

// ToolField is one setting of a tool, as the app shows it.
type ToolField struct {
	Key         string `json:"key"`
	Label       string `json:"label"`
	Hint        string `json:"hint,omitempty"`
	Placeholder string `json:"placeholder,omitempty"`
	// Kind: "text", "url", "number", "secret" (never sent back to the app),
	// or "multiline".
	Kind     string `json:"kind"`
	Required bool   `json:"required,omitempty"`
	// Default applies when the setting is empty.
	Default string `json:"default,omitempty"`
}

// ToolCall is one call of a tool by a model.
type ToolCall struct {
	SessionID string
	Input     json.RawMessage
}

// ToolResult is what the model gets back (Content) and what's kept beside
// it (Metadata: the images to show, under "superbadger").
type ToolResult struct {
	Content  string         `json:"content"`
	Metadata map[string]any `json:"metadata,omitempty"`
}

// ToolImage is an image a tool result shows in the chat: a file (Path,
// absolute, read through opencode) or inline Data (base64).
type ToolImage struct {
	Path string `json:"path,omitempty"`
	Data string `json:"data,omitempty"`
	Mime string `json:"mime"`
	Name string `json:"name,omitempty"`
}

func showImages(imgs ...ToolImage) map[string]any {
	return map[string]any{MetadataKey: map[string]any{"images": imgs}}
}

type toolSpec struct {
	Name  string
	Title string
	// About is shown in the app; Description is what the model is told
	// (the "description" setting overrides it).
	About          string
	Description    string
	Input          map[string]any
	Fields         []ToolField
	DefaultEnabled bool
	// ready says why the tool can't be offered yet (missing settings, ...);
	// nil when it can.
	ready func(ctx context.Context, s *Service, cfg map[string]string) error
	run   func(ctx context.Context, s *Service, st database.Station, in json.RawMessage, cfg map[string]string) (ToolResult, error)
}

var descriptionField = ToolField{
	Key:   "description",
	Label: "Description for the model",
	Hint:  "What the model is told about this tool. Empty uses the default shown.",
	Kind:  "multiline",
}

func schema(required []string, props map[string]any) map[string]any {
	return map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}
}

func prop(typ, desc string) map[string]any { return map[string]any{"type": typ, "description": desc} }

var toolSpecs = []toolSpec{
	{
		Name:  ToolGenerateImage,
		Title: "Generate images",
		About: "Lets the model make an image (\"generate me an image of ...\") with an image model behind an " +
			"OpenAI-compatible images API (e.g. the ComfyUI bridge). The image is saved in the station's directory and " +
			"shown in the chat.",
		Description: "Generate an image from a text prompt and show it to the user in the chat. Use it when the " +
			"user asks for an image, picture, drawing or photo. Write a detailed prompt in English: subject, setting, " +
			"style, lighting, composition. The result is saved as a file whose path you get back; you can't see the " +
			"image yourself.",
		Input: schema([]string{"prompt"}, map[string]any{
			"prompt": prop("string", "What the image shows, in detail."),
			"size":   prop("string", "WIDTHxHEIGHT, e.g. 1024x1024. Omit for the default."),
			"name":   prop("string", "File name for the image, without extension. Omit for one made from the prompt."),
		}),
		Fields: []ToolField{
			{Key: "base_url", Label: "Images API URL", Kind: "url", Required: true, Placeholder: "http://host:port/v1",
				Hint: "Base of an OpenAI-compatible images API; super-badger POSTs to <URL>/images/generations."},
			{Key: "model", Label: "Model", Kind: "text", Required: true, Hint: "The model name that API expects."},
			{Key: "api_key", Label: "API key", Kind: "secret", Hint: "Sent as a bearer token. Leave empty if none."},
			{Key: "size", Label: "Default size", Kind: "text", Default: "1024x1024"},
			{Key: "save_dir", Label: "Save to", Kind: "text", Default: "generated-images",
				Hint: "Directory for the images: relative to the station's directory, or absolute."},
			{Key: "timeout_seconds", Label: "Timeout (seconds)", Kind: "number", Default: "600",
				Hint: "How long one image may take, the model loading included."},
			descriptionField,
		},
		ready: func(_ context.Context, _ *Service, cfg map[string]string) error {
			if cfg["base_url"] == "" || cfg["model"] == "" {
				return errors.New("needs an images API URL and a model")
			}
			return nil
		},
		run: runGenerateImage,
	},
	{
		Name:  ToolShowImage,
		Title: "Show images",
		About: "Lets the model show an image file from the station's directory in the chat (\"show me that " +
			"screenshot\").",
		Description: "Show an image file to the user in the chat: a PNG, JPEG, WebP or GIF, by its path (relative " +
			"to the working directory, or absolute). Use it when the user asks to see an image, or when an image you " +
			"made or found would help them.",
		Input: schema([]string{"path"}, map[string]any{
			"path": prop("string", "The image file's path."),
		}),
		Fields: []ToolField{
			{Key: "max_mb", Label: "Largest image (MB)", Kind: "number", Default: "20"},
			descriptionField,
		},
		DefaultEnabled: true,
		run:            runShowImage,
	},
	{
		Name:  ToolDecodeImage,
		Title: "Ask the image decode model",
		About: "Lets the model ask the station's image decode model about an image: one the user attached, or a " +
			"file. Offered only while there is an image decode model.",
		Description: "Ask a vision model about an image you can't see yourself: one the user attached to their " +
			"latest message with images (attachment: 1 for the first), or an image file (path). Ask a specific " +
			"question to get details the first description left out. Returns the vision model's answer as text.",
		Input: schema([]string{}, map[string]any{
			"attachment": prop("integer", "Which image the user attached to their latest message with images, from 1."),
			"path":       prop("string", "An image file's path, relative to the working directory or absolute."),
			"question":   prop("string", "What you want to know about the image. Omit for a full description."),
		}),
		Fields: []ToolField{
			{Key: "max_mb", Label: "Largest image (MB)", Kind: "number", Default: "20"},
			{Key: "history", Label: "Messages searched for attachments", Kind: "number", Default: "50",
				Hint: "How far back the latest message with images is looked for."},
			descriptionField,
		},
		DefaultEnabled: true,
		ready: func(_ context.Context, s *Service, _ map[string]string) error {
			dec, err := database.ImageDecoderFor(s.db, database.Station{})
			if err != nil {
				return err
			}
			if dec == nil {
				return errors.New("there's no image decode model")
			}
			return nil
		},
		run: runDecodeImage,
	},
}

func specFor(name string) (*toolSpec, bool) {
	for i := range toolSpecs {
		if toolSpecs[i].Name == name {
			return &toolSpecs[i], true
		}
	}
	return nil, false
}

// ToolInfo is a tool as the app sees it: what it is, its settings (secrets
// left out; SecretsSet says which are set) and whether the model gets it.
type ToolInfo struct {
	Name               string            `json:"name"`
	Title              string            `json:"title"`
	About              string            `json:"about"`
	DefaultDescription string            `json:"default_description"`
	Enabled            bool              `json:"enabled"`
	Fields             []ToolField       `json:"fields"`
	Config             map[string]string `json:"config"`
	SecretsSet         []string          `json:"secrets_set"`
	// Offered: enabled and ready; NotReady says why a tool isn't ready.
	Offered  bool   `json:"offered"`
	NotReady string `json:"not_ready,omitempty"`
}

// ToolDef is a tool as the plugin registers it in opencode.
type ToolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Input       map[string]any `json:"input"`
}

// toolConfig returns name's settings, every field's default filled in.
func (s *Service) toolConfig(spec *toolSpec) (enabled bool, cfg map[string]string, err error) {
	row, cfg, ok, err := database.GetToolSetting(s.db, spec.Name)
	if err != nil {
		return false, nil, err
	}
	enabled = spec.DefaultEnabled
	if ok {
		enabled = row.Enabled
	}
	for _, f := range spec.Fields {
		if strings.TrimSpace(cfg[f.Key]) == "" && f.Default != "" {
			cfg[f.Key] = f.Default
		}
	}
	return enabled, cfg, nil
}

// toolEnabled reports whether the model is offered name.
func (s *Service) toolEnabled(ctx context.Context, name string) (bool, error) {
	spec, ok := specFor(name)
	if !ok {
		return false, nil
	}
	on, cfg, err := s.toolConfig(spec)
	if err != nil || !on {
		return false, err
	}
	return spec.ready == nil || spec.ready(ctx, s, cfg) == nil, nil
}

// Tools lists every tool for the app.
func (s *Service) Tools(ctx context.Context) ([]ToolInfo, error) {
	out := make([]ToolInfo, 0, len(toolSpecs))
	for i := range toolSpecs {
		spec := &toolSpecs[i]
		on, cfg, err := s.toolConfig(spec)
		if err != nil {
			return nil, err
		}
		info := ToolInfo{Name: spec.Name, Title: spec.Title, About: spec.About, DefaultDescription: spec.Description,
			Enabled: on, Fields: spec.Fields, Config: map[string]string{}, SecretsSet: []string{}}
		for _, f := range spec.Fields {
			if f.Kind == "secret" {
				if cfg[f.Key] != "" {
					info.SecretsSet = append(info.SecretsSet, f.Key)
				}
				continue
			}
			info.Config[f.Key] = cfg[f.Key]
		}
		if spec.ready != nil {
			if err := spec.ready(ctx, s, cfg); err != nil {
				info.NotReady = err.Error()
			}
		}
		info.Offered = on && info.NotReady == ""
		out = append(out, info)
	}
	return out, nil
}

// ErrUnknownTool: no tool by that name.
var ErrUnknownTool = errors.New("unknown tool")

// SaveTool stores name's settings. A secret left out of config keeps its
// stored value; set it to "" explicitly via clear to remove it.
func (s *Service) SaveTool(name string, enabled bool, config map[string]string, clear []string) error {
	spec, ok := specFor(name)
	if !ok {
		return ErrUnknownTool
	}
	_, old, _, err := database.GetToolSetting(s.db, name)
	if err != nil {
		return err
	}
	next := map[string]string{}
	for _, f := range spec.Fields {
		v, given := config[f.Key]
		if f.Kind == "secret" && !given {
			v = old[f.Key]
		}
		v = strings.TrimSpace(v)
		if f.Kind == "number" && v != "" {
			if n, err := strconv.ParseFloat(v, 64); err != nil || n <= 0 {
				return fmt.Errorf("%s must be a positive number", f.Label)
			}
		}
		if f.Kind == "url" && v != "" && !strings.HasPrefix(v, "http://") && !strings.HasPrefix(v, "https://") {
			return fmt.Errorf("%s must start with http:// or https://", f.Label)
		}
		if v != "" && v != f.Default {
			next[f.Key] = v
		}
	}
	for _, k := range clear {
		delete(next, k)
	}
	return database.SaveToolSetting(s.db, name, enabled, next)
}

// ToolDefs lists the tools the model is offered: enabled and ready.
func (s *Service) ToolDefs(ctx context.Context) ([]ToolDef, error) {
	out := []ToolDef{}
	for i := range toolSpecs {
		spec := &toolSpecs[i]
		on, cfg, err := s.toolConfig(spec)
		if err != nil {
			return nil, err
		}
		if !on || (spec.ready != nil && spec.ready(ctx, s, cfg) != nil) {
			continue
		}
		desc := spec.Description
		if d := strings.TrimSpace(cfg["description"]); d != "" {
			desc = d
		}
		out = append(out, ToolDef{Name: spec.Name, Description: desc, Input: spec.Input})
	}
	return out, nil
}

// RunTool runs one call. Errors are for the model to read.
func (s *Service) RunTool(ctx context.Context, name string, call ToolCall) (ToolResult, error) {
	spec, ok := specFor(name)
	if !ok {
		return ToolResult{}, ErrUnknownTool
	}
	on, cfg, err := s.toolConfig(spec)
	if err != nil {
		return ToolResult{}, err
	}
	if !on {
		return ToolResult{}, fmt.Errorf("%s is turned off in super-badger's settings", name)
	}
	if spec.ready != nil {
		if err := spec.ready(ctx, s, cfg); err != nil {
			return ToolResult{}, fmt.Errorf("%s isn't set up: %w", name, err)
		}
	}
	// The station whose session this is, for its directory and decoder. A
	// subagent's session isn't a station's: the zero Station (opencode's
	// default directory, the default decoder).
	st, err := database.GetStationBySession(s.db, call.SessionID)
	if err != nil {
		st = database.Station{}
	}
	return spec.run(ctx, s, st, call.Input, cfg)
}

func cfgInt(cfg map[string]string, key string, fallback int) int {
	if n, err := strconv.Atoi(cfg[key]); err == nil && n > 0 {
		return n
	}
	return fallback
}

// ---- generate_image ----

var unsafeName = regexp.MustCompile(`[^a-z0-9]+`)

// imageFileName makes a file name from name (or prompt), unique by time.
func imageFileName(name, prompt string, now time.Time) string {
	base := strings.ToLower(strings.TrimSpace(name))
	if base == "" {
		base = strings.ToLower(prompt)
	}
	base = strings.Trim(unsafeName.ReplaceAllString(base, "-"), "-")
	if len(base) > 48 {
		base = strings.TrimRight(base[:48], "-")
	}
	if base == "" {
		base = "image"
	}
	return base + "-" + now.Format("20060102-150405")
}

func runGenerateImage(ctx context.Context, s *Service, st database.Station, raw json.RawMessage, cfg map[string]string) (ToolResult, error) {
	var in struct {
		Prompt string `json:"prompt"`
		Size   string `json:"size"`
		Name   string `json:"name"`
	}
	if err := json.Unmarshal(raw, &in); err != nil || strings.TrimSpace(in.Prompt) == "" {
		return ToolResult{}, errors.New("prompt is required")
	}
	size := strings.TrimSpace(in.Size)
	if size == "" {
		size = cfg["size"]
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(cfgInt(cfg, "timeout_seconds", 600))*time.Second)
	defer cancel()

	body, _ := json.Marshal(map[string]any{
		"model": cfg["model"], "prompt": in.Prompt, "size": size, "n": 1, "response_format": "b64_json",
	})
	req, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(cfg["base_url"], "/")+"/images/generations", bytes.NewReader(body))
	if err != nil {
		return ToolResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if k := cfg["api_key"]; k != "" {
		req.Header.Set("Authorization", "Bearer "+k)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return ToolResult{}, fmt.Errorf("image API: %w", err)
	}
	defer resp.Body.Close()
	rawResp, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return ToolResult{}, err
	}
	if resp.StatusCode >= 300 {
		return ToolResult{}, fmt.Errorf("image API: status %d: %s", resp.StatusCode, strings.TrimSpace(string(rawResp[:min(len(rawResp), 300)])))
	}
	var out struct {
		Data []struct {
			B64 string `json:"b64_json"`
			URL string `json:"url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rawResp, &out); err != nil || len(out.Data) == 0 {
		return ToolResult{}, errors.New("image API: no image in its answer")
	}
	var img []byte
	switch d := out.Data[0]; {
	case d.B64 != "":
		img, err = base64.StdEncoding.DecodeString(d.B64)
	case d.URL != "":
		img, err = fetchURL(ctx, d.URL)
	default:
		err = errors.New("no b64_json or url")
	}
	if err != nil {
		return ToolResult{}, fmt.Errorf("image API: %w", err)
	}
	mime := http.DetectContentType(img)
	if !opencode.IsImageMime(mime) {
		return ToolResult{}, fmt.Errorf("image API: answer is %s, not an image", mime)
	}

	file := path.Join(filepath.ToSlash(cfg["save_dir"]), imageFileName(in.Name, in.Prompt, time.Now())+imageExt(mime))
	saved, err := s.oc.WriteFile(ctx, st.Directory, file, img)
	if err != nil {
		return ToolResult{}, fmt.Errorf("saving the image: %w", err)
	}
	return ToolResult{
		Content:  fmt.Sprintf("Generated the image and showed it to the user. Saved at %s (%s, %d KB).", saved, mime, len(img)/1024),
		Metadata: showImages(ToolImage{Path: saved, Mime: mime, Name: filepath.Base(saved)}),
	}, nil
}

func fetchURL(ctx context.Context, u string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("GET %s: status %d", u, resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 64<<20))
}

func imageExt(mime string) string {
	switch mime {
	case "image/jpeg":
		return ".jpg"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	default:
		return ".png"
	}
}

// ---- show_image / decode_image ----

// readImage reads an image file through opencode: p absolute, or relative
// to dir.
func (s *Service) readImage(ctx context.Context, dir, p string, maxMB int) (abs string, data []byte, mime string, err error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", nil, "", errors.New("path is required")
	}
	abs = p
	if !filepath.IsAbs(abs) {
		if dir == "" {
			return "", nil, "", errors.New("give an absolute path: this session has no working directory super-badger knows")
		}
		abs = filepath.Join(dir, p)
	}
	data, err = s.oc.ReadFile(ctx, dir, p, int64(maxMB)<<20)
	if err != nil {
		var ae *opencode.APIError
		if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
			return "", nil, "", fmt.Errorf("%s: no such file", p)
		}
		return "", nil, "", fmt.Errorf("reading %s: %w", p, err)
	}
	mime = http.DetectContentType(data)
	if !opencode.IsImageMime(mime) {
		return "", nil, "", fmt.Errorf("%s isn't an image (%s)", p, mime)
	}
	return abs, data, mime, nil
}

func runShowImage(ctx context.Context, s *Service, st database.Station, raw json.RawMessage, cfg map[string]string) (ToolResult, error) {
	var in struct {
		Path string `json:"path"`
	}
	_ = json.Unmarshal(raw, &in)
	abs, _, mime, err := s.readImage(ctx, st.Directory, in.Path, cfgInt(cfg, "max_mb", 20))
	if err != nil {
		return ToolResult{}, err
	}
	return ToolResult{
		Content:  "Showed " + abs + " to the user.",
		Metadata: showImages(ToolImage{Path: abs, Mime: mime, Name: filepath.Base(abs)}),
	}, nil
}

func runDecodeImage(ctx context.Context, s *Service, st database.Station, raw json.RawMessage, cfg map[string]string) (ToolResult, error) {
	var in struct {
		Attachment int    `json:"attachment"`
		Path       string `json:"path"`
		Question   string `json:"question"`
	}
	_ = json.Unmarshal(raw, &in)
	dec, ep, err := s.decoderFor(ctx, st)
	if err != nil {
		return ToolResult{}, err
	}

	var f opencode.PromptFile
	switch {
	case in.Path != "":
		abs, data, mime, err := s.readImage(ctx, st.Directory, in.Path, cfgInt(cfg, "max_mb", 20))
		if err != nil {
			return ToolResult{}, err
		}
		f = opencode.PromptFile{Data: base64.StdEncoding.EncodeToString(data), Mime: mime, Name: filepath.Base(abs)}
	case in.Attachment > 0:
		if st.OpencodeSessionID == "" {
			return ToolResult{}, errors.New("this session isn't a station's, so it has no attachments to look up; give a path")
		}
		f, err = s.attachment(ctx, st.OpencodeSessionID, in.Attachment, cfgInt(cfg, "history", 50))
		if err != nil {
			return ToolResult{}, err
		}
	default:
		return ToolResult{}, errors.New("give attachment (the image's number) or path")
	}

	desc, err := describeImage(ctx, dec, ep, f, in.Question)
	if err != nil {
		return ToolResult{}, fmt.Errorf("image decode model %q: %w", dec.Name, err)
	}
	return ToolResult{Content: fmt.Sprintf("[%s, from the image decode model %q]\n%s", f.Name, dec.Name, desc)}, nil
}

// attachment finds image n (from 1) of the latest of the session's last
// `history` messages the user attached images to.
func (s *Service) attachment(ctx context.Context, sessionID string, n, history int) (opencode.PromptFile, error) {
	page, err := s.oc.Messages(ctx, sessionID, opencode.MessagesParams{Limit: history})
	if err != nil {
		return opencode.PromptFile{}, err
	}
	for _, m := range page.Messages { // newest first
		imgs := opencode.UserImages(m)
		if len(imgs) == 0 {
			continue
		}
		if n > len(imgs) {
			return opencode.PromptFile{}, fmt.Errorf("the latest message with images has %d image(s), not %d", len(imgs), n)
		}
		a := imgs[n-1]
		data := a.Data
		if data == "" {
			for _, u := range []string{a.URI, a.Source.URI} {
				if meta, d, ok := strings.Cut(strings.TrimPrefix(u, "data:"), ","); ok && strings.HasPrefix(u, "data:") && strings.HasSuffix(meta, ";base64") {
					data = d
					break
				}
			}
		}
		if data == "" {
			return opencode.PromptFile{}, fmt.Errorf("image %d isn't stored inline; ask about it by path", n)
		}
		name := a.Name
		if name == "" {
			name = fmt.Sprintf("image %d", n)
		}
		return opencode.PromptFile{Data: data, Mime: a.Mime, Name: name}, nil
	}
	return opencode.PromptFile{}, fmt.Errorf("no message with images in the last %d messages", history)
}
