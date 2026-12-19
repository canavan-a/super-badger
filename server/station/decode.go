package station

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"main/database"
	"main/opencode"
)

// Images for a station whose model can't take image input go through an
// image decoder first (database.ImageDecoder: a vision model on its own
// provider). The server sends each image to the decoder's OpenAI-compatible
// endpoint, and the station's model gets the user's text plus one
// description per image. The images themselves and the descriptions are kept
// in the message's metadata (which the model never sees), so the chat still
// shows the images, and what the decoder saw, from history.

// DefaultDecodePrompt is what a decoder is asked when it has no prompt of
// its own.
const DefaultDecodePrompt = `Describe this image for another AI model that cannot see it. ` +
	`Transcribe all visible text exactly. Describe the subject, layout, objects, people, colors, ` +
	`style and anything unusual, precisely and without guessing. If the user's message below asks ` +
	`something about the image, make sure the description answers it.`

// decodeTimeout bounds one image's description; generous, since the
// decoder's model may have to load first.
const decodeTimeout = 5 * time.Minute

// MetadataKey is where super-badger keeps its own fields in a message's
// metadata (see opencode/translate.go's userDisplay).
const MetadataKey = "superbadger"

// errNoDecoder: images were sent to a station that can't see them and has no
// decoder to describe them.
var errNoDecoder = errors.New("this station's model can't take images and there's no image decode model: add one with + → New image decode model")

// modelTakesImages reports whether providerID/modelID accepts image input,
// per opencode's model capabilities.
func (s *Service) modelTakesImages(ctx context.Context, providerID, modelID string) (bool, error) {
	models, err := s.oc.Models(ctx)
	if err != nil {
		return false, err
	}
	for _, m := range models {
		if m.ProviderID == providerID && m.ID == modelID {
			for _, in := range m.Capabilities.Input {
				if in == "image" {
					return true, nil
				}
			}
			return false, nil
		}
	}
	return false, fmt.Errorf("model %s/%s isn't in opencode's config", providerID, modelID)
}

// checkImages fails fast (when the message is queued, not when it's sent)
// for images that couldn't be delivered: the station's model can't see
// them and there's no decoder.
func (s *Service) checkImages(ctx context.Context, st database.Station) error {
	ok, err := s.modelTakesImages(ctx, st.ProviderID, st.ModelID)
	if err != nil || ok {
		return err
	}
	dec, err := database.ImageDecoderFor(s.db, st)
	if err != nil {
		return err
	}
	if dec == nil {
		return errNoDecoder
	}
	return nil
}

// preparePrompt builds what goes to opencode for text + files on st: the
// files attached as they are when st's model takes images, else each one
// described by st's decoder.
func (s *Service) preparePrompt(ctx context.Context, st database.Station, text string, files []opencode.PromptFile) (opencode.PromptInput, error) {
	if len(files) == 0 {
		return opencode.PromptInput{Text: text}, nil
	}
	direct, err := s.modelTakesImages(ctx, st.ProviderID, st.ModelID)
	if err != nil {
		return opencode.PromptInput{}, err
	}
	if direct {
		return opencode.PromptInput{Text: text, Files: files}, nil
	}
	dec, err := database.ImageDecoderFor(s.db, st)
	if err != nil {
		return opencode.PromptInput{}, err
	}
	if dec == nil {
		return opencode.PromptInput{}, errNoDecoder
	}
	endpoints, err := s.providerEndpoints(ctx)
	if err != nil {
		return opencode.PromptInput{}, err
	}
	ep, ok := endpoints[dec.ProviderID]
	if !ok || ep.BaseURL == "" {
		return opencode.PromptInput{}, fmt.Errorf("image decode model %q: provider %s has no endpoint in opencode's config", dec.Name, dec.ProviderID)
	}

	prompt := dec.Prompt
	if strings.TrimSpace(prompt) == "" {
		prompt = DefaultDecodePrompt
	}
	if strings.TrimSpace(text) != "" {
		prompt += "\n\nThe user's message: " + text
	}

	var b strings.Builder
	b.WriteString(text)
	images := make([]map[string]string, 0, len(files))
	decoded := make([]map[string]string, 0, len(files))
	for i, f := range files {
		desc, err := decodeImage(ctx, ep, dec.ModelID, prompt, f)
		if err != nil {
			return opencode.PromptInput{}, fmt.Errorf("image decode model %q, image %d: %w", dec.Name, i+1, err)
		}
		fmt.Fprintf(&b, "\n\n[Image %d, described by the image decode model %q. You can't see the image itself; this description is all you have of it.]\n%s", i+1, dec.Name, desc)
		images = append(images, map[string]string{"data": f.Data, "mime": f.Mime, "name": f.Name})
		decoded = append(decoded, map[string]string{"decoder": dec.Name, "text": desc})
	}
	return opencode.PromptInput{
		Text: strings.TrimLeft(b.String(), "\n"),
		Metadata: map[string]any{MetadataKey: map[string]any{
			"text":    text,
			"images":  images,
			"decoded": decoded,
		}},
	}, nil
}

// decodeImage asks a vision model (OpenAI chat completions, as llama.cpp's
// server and every openai-compatible provider speak it) to describe one
// image.
func decodeImage(ctx context.Context, ep providerEndpoint, model, prompt string, f opencode.PromptFile) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, decodeTimeout)
	defer cancel()
	body, _ := json.Marshal(map[string]any{
		"model": model,
		"messages": []map[string]any{{
			"role": "user",
			"content": []map[string]any{
				{"type": "text", "text": prompt},
				{"type": "image_url", "image_url": map[string]string{"url": "data:" + f.Mime + ";base64," + f.Data}},
			},
		}},
		"max_tokens":  1024,
		"temperature": 0.2,
		"stream":      false,
	})
	req, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(ep.BaseURL, "/")+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if ep.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+ep.APIKey)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("status %d: %s", resp.StatusCode, strings.TrimSpace(string(raw[:min(len(raw), 300)])))
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("bad response: %w", err)
	}
	if len(out.Choices) == 0 || strings.TrimSpace(out.Choices[0].Message.Content) == "" {
		return "", errors.New("empty description")
	}
	return strings.TrimSpace(out.Choices[0].Message.Content), nil
}

// CreateDecoder adds an image decoder after checking its model takes image
// input.
func (s *Service) CreateDecoder(ctx context.Context, name, providerID, modelID, prompt string) (database.ImageDecoder, error) {
	ok, err := s.modelTakesImages(ctx, providerID, modelID)
	if err != nil {
		return database.ImageDecoder{}, err
	}
	if !ok {
		return database.ImageDecoder{}, fmt.Errorf("%s/%s doesn't take image input, so it can't decode images", providerID, modelID)
	}
	d := database.ImageDecoder{Name: name, ProviderID: providerID, ModelID: modelID, Prompt: prompt}
	err = database.CreateImageDecoder(s.db, &d)
	return d, err
}
