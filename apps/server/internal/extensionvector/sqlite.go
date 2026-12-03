package extensionvector

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	sqlitevec "github.com/asg017/sqlite-vec-go-bindings/ncruces"
	"github.com/ncruces/go-sqlite3"
	_ "github.com/ncruces/go-sqlite3/driver"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"
)

var safeIdentifier = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,159}$`)
var sqliteRuntimeOnce sync.Once

var (
	ErrInvalid     = errors.New("extension vector request is invalid")
	ErrNotPrepared = errors.New("extension vector namespace is not prepared")
)

type Model struct {
	Name      string `json:"name"`
	Version   string `json:"version"`
	Recipe    string `json:"recipe"`
	Dimension int    `json:"dimension"`
}

type Reference struct {
	ID          string    `json:"id"`
	PerformerID string    `json:"performerId"`
	Vector      []float32 `json:"vector"`
}

type Match struct {
	PerformerID string  `json:"performerId"`
	ReferenceID string  `json:"referenceId"`
	Score       float64 `json:"score"`
}

type SQLiteStore struct {
	root string
	mu   sync.Mutex
	dbs  map[string]*sql.DB
}

func (store *SQLiteStore) Close() error {
	store.mu.Lock()
	defer store.mu.Unlock()
	var joined error
	for namespace, database := range store.dbs {
		joined = errors.Join(joined, database.Close())
		delete(store.dbs, namespace)
	}
	return joined
}

func NewSQLiteStore(root string) (*SQLiteStore, error) {
	sqliteRuntimeOnce.Do(func() {
		sqlite3.RuntimeConfig = wazero.NewRuntimeConfig().WithCoreFeatures(api.CoreFeaturesV2 | experimental.CoreFeaturesThreads)
	})
	root = strings.TrimSpace(root)
	if root == "" {
		return nil, ErrInvalid
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve vector root: %w", err)
	}
	return &SQLiteStore{root: absolute, dbs: map[string]*sql.DB{}}, nil
}

// Probe verifies that the bundled sqlite-vec runtime can execute without
// creating an extension namespace or any persistent plugin-owned data.
func (store *SQLiteStore) Probe(ctx context.Context) error {
	if store == nil {
		return ErrInvalid
	}
	database, err := sql.Open("sqlite3", "file::memory:?cache=private")
	if err != nil {
		return fmt.Errorf("open sqlite-vec probe: %w", err)
	}
	defer database.Close()
	var version string
	if err := database.QueryRowContext(ctx, "SELECT vec_version()").Scan(&version); err != nil || version == "" {
		return fmt.Errorf("verify sqlite-vec runtime: %w", errors.Join(err, ErrNotPrepared))
	}
	return nil
}

func (store *SQLiteStore) Prepare(ctx context.Context, namespace string) error {
	if !validNamespace(namespace) {
		return ErrInvalid
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.dbs[namespace] != nil {
		return nil
	}
	directory := filepath.Join(store.root, "namespaces")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return fmt.Errorf("create vector namespace root: %w", err)
	}
	databasePath := filepath.Join(directory, namespaceDigest(namespace)+".sqlite3")
	target := (&url.URL{Scheme: "file", Path: databasePath}).String() +
		"?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)"
	database, err := sql.Open("sqlite3", target)
	if err != nil {
		return fmt.Errorf("open extension vector namespace: %w", err)
	}
	database.SetMaxOpenConns(1)
	var version string
	if err := database.QueryRowContext(ctx, "SELECT vec_version()").Scan(&version); err != nil || version == "" {
		_ = database.Close()
		return fmt.Errorf("verify sqlite-vec runtime: %w", err)
	}
	statements := []string{
		`CREATE TABLE IF NOT EXISTS vector_models (
			model_key TEXT PRIMARY KEY, name TEXT NOT NULL, version TEXT NOT NULL,
			recipe TEXT NOT NULL, dimension INTEGER NOT NULL CHECK (dimension BETWEEN 1 AND 1024))`,
		`CREATE TABLE IF NOT EXISTS vector_references (
			model_key TEXT NOT NULL, reference_id TEXT NOT NULL, performer_id TEXT NOT NULL,
			embedding BLOB NOT NULL, tombstoned INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (model_key, reference_id),
			FOREIGN KEY (model_key) REFERENCES vector_models(model_key) ON DELETE CASCADE)`,
		`CREATE INDEX IF NOT EXISTS vector_references_performer_idx
			ON vector_references(model_key, performer_id, tombstoned)`,
		`CREATE TABLE IF NOT EXISTS vector_centroids (
			model_key TEXT NOT NULL, performer_id TEXT NOT NULL, embedding BLOB NOT NULL,
			reference_count INTEGER NOT NULL CHECK (reference_count > 0),
			PRIMARY KEY (model_key, performer_id),
			FOREIGN KEY (model_key) REFERENCES vector_models(model_key) ON DELETE CASCADE)`,
		`CREATE TABLE IF NOT EXISTS vector_operations (
			request_id TEXT PRIMARY KEY, removed INTEGER NOT NULL, remaining INTEGER NOT NULL,
			completed_at INTEGER NOT NULL DEFAULT (unixepoch()))`,
	}
	for _, statement := range statements {
		if _, err := database.ExecContext(ctx, statement); err != nil {
			_ = database.Close()
			return fmt.Errorf("initialize extension vector namespace: %w", err)
		}
	}
	store.dbs[namespace] = database
	return nil
}

func (store *SQLiteStore) DeleteNamespace(ctx context.Context, namespace string) error {
	if store == nil || !validNamespace(namespace) {
		return ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if database := store.dbs[namespace]; database != nil {
		if err := database.Close(); err != nil {
			return fmt.Errorf("close extension vector namespace: %w", err)
		}
		delete(store.dbs, namespace)
	}
	base := filepath.Join(store.root, "namespaces", namespaceDigest(namespace)+".sqlite3")
	for _, path := range []string{base, base + "-wal", base + "-shm"} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("delete extension vector namespace: %w", err)
		}
	}
	return nil
}

func (store *SQLiteStore) Compact(ctx context.Context, namespace, requestID string, limit int) (int64, bool, error) {
	if limit < 1 || limit > 1000 || !safeIdentifier.MatchString(requestID) {
		return 0, false, ErrInvalid
	}
	database, err := store.database(namespace)
	if err != nil {
		return 0, false, err
	}
	transaction, err := database.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, err
	}
	defer transaction.Rollback()
	var priorRemoved int64
	var priorRemaining bool
	if err := transaction.QueryRowContext(ctx, `SELECT removed,remaining FROM vector_operations WHERE request_id=?`,
		requestID).Scan(&priorRemoved, &priorRemaining); err == nil {
		return priorRemoved, priorRemaining, nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return 0, false, err
	}
	result, err := transaction.ExecContext(ctx, `DELETE FROM vector_references WHERE rowid IN
		(SELECT rowid FROM vector_references WHERE tombstoned=1 ORDER BY model_key,reference_id LIMIT ?)`, limit)
	if err != nil {
		return 0, false, fmt.Errorf("compact tombstoned vectors: %w", err)
	}
	removed, err := result.RowsAffected()
	if err != nil {
		return 0, false, err
	}
	var remaining bool
	if err := transaction.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM vector_references WHERE tombstoned=1)`).Scan(&remaining); err != nil {
		return 0, false, err
	}
	if _, err := transaction.ExecContext(ctx, `INSERT INTO vector_operations(request_id,removed,remaining) VALUES(?,?,?)`,
		requestID, removed, remaining); err != nil {
		return 0, false, err
	}
	if _, err := transaction.ExecContext(ctx, `DELETE FROM vector_operations WHERE request_id NOT IN
		(SELECT request_id FROM vector_operations ORDER BY completed_at DESC,request_id DESC LIMIT 10000)`); err != nil {
		return 0, false, err
	}
	if err := transaction.Commit(); err != nil {
		return 0, false, err
	}
	return removed, remaining, nil
}

func (store *SQLiteStore) UpsertReference(ctx context.Context, namespace string, model Model, reference Reference) error {
	database, err := store.database(namespace)
	if err != nil || !validModel(model) || !safeIdentifier.MatchString(reference.ID) ||
		!safeIdentifier.MatchString(reference.PerformerID) || !validVector(reference.Vector, model.Dimension) {
		if err != nil {
			return err
		}
		return ErrInvalid
	}
	encoded, _ := sqlitevec.SerializeFloat32(reference.Vector)
	transaction, err := database.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin vector reference update: %w", err)
	}
	defer transaction.Rollback()
	key := modelKey(model)
	var previousPerformer string
	previousErr := transaction.QueryRowContext(ctx, `SELECT performer_id FROM vector_references
		WHERE model_key=? AND reference_id=?`, key, reference.ID).Scan(&previousPerformer)
	if previousErr != nil && !errors.Is(previousErr, sql.ErrNoRows) {
		return fmt.Errorf("resolve previous vector owner: %w", previousErr)
	}
	if _, err := transaction.ExecContext(ctx, `INSERT INTO vector_models(model_key,name,version,recipe,dimension)
		VALUES(?,?,?,?,?) ON CONFLICT(model_key) DO NOTHING`, key, model.Name, model.Version, model.Recipe, model.Dimension); err != nil {
		return fmt.Errorf("ensure vector model: %w", err)
	}
	if _, err := transaction.ExecContext(ctx, `INSERT INTO vector_references(model_key,reference_id,performer_id,embedding,tombstoned)
		VALUES(?,?,?,?,0) ON CONFLICT(model_key,reference_id) DO UPDATE SET performer_id=excluded.performer_id,
		embedding=excluded.embedding,tombstoned=0`, key, reference.ID, reference.PerformerID, encoded); err != nil {
		return fmt.Errorf("upsert vector reference: %w", err)
	}
	if err := rebuildCentroid(ctx, transaction, key, reference.PerformerID, model.Dimension); err != nil {
		return err
	}
	if previousPerformer != "" && previousPerformer != reference.PerformerID {
		if err := rebuildCentroid(ctx, transaction, key, previousPerformer, model.Dimension); err != nil {
			return err
		}
	}
	if err := transaction.Commit(); err != nil {
		return fmt.Errorf("commit vector reference update: %w", err)
	}
	return nil
}

func (store *SQLiteStore) TombstoneReference(ctx context.Context, namespace string, model Model, referenceID string) error {
	database, err := store.database(namespace)
	if err != nil || !validModel(model) || !safeIdentifier.MatchString(referenceID) {
		if err != nil {
			return err
		}
		return ErrInvalid
	}
	transaction, err := database.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer transaction.Rollback()
	key := modelKey(model)
	var performerID string
	err = transaction.QueryRowContext(ctx, `SELECT performer_id FROM vector_references
		WHERE model_key=? AND reference_id=?`, key, referenceID).Scan(&performerID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("resolve vector reference: %w", err)
	}
	if _, err := transaction.ExecContext(ctx, `UPDATE vector_references SET tombstoned=1
		WHERE model_key=? AND reference_id=?`, key, referenceID); err != nil {
		return fmt.Errorf("tombstone vector reference: %w", err)
	}
	if err := rebuildCentroid(ctx, transaction, key, performerID, model.Dimension); err != nil {
		return err
	}
	return transaction.Commit()
}

func (store *SQLiteStore) Search(ctx context.Context, namespace string, model Model, query []float32,
	performerLimit, resultLimit int) ([]Match, error) {
	database, err := store.database(namespace)
	if err != nil || !validModel(model) || !validVector(query, model.Dimension) || performerLimit < 1 ||
		performerLimit > 64 || resultLimit < 1 || resultLimit > 200 {
		if err != nil {
			return nil, err
		}
		return nil, ErrInvalid
	}
	encoded, _ := sqlitevec.SerializeFloat32(query)
	rows, err := database.QueryContext(ctx, `SELECT performer_id FROM vector_centroids
		WHERE model_key=? ORDER BY vec_distance_cosine(embedding, ?) LIMIT ?`, modelKey(model), encoded, performerLimit)
	if err != nil {
		return nil, fmt.Errorf("search performer centroids: %w", err)
	}
	performers := []string{}
	for rows.Next() {
		var performerID string
		if err := rows.Scan(&performerID); err != nil {
			_ = rows.Close()
			return nil, err
		}
		performers = append(performers, performerID)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if len(performers) == 0 {
		return []Match{}, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(performers)), ",")
	arguments := make([]any, 0, len(performers)+4)
	arguments = append(arguments, encoded, modelKey(model))
	for _, performer := range performers {
		arguments = append(arguments, performer)
	}
	arguments = append(arguments, resultLimit)
	querySQL := `SELECT performer_id, reference_id, vec_distance_cosine(embedding, ?) AS distance
		FROM vector_references WHERE model_key=? AND tombstoned=0 AND performer_id IN (` + placeholders + `)
		ORDER BY distance, performer_id, reference_id LIMIT ?`
	rows, err = database.QueryContext(ctx, querySQL, arguments...)
	if err != nil {
		return nil, fmt.Errorf("rerank performer references: %w", err)
	}
	defer rows.Close()
	result := []Match{}
	for rows.Next() {
		var match Match
		var distance float64
		if err := rows.Scan(&match.PerformerID, &match.ReferenceID, &distance); err != nil {
			return nil, err
		}
		match.Score = math.Max(0, math.Min(1, 1-distance))
		result = append(result, match)
	}
	return result, rows.Err()
}

func (store *SQLiteStore) database(namespace string) (*sql.DB, error) {
	if !validNamespace(namespace) {
		return nil, ErrInvalid
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	database := store.dbs[namespace]
	if database == nil {
		return nil, ErrNotPrepared
	}
	return database, nil
}

func rebuildCentroid(ctx context.Context, transaction *sql.Tx, key, performerID string, dimension int) error {
	rows, err := transaction.QueryContext(ctx, `SELECT embedding FROM vector_references
		WHERE model_key=? AND performer_id=? AND tombstoned=0 ORDER BY reference_id`, key, performerID)
	if err != nil {
		return fmt.Errorf("read performer references: %w", err)
	}
	vectors := [][]float32{}
	for rows.Next() {
		var encoded []byte
		if err := rows.Scan(&encoded); err != nil {
			_ = rows.Close()
			return err
		}
		vector, err := decodeVector(encoded, dimension)
		if err != nil {
			_ = rows.Close()
			return err
		}
		vectors = append(vectors, vector)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if len(vectors) == 0 {
		_, err := transaction.ExecContext(ctx, `DELETE FROM vector_centroids WHERE model_key=? AND performer_id=?`, key, performerID)
		return err
	}
	centroid := make([]float32, dimension)
	for _, vector := range vectors {
		for index := range vector {
			centroid[index] += vector[index] / float32(len(vectors))
		}
	}
	encoded, _ := sqlitevec.SerializeFloat32(centroid)
	_, err = transaction.ExecContext(ctx, `INSERT INTO vector_centroids(model_key,performer_id,embedding,reference_count)
		VALUES(?,?,?,?) ON CONFLICT(model_key,performer_id) DO UPDATE SET embedding=excluded.embedding,
		reference_count=excluded.reference_count`, key, performerID, encoded, len(vectors))
	if err != nil {
		return fmt.Errorf("publish performer centroid: %w", err)
	}
	return nil
}

func decodeVector(encoded []byte, dimension int) ([]float32, error) {
	if len(encoded) != dimension*4 {
		return nil, ErrInvalid
	}
	vector := make([]float32, dimension)
	for index := range vector {
		vector[index] = math.Float32frombits(binary.LittleEndian.Uint32(encoded[index*4 : index*4+4]))
	}
	return vector, nil
}

func validNamespace(value string) bool {
	return extensions.ReservedID(value) && safeIdentifier.MatchString(value)
}

func validModel(model Model) bool {
	return safeIdentifier.MatchString(model.Name) && safeIdentifier.MatchString(model.Version) &&
		safeIdentifier.MatchString(model.Recipe) && model.Dimension > 0 && model.Dimension <= 1024
}

func validVector(vector []float32, dimension int) bool {
	if len(vector) != dimension {
		return false
	}
	norm := float64(0)
	for _, value := range vector {
		if math.IsNaN(float64(value)) || math.IsInf(float64(value), 0) {
			return false
		}
		norm += float64(value * value)
	}
	return norm > 0
}

func namespaceDigest(namespace string) string {
	value := sha256.Sum256([]byte(namespace))
	return hex.EncodeToString(value[:16])
}

func modelKey(model Model) string {
	return strings.Join([]string{model.Name, model.Version, model.Recipe, fmt.Sprintf("%d", model.Dimension)}, ":")
}
