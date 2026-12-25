package bot

import (
	"bytes"
	"embed"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/go-telegram/bot/models"
)

// memePath lives under thumbnailPath on purpose: that prefix is already routed
// to us from outside, and the mux prefers the longer match.
const memePath = thumbnailPath + "meme/"

//go:embed memes
var memeFiles embed.FS

// inlineMeme is a ready-made video offered as its own row of the inline menu.
// The files are memes/<name>.mp4 and memes/<name>.jpg.
type inlineMeme struct {
	name        string
	title       string
	description string
	width       int
	height      int
	seconds     int
}

var inlineMemes = []inlineMeme{
	{
		name:        "codex_limits",
		title:       "Лимиты Codex сброшены",
		description: "Кушать подано",
		width:       720,
		height:      540,
		seconds:     4,
	},
}

// buildInlineMemeResults offers the ready-made videos. Telegram downloads them
// by URL, so without a public address there is nothing to offer, and the rows
// have to go: a single result with a broken link fails the whole answer and
// would take every other command down with it.
func buildInlineMemeResults() []models.InlineQueryResult {
	baseURL := strings.TrimSuffix(os.Getenv("PUBLIC_BASE_URL"), "/")
	if baseURL == "" {
		return nil
	}

	results := make([]models.InlineQueryResult, 0, len(inlineMemes))
	for _, meme := range inlineMemes {
		fileURL := baseURL + memePath + meme.name

		results = append(results, &models.InlineQueryResultVideo{
			ID:            "meme_" + meme.name,
			VideoURL:      fileURL + ".mp4",
			MimeType:      "video/mp4",
			ThumbnailURL:  fileURL + ".jpg",
			Title:         meme.title,
			Description:   meme.description,
			VideoWidth:    meme.width,
			VideoHeight:   meme.height,
			VideoDuration: meme.seconds,
		})
	}

	return results
}

// serveMeme hands out the embedded files.
func serveMeme(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, memePath)

	data, err := memeFiles.ReadFile("memes/" + name)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	w.Header().Set("Cache-Control", fmt.Sprintf("public, max-age=%d", int(thumbnailCacheAge.Seconds())))
	// Said outright rather than left to the extension: that lookup reads the
	// system's mime table, and the server need not have one.
	if strings.HasSuffix(name, ".mp4") {
		w.Header().Set("Content-Type", "video/mp4")
	}
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
}
