package playback

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// System players read chapters from the master: Apple's JSON chapter format,
// listed with EXT-X-SESSION-DATA. Any failure omits it; playback never
// depends on it.

const (
	chaptersStageName = "chapters.json"
	hlsChaptersDataID = "com.apple.hls.chapters"
	maxHLSChapters    = 500
	maxHLSChapterSize = 1 << 20
)

type chapterDeliveryRepository interface {
	ListSceneMarkers(context.Context, string) ([]storage.SceneMarker, error)
}

type hlsChapterTitle struct {
	Language string `json:"language"`
	Title    string `json:"title"`
}

type hlsChapter struct {
	Chapter   int               `json:"chapter"`
	StartTime float64           `json:"start-time"`
	Duration  float64           `json:"duration,omitempty"`
	Titles    []hlsChapterTitle `json:"titles"`
}

// hlsChapters is the chapter document for an edition, on scene time, which
// is also the session's (offset sessions keep scene time with gaps). Each
// chapter ends at the next, its own end, or the media's end, as on Web.
// A title is listed in its marker's language and always as "und", so a
// player asking in any language finds every chapter. It is nil when there
// is nothing to list.
func hlsChapters(markers []storage.SceneMarker, editionID string, durationMS int64) ([]byte, error) {
	type timed struct {
		id, title, language string
		start, end          int64 // end < 0: none
	}
	ordered := make([]timed, 0, len(markers))
	for _, marker := range markers {
		item := timed{id: marker.ID, title: strings.Join(strings.Fields(marker.Title), " "),
			language: marker.TitleLanguage, start: marker.StartMS, end: -1}
		if marker.EndMS != nil {
			item.end = *marker.EndMS
		}
		for _, timing := range marker.EditionTimings {
			if timing.EditionID == editionID && editionID != "" {
				item.start, item.end = timing.StartMS, -1
				if timing.EndMS != nil {
					item.end = *timing.EndMS
				}
			}
		}
		if item.start >= 0 {
			ordered = append(ordered, item)
		}
	}
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].start != ordered[j].start {
			return ordered[i].start < ordered[j].start
		}
		return ordered[i].id < ordered[j].id
	})
	chapters := []hlsChapter{}
	for index, item := range ordered {
		end := item.end
		bound := func(value int64) {
			if value >= 0 && (end < 0 || value < end) {
				end = value
			}
		}
		if index+1 < len(ordered) {
			bound(ordered[index+1].start)
		}
		if durationMS > 0 {
			bound(durationMS)
		}
		if item.title == "" || (end >= 0 && end <= item.start) {
			continue
		}
		titles := []hlsChapterTitle{{Language: "und", Title: item.title}}
		if item.language != "" {
			titles = append([]hlsChapterTitle{{Language: item.language, Title: item.title}}, titles...)
		}
		chapter := hlsChapter{Chapter: len(chapters) + 1, StartTime: float64(item.start) / 1000, Titles: titles}
		if end > 0 {
			chapter.Duration = float64(end-item.start) / 1000
		}
		chapters = append(chapters, chapter)
		if len(chapters) == maxHLSChapters {
			break
		}
	}
	if len(chapters) == 0 {
		return nil, nil
	}
	body, err := json.Marshal(chapters)
	if err == nil && len(body) > maxHLSChapterSize {
		return nil, errors.New("chapter document is too large")
	}
	return body, err
}

// sessionChapters is the session's chapter document, or nil.
func (service *DeliveryService) sessionChapters(ctx context.Context, session storage.PlaybackSession) []byte {
	repository, ok := service.repository.(chapterDeliveryRepository)
	if !ok || session.SceneID == "" {
		return nil
	}
	markers, err := repository.ListSceneMarkers(ctx, session.SceneID)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("playback chapters unavailable", "error", err)
		}
		return nil
	}
	body, err := hlsChapters(markers, session.EditionID, playbackStreamPlan(session).ExpectedDurationMS)
	if err != nil {
		slog.Warn("playback chapters omitted", "error", err)
		return nil
	}
	return body
}

// stageChapters writes a chapter document into a package stage. A failure
// leaves none.
func stageChapters(root string, body []byte) {
	if len(body) == 0 {
		return
	}
	path := filepath.Join(root, chaptersStageName)
	if err := os.WriteFile(path, body, 0o640); err != nil {
		_ = os.Remove(path)
	}
}

// stagedChapters reports whether the stage holds a usable chapter document.
func stagedChapters(root string) bool {
	path := filepath.Join(root, chaptersStageName)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxHLSChapterSize {
		return false
	}
	body, err := os.ReadFile(path)
	return err == nil && json.Valid(body) && strings.HasPrefix(string(body), "[")
}

// chaptersSessionData is the master's line for the chapter document at uri.
func chaptersSessionData(uri string) string {
	return `#EXT-X-SESSION-DATA:DATA-ID="` + hlsChaptersDataID + `",URI="` + uri + "\"\n"
}
