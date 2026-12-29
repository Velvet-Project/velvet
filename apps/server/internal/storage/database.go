package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/postgresconn"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/stdlib"
)

// Config opens Core storage on PostgreSQL, the only database Core supports.
type Config struct {
	// DSN is the PostgreSQL connection string, URL or keyword/value.
	DSN string
	// UserDataExporter must acknowledge plugin import before legacy tables are dropped.
	// It is required only when subject-scoped rows exist.
	UserDataExporter func(context.Context, UserDataHandoff) error
}

type Database struct {
	recentEntities atomic.Pointer[recentRecommendationEntities]
	// coverWaitsQuery is SceneCoverWaits' bound statement.
	coverWaitsQuery atomic.Pointer[sceneCoverWaitsQuery]
	sql             *sql.DB
	diagnostics     *sql.DB
	// searchSetup is the one connection trigram preparation uses, apart from the request pool.
	searchSetup            *sql.DB
	dsn                    string
	userDataExporter       func(context.Context, UserDataHandoff) error
	generatedAssetRequests sync.Mutex
	// metadataRefreshTurns rotates, per worker lane, which provider is listed
	// first for refresh.
	metadataRefreshTurns  sync.Map
	metadataApplyActivity metadataApplyActivity
	// nameKeysReady caches that BackfillNameMatchKeys finished; it never
	// reverts.
	nameKeysReady atomic.Bool
	// claimClock overrides the clock Claim Resolution evaluates provider
	// expiry against; nil means the wall clock.
	claimClock func() time.Time
	// phashBackfillDiscoveryInterval spaces the provider discoveries a pHash
	// backfill enrolls; zero uses DefaultPHashBackfillDiscoveryInterval.
	phashBackfillDiscoveryInterval atomic.Int64
	// auditTimeMu guards lastAuditTime, the time of the last audit event
	// recorded (nextAuditTime). auditClock overrides the wall clock audit
	// times are read from; nil means time.Now.
	auditTimeMu   sync.Mutex
	lastAuditTime time.Time
	auditClock    func() time.Time
	// vrTagNames, when set, replaces DefaultVRTagNames as the tag names
	// that mark a scene VR (see SetVRTagNames).
	vrTagNames atomic.Pointer[[]string]
	// contentCategoryChurn counts the stored content category rows written since the refresh
	// last analyzed them (contentCategoryAnalyzeChurn).
	contentCategoryChurn   atomic.Int64
	contentCategoryAnalyze contentCategoryAnalyze
	// studioMembershipsReady is set once the studio content membership repair is complete,
	// so a studio read under a category no longer reads its state.
	studioMembershipsReady atomic.Bool
	// contentCategoryClock overrides the clock the content category reconciliation schedules by;
	// nil means the wall clock. contentCategoryDrained is the libraries whose scenes' categories
	// changed since the queues were last empty.
	contentCategoryClock   func() time.Time
	contentCategoryDrained contentCategoryDrain
	// searchTrigram is set once pg_trgm and the search trigram indexes are in place
	// (prepareSearchMatching); searchTrigramLogged once the reason it is not has been logged.
	searchTrigram       atomic.Bool
	searchTrigramLogged atomic.Bool
	// searchDrainWaitLogged is when a search last logged that it stopped waiting on a refresh (Unix ns).
	searchDrainWaitLogged atomic.Int64
	// searchReads bounds what a search spends on queued search documents; searchReadRetryAt is when searches
	// refresh them again after one ran out of time (Unix ns).
	searchReads       searchReadLimits
	searchReadRetryAt atomic.Int64
	// planSceneFilters is whether entity-filtered scene pages choose their own plan mode (sceneFilterPlanMode).
	planSceneFilters bool
	// separateValues: see KeepsValuesOutOfStatements.
	separateValues bool
	// stopSearchMatching cancels the background preparation; searchMatchingPrepared closes when it ends.
	stopSearchMatching     context.CancelFunc
	searchMatchingPrepared chan struct{}
}

func Open(ctx context.Context, config Config) (*Database, error) {
	database, err := openDatabase(ctx, config)
	if err != nil {
		return nil, err
	}
	if err := migrate(ctx, database); err != nil {
		_ = database.Close()
		return nil, fmt.Errorf("migrate postgres database: %w", err)
	}
	// Migrations write the plugin IDs of their time; rows move to the
	// current official IDs after them.
	if err := database.MigrateLegacyPluginIDs(ctx); err != nil {
		_ = database.Close()
		return nil, fmt.Errorf("move legacy plugin IDs: %w", err)
	}
	if _, err := database.backfillMetadataQueueClasses(ctx, metadataQueueBackfillBatch); err != nil {
		_ = database.Close()
		return nil, fmt.Errorf("classify postgres metadata jobs: %w", err)
	}
	database.startSearchMatching(ctx)
	return database, nil
}

// OpenMetadataMaintenance opens a current database without migrations or background writes.
func OpenMetadataMaintenance(ctx context.Context, dsn string) (*Database, error) {
	database, err := openDatabase(ctx, Config{DSN: dsn})
	if err != nil {
		return nil, err
	}
	if err := database.Ready(ctx); err != nil {
		_ = database.Close()
		return nil, err
	}
	return database, nil
}

const (
	// readAheadPages is how many pages a bitmap scan asks storage for at a time.
	readAheadPages = 200
	// readAheadBefore is the first server_version_num that reads ahead by itself.
	readAheadBefore = 180000
)

// readAhead raises effective_io_concurrency for the connection on a server
// older than version before. PostgreSQL's own default there is 1, for a single
// spinning disk: a page of scenes that is not in memory then waits for each of
// its claims in turn. From version 18 the default is 16, and the setting also
// counts for sequential scans, background work included, so it stays as it is.
// A value the operator chose, wherever, and a higher default stay too. A server
// that can't read ahead refuses the setting and keeps its own.
func readAhead(ctx context.Context, conn *pgx.Conn, pages, before int) {
	_, _ = conn.Exec(ctx, `SELECT set_config(name,$1::text,false) FROM pg_settings
		WHERE name='effective_io_concurrency' AND source='default'
		AND CASE WHEN name='effective_io_concurrency' THEN setting::int<$1::text::int END
		AND current_setting('server_version_num')::int<$2::text::int`, strconv.Itoa(pages), strconv.Itoa(before))
}

func openDatabase(ctx context.Context, config Config) (*Database, error) {
	if strings.TrimSpace(config.DSN) == "" {
		return nil, fmt.Errorf("database DSN must not be empty")
	}
	connConfig, err := postgresconn.ResolveConfig(ctx, config.DSN)
	if err != nil {
		return nil, fmt.Errorf("open postgres database")
	}
	if connConfig.Tracer == nil {
		connConfig.Tracer = requestQueryTracer{}
	} else {
		connConfig.Tracer = multitracer.New(connConfig.Tracer, requestQueryTracer{})
	}
	sqlDatabase := stdlib.OpenDB(*connConfig, stdlib.OptionAfterConnect(func(ctx context.Context, conn *pgx.Conn) error {
		// Supported where the database role may set it. Activity still
		// reports the wait and fixed command category otherwise.
		_, _ = conn.Exec(ctx, "SET compute_query_id TO on")
		readAhead(ctx, conn, readAheadPages, readAheadBefore)
		return nil
	}))
	sqlDatabase.SetMaxOpenConns(25)
	sqlDatabase.SetMaxIdleConns(5)
	sqlDatabase.SetConnMaxLifetime(30 * time.Minute)

	database := &Database{sql: sqlDatabase, dsn: config.DSN, userDataExporter: config.UserDataExporter,
		planSceneFilters: plansSceneFilters(connConfig), separateValues: separatesValues(connConfig), searchReads: defaultSearchReadLimits}
	if err := postgresconn.RetryConnect(ctx, func() error { return sqlDatabase.PingContext(ctx) }); err != nil {
		_ = sqlDatabase.Close()
		return nil, fmt.Errorf("connect to postgres database: database unavailable")
	}
	// Sampling must still be possible when requests occupy every main slot.
	database.diagnostics = stdlib.OpenDB(*connConfig)
	database.diagnostics.SetMaxOpenConns(1)
	database.diagnostics.SetMaxIdleConns(0)
	// Opened on first use; an index build never holds a request connection.
	database.searchSetup = stdlib.OpenDB(*connConfig)
	database.searchSetup.SetMaxOpenConns(1)
	database.searchSetup.SetMaxIdleConns(0)
	return database, nil
}

func (database *Database) Ready(ctx context.Context) error {
	if err := database.sql.PingContext(ctx); err != nil {
		return fmt.Errorf("ping database: %w", err)
	}
	version, err := database.SchemaVersion(ctx)
	if err != nil {
		return err
	}
	if version != currentSchemaVersion {
		return fmt.Errorf("database schema version %d does not match required version %d", version, currentSchemaVersion)
	}
	return nil
}

func (database *Database) CatalogReady(ctx context.Context) error {
	var marker int
	err := database.sql.QueryRowContext(ctx, "SELECT 1 FROM libraries LIMIT 1").Scan(&marker)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("query catalog: %w", err)
	}
	return nil
}

func (database *Database) SchemaVersion(ctx context.Context) (int64, error) {
	var version int64
	if err := database.sql.QueryRowContext(ctx, "SELECT COALESCE(MAX(version), 0) FROM schema_migrations").Scan(&version); err != nil {
		return 0, fmt.Errorf("read database schema version: %w", err)
	}
	return version, nil
}

func (database *Database) Close() error {
	if database.stopSearchMatching != nil {
		database.stopSearchMatching()
		<-database.searchMatchingPrepared
	}
	var diagnosticErr error
	if database.searchSetup != nil {
		_ = database.searchSetup.Close()
	}
	if database.diagnostics != nil {
		diagnosticErr = database.diagnostics.Close()
	}
	if err := errors.Join(diagnosticErr, database.sql.Close()); err != nil {
		return fmt.Errorf("close database: %w", err)
	}
	return nil
}

// bind numbers the ? placeholders Core's queries are written with as
// PostgreSQL's $1, $2, ... in order. A query must not otherwise contain ?.
func (database *Database) bind(query string) string {
	// One allocation: the builder is sized for the numbers, which are appended from a stack buffer.
	placeholders := strings.Count(query, "?")
	var builder strings.Builder
	builder.Grow(len(query) + placeholders*4)
	var digits [20]byte
	parameter := int64(1)
	for _, character := range query {
		if character == '?' {
			builder.WriteByte('$')
			builder.Write(strconv.AppendInt(digits[:0], parameter, 10))
			parameter++
			continue
		}
		builder.WriteRune(character)
	}
	return builder.String()
}
