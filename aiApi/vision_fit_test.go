package aiApi

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"strings"
	"testing"
)

func pngOf(t *testing.T, width, height int) []byte {
	t.Helper()

	picture := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y += 7 {
		for x := 0; x < width; x += 5 {
			picture.Set(x, y, color.NRGBA{R: uint8(x), G: uint8(y), B: 200, A: 255})
		}
	}

	var out bytes.Buffer
	if err := png.Encode(&out, picture); err != nil {
		t.Fatal(err)
	}

	return out.Bytes()
}

// TestBigPictureIsScaledDown: a picture sent as a file comes at full size, and
// the cloud bills it by pixels.
func TestBigPictureIsScaledDown(t *testing.T) {
	for _, size := range [][2]int{{4000, 3000}, {3000, 4000}, {2560, 2560}} {
		fitted := fitVisionImage(pngOf(t, size[0], size[1]))

		config, format, err := image.DecodeConfig(bytes.NewReader(fitted))
		if err != nil {
			t.Fatalf("%v: the scaled picture does not decode: %v", size, err)
		}
		if format != "jpeg" {
			t.Errorf("%v: want jpeg, got %s", size, format)
		}
		if max(config.Width, config.Height) != visionImageMaxSide {
			t.Errorf("%v: longest side %dx%d", size, config.Width, config.Height)
		}
		wantRatio := float64(size[0]) / float64(size[1])
		gotRatio := float64(config.Width) / float64(config.Height)
		if gotRatio/wantRatio < 0.99 || gotRatio/wantRatio > 1.01 {
			t.Errorf("%v: proportions changed to %dx%d", size, config.Width, config.Height)
		}
	}
}

func TestSmallPictureGoesAsIs(t *testing.T) {
	small := pngOf(t, 1280, 960)
	if !bytes.Equal(fitVisionImage(small), small) {
		t.Error("a picture within the limit was re-encoded")
	}

	notAPicture := []byte("not a picture at all")
	if !bytes.Equal(fitVisionImage(notAPicture), notAPicture) {
		t.Error("bytes that do not decode were changed")
	}
}

func TestDataURLCarriesTheScaledPicture(t *testing.T) {
	url := imageDataURL(pngOf(t, 4000, 3000))

	encoded, found := strings.CutPrefix(url, "data:image/jpeg;base64,")
	if !found {
		t.Fatalf("unexpected data url prefix: %.40s", url)
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if config, _, err := image.DecodeConfig(bytes.NewReader(decoded)); err != nil || config.Width != visionImageMaxSide {
		t.Errorf("data url picture: %+v, %v", config, err)
	}
}

// TestEveryPictureQuestionGoesToTheCloud: our own model is switched off since
// 13.12.2026, and each of these went unanswered while it was asked.
func TestEveryPictureQuestionGoesToTheCloud(t *testing.T) {
	picture := pngOf(t, 64, 64)

	cases := []struct {
		name string
		ask  func() bool
	}{
		{"fact check picture", func() bool {
			text, err := readPictureText(picture)
			return err == nil && text == "cloud"
		}},
		{"sticker body", func() bool { return !photoShowsBody(picture) }},
		{"image description", func() bool {
			text, err := generateImageDescription(picture, "en")
			return err == nil && text == "cloud"
		}},
	}

	for _, c := range cases {
		var pair llmPair
		pair.wire(t, http.StatusOK, answerBody("cloud"), answerBody("local"))

		if !c.ask() {
			t.Errorf("%s: unexpected answer", c.name)
		}
		if pair.cloudCalls != 1 || pair.localCalls != 0 {
			t.Errorf("%s: cloud %d, own model %d", c.name, pair.cloudCalls, pair.localCalls)
		}

		var sent map[string]any
		if err := json.Unmarshal(pair.cloudBody, &sent); err != nil || sent["model"] == nil {
			t.Errorf("%s: no model in the cloud request", c.name)
		}
	}
}
