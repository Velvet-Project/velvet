package storage

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// sceneFilterPlanMode is the leading query argument of the reads that carry a page's entity filter:
// empty, or a mode that plans them for these entities. A cached statement can settle on a generic
// plan for an average entity, which reads far too much for a tag on much of the library. The
// unnamed statement this mode uses has no plan to settle on.
func (database *Database) sceneFilterPlanMode(params ListScenesPageParams) []any {
	if !database.planSceneFilters || len(params.PerformerIDs)+len(params.StudioIDs)+len(params.TagIDs)+
		len(params.AnyTagIDs)+len(params.AnyStudioIDs) == 0 && strings.TrimSpace(params.FeaturedCategory) == "" {
		return nil
	}
	return []any{pgx.QueryExecModeCacheDescribe}
}

// plansSceneFilters reports whether a connection needs and allows that mode. A DSN that picks
// another query mode, as some connection poolers need, already plans every read by its values.
func plansSceneFilters(config *pgx.ConnConfig) bool {
	return config.DefaultQueryExecMode == pgx.QueryExecModeCacheStatement && config.DescriptionCacheCapacity > 0
}

// A plan for a popular entity can hash the library in parallel, and a few of those at once exhaust
// the 64 MiB of shared memory a default container has. The index cost is that of directoryRead:
// at the default, a tag on 1% of a large library reads every scene.
const sceneFilterSettingsSQL = `SET LOCAL max_parallel_workers_per_gather = 0; SET LOCAL random_page_cost = 1.1`

// sceneFilterTx applies those settings to a filtered page's transaction, or to a new one. They end
// with it, so no later user of the connection sees them.
func (database *Database) sceneFilterTx(ctx context.Context, tx *sql.Tx) (*sql.Tx, error) {
	if tx == nil {
		var err error
		if tx, err = database.sql.BeginTx(ctx, &sql.TxOptions{ReadOnly: true}); err != nil {
			return nil, fmt.Errorf("begin filtered scene page: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, sceneFilterSettingsSQL); err != nil {
		_ = tx.Rollback()
		return nil, fmt.Errorf("configure filtered scene page: %w", err)
	}
	return tx, nil
}
