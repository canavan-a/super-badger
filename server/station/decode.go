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
	`style and anything unusual, precisely and without guessing. If a question about the image ` +
	`follows, make sure the description answers it.`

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
	return s.preparePromptReporting(ctx, st, text, files, nil)
}

// preparePromptReporting is preparePrompt, calling decoding (when not nil)
// just before the decoder is asked: the images are about to take a while.
func (s *Service) preparePromptReporting(ctx context.Context, st database.Station, text string, files []opencode.PromptFile, decoding func()) (opencode.PromptInput, error) {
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
	dec, ep, err := s.decoderFor(ctx, st)
	if err != nil {
		return opencode.PromptInput{}, err
	}
	if decoding != nil {
		decoding()
	}
	// The model can ask the decoder more about an image when the
	// decode_image tool is on.
	followUp := ""
	if on, _ := s.toolEnabled(ctx, ToolDecodeImage); on {
		followUp = fmt.Sprintf(" To ask about it, call %s with attachment set to its number.", ToolDecodeImage)
	}

	var b strings.Builder
	b.WriteString(text)
	images := make([]map[string]string, 0, len(files))
	decoded := make([]map[string]string, 0, len(files))
	for i, f := range files {
		desc, err := describeImage(ctx, dec, ep, f, text)
		if err != nil {
			return opencode.PromptInput{}, fmt.Errorf("image decode model %q, image %d: %w", dec.Name, i+1, err)
		}
		fmt.Fprintf(&b, "\n\n[Image %d, described by the image decode model %q. You can't see the image itself; this description is what you have of it.%s]\n%s", i+1, dec.Name, followUp, desc)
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

// decoderFor resolves st's decoder (its own, else the default) and the
// endpoint of its provider. st may be the zero Station (a session that
// isn't a station's): then it's the default.
func (s *Service) decoderFor(ctx context.Context, st database.Station) (*database.ImageDecoder, providerEndpoint, error) {
	dec, err := database.ImageDecoderFor(s.db, st)
	if err != nil {
		return nil, providerEndpoint{}, err
	}
	if dec == nil {
		return nil, providerEndpoint{}, errNoDecoder
	}
	endpoints, err := s.providerEndpoints(ctx)
	if err != nil {
		return nil, providerEndpoint{}, err
	}
	ep, ok := endpoints[dec.ProviderID]
	if !ok || ep.BaseURL == "" {
		return nil, providerEndpoint{}, fmt.Errorf("image decode model %q: provider %s has no endpoint in opencode's config", dec.Name, dec.ProviderID)
	}
	return dec, ep, nil
}

// describeImage asks dec about one image: its prompt (or the default), with
// question (the user's message, or the model's question) appended.
func describeImage(ctx context.Context, dec *database.ImageDecoder, ep providerEndpoint, f opencode.PromptFile, question string) (string, error) {
	prompt := dec.Prompt
	if strings.TrimSpace(prompt) == "" {
		prompt = DefaultDecodePrompt
	}
	if q := strings.TrimSpace(question); q != "" {
		prompt += "\n\nThe question about it: " + q
	}
	return decodeImage(ctx, ep, *dec, prompt, f)
}

// decodeImage asks a vision model (OpenAI chat completions, as llama.cpp's
// server and every openai-compatible provider speak it) to describe one
// image, with dec's length cap, temperature and timeout.
func decodeImage(ctx context.Context, ep providerEndpoint, dec database.ImageDecoder, prompt string, f opencode.PromptFile) (string, error) {
	timeout := time.Duration(dec.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req := map[string]any{
		"model": dec.ModelID,
		"messages": []map[string]any{{
			"role": "user",
			"content": []map[string]any{
				{"type": "text", "text": prompt},
				{"type": "image_url", "image_url": map[string]string{"url": "data:" + f.Mime + ";base64," + f.Data}},
			},
		}},
		"temperature": dec.Temperature,
		"stream":      false,
	}
	if dec.MaxTokens > 0 {
		req["max_tokens"] = dec.MaxTokens
	}
	body, _ := json.Marshal(req)
	return chatCompletion(ctx, ep, body)
}

// chatCompletion posts an OpenAI chat-completions body to ep and returns
// the first choice's text.
func chatCompletion(ctx context.Context, ep providerEndpoint, body []byte) (string, error) {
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
