package opencode

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

// Images in a transcript (a user's attachments, a tool's file output, an
// image opencode's image_generate tool saved) reach clients as `image`
// parts carrying a URL on this server, /media/<id>, never the bytes
// themselves: history pages stay small, and the same image is fetched (and
// cached by the client) once. The id is a hash of where the image lives, and
// MediaSource maps it back. Only images a translated transcript has
// referenced can be fetched, so /media is not a general file reader.
//
// The registry is in memory. After a restart an id resolves again as soon
// as the history holding it is translated, which every client does on
// (re)connect.

// MediaSource is where one image's bytes are.
type MediaSource struct {
	Mime string
	// Exactly one of these is set.
	Data string // inline base64
	Path string // a file on this machine (opencode's own)
	Hash string // an opencode media blob (GET /api/experimental/media/<hash>)
}

const (
	mediaMaxEntries    = 4096
	mediaMaxInlineSize = 256 << 20 // base64 chars held for inline images
)

type mediaStore struct {
	mu     sync.Mutex
	byID   map[string]MediaSource
	order  []string // insertion order, for eviction
	inline int
}

var media = &mediaStore{byID: map[string]MediaSource{}}

func (m *mediaStore) put(key string, src MediaSource) string {
	sum := sha256.Sum256([]byte(key))
	id := hex.EncodeToString(sum[:16])
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.byID[id]; ok {
		return id
	}
	m.byID[id] = src
	m.order = append(m.order, id)
	m.inline += len(src.Data)
	for len(m.order) > 1 && (len(m.order) > mediaMaxEntries || m.inline > mediaMaxInlineSize) {
		old := m.order[0]
		m.order = m.order[1:]
		m.inline -= len(m.byID[old].Data)
		delete(m.byID, old)
	}
	return id
}

// LookupMedia resolves a /media id.
func LookupMedia(id string) (MediaSource, bool) {
	media.mu.Lock()
	defer media.mu.Unlock()
	src, ok := media.byID[id]
	return src, ok
}

// MediaURL is the server-relative URL clients load media id from.
func MediaURL(id string) string { return "/media/" + id }

// IsImageMime reports whether mime is an image type a client can show.
func IsImageMime(mime string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(mime)), "image/")
}

// IsVideoMime reports whether mime is a video type.
func IsVideoMime(mime string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(mime)), "video/")
}

var videoExts = map[string]string{
	".mp4":  "video/mp4",
	".m4v":  "video/mp4",
	".webm": "video/webm",
	".mkv":  "video/x-matroska",
	".mov":  "video/quicktime",
}

// ShowableMime returns the type of a file the chat can show, an image or a
// video, from its first bytes (head) and name; ok is false for anything
// else. Videos are also taken by extension: not every container sniffs
// (QuickTime doesn't).
func ShowableMime(head []byte, path string) (mime string, ok bool) {
	mime = http.DetectContentType(head)
	if IsImageMime(mime) || IsVideoMime(mime) {
		return mime, true
	}
	if m, isVideo := videoExts[strings.ToLower(filepath.Ext(path))]; isVideo {
		return m, true
	}
	return mime, false
}

var mediaHashRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

// registerURI registers an image given as a URI (data:, file:, media:, or a
// bare absolute path). ok is false for anything else.
func registerURI(mime, uri string) (id string, ok bool) {
	switch {
	case strings.HasPrefix(uri, "data:"):
		meta, data, found := strings.Cut(strings.TrimPrefix(uri, "data:"), ",")
		if !found || !strings.HasSuffix(meta, ";base64") {
			return "", false
		}
		if mime == "" {
			mime = strings.TrimSuffix(meta, ";base64")
		}
		return media.put("data:"+data, MediaSource{Mime: mime, Data: data}), true
	case strings.HasPrefix(uri, "media:"):
		h := strings.TrimPrefix(strings.TrimPrefix(uri, "media:"), "//")
		if !mediaHashRe.MatchString(h) {
			return "", false
		}
		return media.put("media:"+h, MediaSource{Mime: mime, Hash: h}), true
	case strings.HasPrefix(uri, "file:"):
		u, err := url.Parse(uri)
		if err != nil || u.Path == "" {
			return "", false
		}
		return registerPath(mime, u.Path)
	case filepath.IsAbs(uri):
		return registerPath(mime, uri)
	}
	return "", false
}

func registerPath(mime, path string) (string, bool) {
	path = filepath.Clean(path)
	if !filepath.IsAbs(path) {
		return "", false
	}
	if mime == "" {
		mime = mimeFromExt(path)
	}
	return media.put("file:"+path, MediaSource{Mime: mime, Path: path}), true
}

// registerAttachment registers a stored attachment, whichever way opencode
// kept it.
func registerAttachment(f FileAttachment) (string, bool) {
	if f.Data != "" {
		return media.put("data:"+f.Data, MediaSource{Mime: f.Mime, Data: f.Data}), true
	}
	for _, u := range []string{f.URI, f.Source.URI} {
		if u != "" {
			if id, ok := registerURI(f.Mime, u); ok {
				return id, true
			}
		}
	}
	return "", false
}

func mimeFromExt(path string) string {
	if m, ok := videoExts[strings.ToLower(filepath.Ext(path))]; ok {
		return m
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	default:
		return "image/png"
	}
}

// savedVideoRe finds the file opencode's video tool wrote, in the text of
// its "Video generation" notice ("... Saved video: <path>").
var savedVideoRe = regexp.MustCompile(`(?m)Saved video: (/[^\r\n]*?)(?: \([^()\r\n]+\))?\.?\s*$`)

// generatedVideo is generatedImage for opencode's "Video generation" notice.
func generatedVideo(m Message) (path, state string, ok bool) {
	var meta struct {
		Source string `json:"source"`
		State  string `json:"state"`
		Path   string `json:"path"`
	}
	if len(m.Metadata) > 0 {
		_ = json.Unmarshal(m.Metadata, &meta)
	}
	if m.Description != "Video generation" && meta.Source != "generate_video" {
		return "", "", false
	}
	if meta.State != "" && meta.State != "completed" {
		return "", meta.State, false
	}
	if meta.State == "completed" && filepath.IsAbs(meta.Path) {
		return meta.Path, "completed", true
	}
	if sm := savedVideoRe.FindStringSubmatch(m.Text); sm != nil && filepath.IsAbs(sm[1]) {
		return sm[1], "completed", true
	}
	return "", meta.State, false
}

// savedImageRe finds the file opencode's image_generate tool wrote, in the
// text of its "Image generation" notice: "... Saved image: <path> (<model>)."
// (the same match opencode's own web UI uses).
var savedImageRe = regexp.MustCompile(`Saved image: (.+) \([^()\r\n]+\)\.`)

// generatedImage returns the image a synthetic "Image generation" notice
// reports, if it finished. state is the job's state from the notice's
// metadata ("" when it has none).
func generatedImage(m Message) (path, state string, ok bool) {
	var meta struct {
		Source string `json:"source"`
		State  string `json:"state"`
		Path   string `json:"path"`
	}
	if len(m.Metadata) > 0 {
		_ = json.Unmarshal(m.Metadata, &meta)
	}
	isImageGen := m.Description == "Image generation" ||
		meta.Source == "generate_image" || meta.Source == "experimental_image_generate"
	if !isImageGen {
		return "", "", false
	}
	if meta.State != "" && meta.State != "completed" {
		return "", meta.State, false
	}
	if sm := savedImageRe.FindStringSubmatch(m.Text); sm != nil && filepath.IsAbs(sm[1]) {
		return sm[1], "completed", true
	}
	if meta.State == "completed" && filepath.IsAbs(meta.Path) {
		return meta.Path, "completed", true
	}
	return "", meta.State, false
}

// GeneratedImagePaths returns the files finished "Image generation" notices
// among msgs report (cleaned absolute paths): images the chat already shows
// under the notice.
func GeneratedImagePaths(msgs []Message) map[string]bool {
	out := map[string]bool{}
	for _, m := range msgs {
		if m.Type != "synthetic" {
			continue
		}
		if path, _, ok := generatedImage(m); ok {
			out[filepath.Clean(path)] = true
		}
	}
	return out
}

// InlineImageURL registers an inline (base64) image and returns its /media
// URL: for images that aren't in opencode yet (a queued message's).
func InlineImageURL(mime, data string) string {
	return MediaURL(media.put("data:"+data, MediaSource{Mime: mime, Data: data}))
}

// AttachmentURLs returns /media URLs for the images among files.
func AttachmentURLs(files []FileAttachment) []string {
	var out []string
	for _, f := range files {
		if !IsImageMime(f.Mime) {
			continue
		}
		if id, ok := registerAttachment(f); ok {
			out = append(out, MediaURL(id))
		}
	}
	return out
}
