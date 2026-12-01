package application

import (
	"context"
	"log/slog"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
)

type markerLanguageBackfill interface {
	BackfillMarkerTitleLanguages(context.Context, map[string]string) (int64, error)
}

type installedPlugins interface {
	List(context.Context) ([]extensions.Installation, error)
}

// backfillMarkerTitleLanguages fills undetermined marker title languages
// from every installed plugin's declared title language.
func backfillMarkerTitleLanguages(ctx context.Context, database markerLanguageBackfill, plugins installedPlugins) {
	installed, err := plugins.List(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("list plugins for marker title languages", "error", err)
		}
		return
	}
	languages := map[string]string{}
	for _, item := range installed {
		if item.Manifest.TitleLanguage != "" {
			languages[item.Manifest.ID] = item.Manifest.TitleLanguage
		}
	}
	if len(languages) == 0 {
		return
	}
	filled, err := database.BackfillMarkerTitleLanguages(ctx, languages)
	if err != nil && ctx.Err() == nil {
		slog.Error("backfill marker title languages", "error", err)
	}
	if filled > 0 {
		slog.Info("marker title languages filled", "markers", filled)
	}
}
