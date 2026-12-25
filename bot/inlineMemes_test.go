package bot

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-telegram/bot/models"
)

// Every link offered to Telegram has to lead to a file we really serve: one bad
// result fails the whole inline answer.
func TestInlineMemeLinksAreServed(t *testing.T) {
	const baseURL = "https://bot.example.com"
	t.Setenv("PUBLIC_BASE_URL", baseURL+"/")

	results := buildInlineMemeResults()
	if len(results) != len(inlineMemes) {
		t.Fatalf("want %d results, got %d", len(inlineMemes), len(results))
	}

	get := func(url string) *httptest.ResponseRecorder {
		path, ok := strings.CutPrefix(url, baseURL)
		if !ok {
			t.Fatalf("%q does not start with the public address", url)
		}
		rec := httptest.NewRecorder()
		serveMeme(rec, httptest.NewRequest(http.MethodGet, path, nil))

		return rec
	}

	for _, result := range results {
		video := result.(*models.InlineQueryResultVideo)

		for url, contentType := range map[string]string{
			video.VideoURL:     "video/mp4",
			video.ThumbnailURL: "image/jpeg",
		} {
			rec := get(url)
			if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
				t.Errorf("%s: status %d, %d bytes", url, rec.Code, rec.Body.Len())
			}
			if got := rec.Header().Get("Content-Type"); got != contentType {
				t.Errorf("%s: want type %q, got %q", url, contentType, got)
			}
		}
	}
}

func TestInlineMemesNeedPublicAddress(t *testing.T) {
	t.Setenv("PUBLIC_BASE_URL", "")

	if results := buildInlineMemeResults(); len(results) != 0 {
		t.Errorf("want no results without a public address, got %d", len(results))
	}
}

func TestServeMemeUnknown(t *testing.T) {
	for _, name := range []string{"", "nosuch.mp4", "../inlineMemes.go"} {
		req := httptest.NewRequest(http.MethodGet, memePath, nil)
		req.URL.Path = memePath + name

		rec := httptest.NewRecorder()
		serveMeme(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%q: want 404, got %d", name, rec.Code)
		}
	}
}
