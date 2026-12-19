package station

// edit_image: send an image (a file in the station's directory, the user's
// attachment, or inline base64) plus an instruction to the image bridge
// configured under the image model's settings (ToolImageModel), and show
// the edited picture in the chat.
//
// The bridge's /v1/images/generations also takes image_b64 now, but a
// bridge that predates that silently ignores the field and answers 200 with
// an unrelated text-to-image result, so there's no error to fall back on.
// /v1/images/edits (multipart) exists on both, so it goes first;
// generations with image_b64 is the fallback for a bridge that has no
// /edits (404/405/501).

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"path/filepath"
	"strings"
	"time"

	"main/database"
	"main/opencode"
)

const ToolEditImage = "edit_image"

const editImageTimeout = 15 * time.Minute

func init() {
	toolSpecs = append(toolSpecs, toolSpec{
		Name:   ToolEditImage,
		Title:  "Edit images",
		OnText: "On: the model has edit_image",
		About: "Lets the model edit an image with the image model's server (\"make the sky purple\"): one the " +
			"user attached or a file. Uses the Image generation settings' URL and model, so it's offered only " +
			"while those are set.",
		Description: "Edit an existing image by instruction (\"remove the hat\", \"make it night\") and show the " +
			"result to the user in the chat. Give the image as attachment (1 for the first image the user attached " +
			"to their latest message with images) or image_path (a file, relative to the working directory or " +
			"absolute). The edited image is saved beside the original (or in the working directory) and shown. " +
			"Editing takes a minute or more.",
		Input: schema([]string{"prompt"}, map[string]any{
			"prompt":     prop("string", "What to change, as an instruction."),
			"attachment": prop("integer", "Which image the user attached to their latest message with images, from 1."),
			"image_path": prop("string", "An image file's path, relative to the working directory or absolute."),
			"image_b64":  prop("string", "The image as base64 PNG or JPEG, no data: prefix. Prefer attachment or image_path."),
			"strength":   prop("number", "How far to move from the original, 0 to 1. Omit unless asked."),
		}),
		Fields: []ToolField{
			{Key: "max_mb", Label: "Largest image (MB)", Kind: "number", Default: "20"},
			{Key: "history", Label: "Messages searched for attachments", Kind: "number", Default: "50"},
			descriptionField,
		},
		DefaultEnabled: true,
		ready: func(ctx context.Context, s *Service, _ map[string]string) error {
			m, err := s.ImageModel(ctx)
			if err != nil {
				return err
			}
			if m == nil {
				return errors.New("needs the Image generation tool set up (URL and model)")
			}
			return nil
		},
		run: runEditImage,
	})
}

type editImageInput struct {
	Prompt     string   `json:"prompt"`
	Attachment int      `json:"attachment"`
	ImagePath  string   `json:"image_path"`
	ImageB64   string   `json:"image_b64"`
	Strength   *float64 `json:"strength"`
}

func runEditImage(ctx context.Context, s *Service, st database.Station, raw json.RawMessage, cfg map[string]string) (ToolResult, error) {
	var in editImageInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return ToolResult{}, fmt.Errorf("bad input: %w", err)
	}
	in.Prompt = strings.TrimSpace(in.Prompt)
	if in.Prompt == "" {
		return ToolResult{}, errors.New("prompt is required")
	}
	if in.Strength != nil && (*in.Strength < 0 || *in.Strength > 1) {
		return ToolResult{}, errors.New("strength must be between 0 and 1")
	}
	m, err := s.ImageModel(ctx)
	if err != nil || m == nil {
		return ToolResult{}, errors.New("the image model isn't set up")
	}

	var src []byte
	srcPath := ""
	switch {
	case in.ImagePath != "":
		abs, data, _, err := s.readImage(ctx, st.Directory, in.ImagePath, cfgInt(cfg, "max_mb", 20))
		if err != nil {
			return ToolResult{}, err
		}
		src, srcPath = data, abs
	case in.Attachment > 0:
		if st.OpencodeSessionID == "" {
			return ToolResult{}, errors.New("this session isn't a station's, so it has no attachments; give image_path")
		}
		f, err := s.attachment(ctx, st.OpencodeSessionID, in.Attachment, cfgInt(cfg, "history", 50))
		if err != nil {
			return ToolResult{}, err
		}
		if src, err = base64.StdEncoding.DecodeString(f.Data); err != nil {
			return ToolResult{}, fmt.Errorf("attachment %d isn't valid base64: %w", in.Attachment, err)
		}
	case in.ImageB64 != "":
		b := in.ImageB64
		if i := strings.Index(b, ","); strings.HasPrefix(b, "data:") && i >= 0 {
			b = b[i+1:]
		}
		var err error
		if src, err = base64.StdEncoding.DecodeString(strings.TrimSpace(b)); err != nil {
			return ToolResult{}, fmt.Errorf("image_b64 isn't valid base64: %w", err)
		}
	default:
		return ToolResult{}, errors.New("give attachment, image_path or image_b64")
	}
	if !opencode.IsImageMime(http.DetectContentType(src)) {
		return ToolResult{}, errors.New("that isn't an image")
	}

	ctx, cancel := context.WithTimeout(ctx, editImageTimeout)
	defer cancel()
	out, err := bridgeEdit(ctx, http.DefaultClient, m, in, src)
	if err != nil {
		return ToolResult{}, fmt.Errorf("image edit (%s): %w", m.BaseURL, err)
	}
	mime := http.DetectContentType(out)
	if !opencode.IsImageMime(mime) {
		return ToolResult{}, fmt.Errorf("image edit (%s): the answer isn't an image (%s)", m.BaseURL, mime)
	}

	ext := ".png"
	switch mime {
	case "image/jpeg":
		ext = ".jpg"
	case "image/webp":
		ext = ".webp"
	}
	name := fmt.Sprintf("edited-%s%s", time.Now().Format("20060102-150405"), ext)
	img := ToolImage{Mime: mime, Name: name}
	content := "Edited the image and showed it to the user."
	if st.Directory != "" || srcPath != "" {
		dest := name
		if srcPath != "" {
			dest = filepath.Join(filepath.Dir(srcPath), name)
		}
		if abs, err := s.oc.WriteFile(ctx, st.Directory, dest, out); err == nil {
			img.Path, img.Name = abs, filepath.Base(abs)
			content = "Edited the image, saved it as " + abs + " and showed it to the user. Pass that path as image_path to edit it further."
		}
	}
	if img.Path == "" {
		img.Data = base64.StdEncoding.EncodeToString(out)
	}
	return ToolResult{Content: content, Metadata: showImages(img)}, nil
}

// bridgeEdit asks the images API at m.BaseURL (".../v1") to edit src.
func bridgeEdit(ctx context.Context, hc *http.Client, m *ImageModel, in editImageInput, src []byte) ([]byte, error) {
	base := strings.TrimRight(m.BaseURL, "/")
	out, status, err := editsMultipart(ctx, hc, base+"/images/edits", m, in, src)
	if err == nil {
		return out, nil
	}
	if status != http.StatusNotFound && status != http.StatusMethodNotAllowed && status != http.StatusNotImplemented {
		return nil, err
	}
	out, _, err2 := editsGenerations(ctx, hc, base+"/images/generations", m, in, src)
	if err2 != nil {
		return nil, fmt.Errorf("%v; then via generations: %w", err, err2)
	}
	return out, nil
}

func editsMultipart(ctx context.Context, hc *http.Client, url string, m *ImageModel, in editImageInput, src []byte) ([]byte, int, error) {
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	mime := http.DetectContentType(src)
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", `form-data; name="image"; filename="image`+map[string]string{"image/jpeg": ".jpg", "image/webp": ".webp"}[mime]+`"`)
	if mime != "image/png" && mime != "image/jpeg" && mime != "image/webp" {
		mime = "application/octet-stream"
	}
	h.Set("Content-Type", mime)
	fw, err := w.CreatePart(h)
	if err != nil {
		return nil, 0, err
	}
	_, _ = fw.Write(src)
	_ = w.WriteField("prompt", in.Prompt)
	_ = w.WriteField("model", m.ModelID)
	if in.Strength != nil {
		_ = w.WriteField("strength", fmt.Sprint(*in.Strength))
	}
	_ = w.Close()
	return postImages(ctx, hc, url, m, w.FormDataContentType(), &body)
}

func editsGenerations(ctx context.Context, hc *http.Client, url string, m *ImageModel, in editImageInput, src []byte) ([]byte, int, error) {
	req := map[string]any{"prompt": in.Prompt, "model": m.ModelID, "image_b64": base64.StdEncoding.EncodeToString(src)}
	if in.Strength != nil {
		req["strength"] = *in.Strength
	}
	b, _ := json.Marshal(req)
	return postImages(ctx, hc, url, m, "application/json", bytes.NewReader(b))
}

// postImages POSTs and returns the first image of an OpenAI images answer,
// with the HTTP status (0 when the request itself failed).
func postImages(ctx context.Context, hc *http.Client, url string, m *ImageModel, ctype string, body io.Reader) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, "POST", url, body)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", ctype)
	if m.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+m.APIKey)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 100<<20))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	var ans struct {
		Data []struct {
			B64 string `json:"b64_json"`
		} `json:"data"`
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(raw, &ans)
	if resp.StatusCode >= 300 {
		msg := ans.Error.Message
		if msg == "" {
			msg = strings.TrimSpace(string(raw[:min(len(raw), 200)]))
		}
		return nil, resp.StatusCode, fmt.Errorf("HTTP %d: %s", resp.StatusCode, msg)
	}
	if len(ans.Data) == 0 || ans.Data[0].B64 == "" {
		return nil, resp.StatusCode, errors.New("the answer has no image (b64_json)")
	}
	img, err := base64.StdEncoding.DecodeString(ans.Data[0].B64)
	if err != nil {
		return nil, resp.StatusCode, fmt.Errorf("the image isn't valid base64: %w", err)
	}
	return img, resp.StatusCode, nil
}
