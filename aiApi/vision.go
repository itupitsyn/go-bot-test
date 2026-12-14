package aiApi

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"net/http"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

// visionImageMaxSide is the longest side of an image sent to a model. The
// cloud bills by pixels and does not scale down by itself: measured
// 14.12.2026, a 4000x3000 picture cost 15 481 tokens (3.36 RUB) against
// ~1800 (0.42 RUB) for 1280x960, the size Telegram gives a photo. A picture
// sent as a file comes at full size, so it is brought down to the same.
const visionImageMaxSide = 1280

// imageDataURL is the image as a data URL, scaled down to visionImageMaxSide.
// An image that cannot be decoded goes as is: a bigger bill beats no answer.
func imageDataURL(picture []byte) string {
	picture = fitVisionImage(picture)

	return fmt.Sprintf("data:%s;base64,%s", http.DetectContentType(picture),
		base64.StdEncoding.EncodeToString(picture))
}

func fitVisionImage(picture []byte) []byte {
	source, _, err := image.Decode(bytes.NewReader(picture))
	if err != nil {
		return picture
	}

	bounds := source.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	if width <= visionImageMaxSide && height <= visionImageMaxSide {
		return picture
	}

	newWidth, newHeight := visionImageMaxSide, height*visionImageMaxSide/width
	if height > width {
		newWidth, newHeight = width*visionImageMaxSide/height, visionImageMaxSide
	}

	// White under a transparent picture: jpeg has no alpha, and a transparent
	// sticker would otherwise come out on black.
	scaled := image.NewRGBA(image.Rect(0, 0, max(newWidth, 1), max(newHeight, 1)))
	draw.Draw(scaled, scaled.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	draw.CatmullRom.Scale(scaled, scaled.Bounds(), source, bounds, draw.Over, nil)

	var out bytes.Buffer
	if err := jpeg.Encode(&out, scaled, &jpeg.Options{Quality: 85}); err != nil {
		return picture
	}

	return out.Bytes()
}

// imageDescriptionMaxTokens caps the answer. Reasoning is switched off, so the
// whole budget goes to the description itself; with reasoning on, a small cap
// comes back as an empty answer because everything is spent on thinking.
const imageDescriptionMaxTokens = 800

// imageDescriptionSystemPrompt builds the system prompt for describing an
// image.
//
// The answer goes straight into the asker's language: describing in English
// and translating back was tried and only doubled the time. The model reads
// Cyrillic on images less reliably than Latin, but that is about reading, and
// a translation step would not fix it anyway.
//
// With an empty or unknown languageCode the answer is in Russian: unlike a
// retelling there is no source text whose language could be followed.
func imageDescriptionSystemPrompt(languageCode string) string {
	answerIn := "Отвечай на русском языке."
	if name := languageName(languageCode); name != "" {
		answerIn = fmt.Sprintf("Отвечай на %s.", name)
	}

	return "Опиши, что на картинке, коротко: два-четыре предложения, только суть. " +
		"Если на картинке есть текст, передай, что в нём сказано. " +
		"Без вступлений вроде «на картинке изображено», без списков и без заголовка. " +
		answerIn + " Формат вывода — только описание."
}

// visionRequest is a chat completion request with one image in the user turn.
type visionRequest struct {
	Messages        []visionMessage `json:"messages"`
	Stream          bool            `json:"stream"`
	ReasoningEffort string          `json:"reasoning_effort"`
	MaxTokens       int             `json:"max_tokens"`
}

type visionMessage struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

type visionPart struct {
	Type     string          `json:"type"`
	Text     string          `json:"text,omitempty"`
	ImageURL *visionImageURL `json:"image_url,omitempty"`
}

type visionImageURL struct {
	URL string `json:"url"`
}

// buildVisionRequest assembles the request body. The image goes inline as a
// data URL: the model host can't reach Telegram.
func buildVisionRequest(image []byte, languageCode string) ([]byte, error) {
	dataURL := imageDataURL(image)

	return json.Marshal(visionRequest{
		Messages: []visionMessage{
			{Role: "system", Content: imageDescriptionSystemPrompt(languageCode)},
			{Role: "user", Content: []visionPart{
				{Type: "text", Text: "Что тут?"},
				{Type: "image_url", ImageURL: &visionImageURL{URL: dataURL}},
			}},
		},
		// Reasoning off is several times faster on this model, and "/no_think"
		// in the prompt no longer works on Qwen3.8.
		ReasoningEffort: "none",
		MaxTokens:       imageDescriptionMaxTokens,
	})
}

func generateImageDescription(image []byte, languageCode string) (string, error) {
	requestBody, err := buildVisionRequest(image, languageCode)
	if err != nil {
		return "", err
	}

	return postCloudFirst("image description", requestBody)
}
