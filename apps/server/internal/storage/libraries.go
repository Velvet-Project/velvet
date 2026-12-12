package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

const DefaultLibraryID = defaultLibraryID

var (
	ErrInvalidLibrary          = errors.New("invalid library")
	ErrLibraryConflict         = errors.New("library already exists")
	ErrLibraryNotFound         = errors.New("library not found")
	ErrLibraryNotEmpty         = errors.New("library still contains sources or scenes")
	ErrDefaultLibraryProtected = errors.New("default library cannot be deleted")
)

type Library struct {
	ID        string
	Name      string
	CreatedAt time.Time
	UpdatedAt time.Time
}

type CreateLibraryParams struct {
	Name string
}

type ListLibrariesPageParams struct {
	AfterCreatedAt *time.Time
	AfterID        string
	Limit          int
}

type LibraryPage struct {
	Items   []Library
	HasMore bool
}

func (database *Database) CreateLibrary(ctx context.Context, params CreateLibraryParams) (Library, error) {
	params.Name = strings.TrimSpace(params.Name)
	if err := validateLibrary(params); err != nil {
		return Library{}, err
	}
	id, err := newUUID()
	if err != nil {
		return Library{}, fmt.Errorf("create library identifier: %w", err)
	}
	now := time.Now().UTC()
	library := Library{ID: id, Name: params.Name, CreatedAt: now, UpdatedAt: now}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return Library{}, fmt.Errorf("begin library creation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	_, err = tx.ExecContext(ctx, database.bind(`INSERT INTO libraries
		(id, name, name_key, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`),
		library.ID, library.Name, strings.ToLower(library.Name),
		library.CreatedAt.Format(time.RFC3339Nano), library.UpdatedAt.Format(time.RFC3339Nano))
	if err != nil {
		if isUniqueConstraintError(err) {
			return Library{}, ErrLibraryConflict
		}
		return Library{}, fmt.Errorf("create library: %w", err)
	}
	if err := database.inheritMetadataProviderConnections(ctx, tx, library.ID, now); err != nil {
		return Library{}, err
	}
	if err := tx.Commit(); err != nil {
		return Library{}, fmt.Errorf("commit library creation: %w", err)
	}
	return library, nil
}

func (database *Database) GetLibrary(ctx context.Context, id string) (Library, error) {
	if strings.TrimSpace(id) == "" {
		return Library{}, ErrLibraryNotFound
	}
	library, err := scanLibrary(database.sql.QueryRowContext(ctx, database.bind(`SELECT id, name, created_at, updated_at
		FROM libraries WHERE id = ?`), id))
	if errors.Is(err, sql.ErrNoRows) {
		return Library{}, ErrLibraryNotFound
	}
	if err != nil {
		return Library{}, fmt.Errorf("get library: %w", err)
	}
	return library, nil
}

func (database *Database) ListLibraries(ctx context.Context) ([]Library, error) {
	rows, err := database.sql.QueryContext(ctx, `SELECT id, name, created_at, updated_at
		FROM libraries ORDER BY created_at, id`)
	if err != nil {
		return nil, fmt.Errorf("list libraries: %w", err)
	}
	defer rows.Close()
	libraries := make([]Library, 0)
	for rows.Next() {
		library, err := scanLibrary(rows)
		if err != nil {
			return nil, err
		}
		libraries = append(libraries, library)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate libraries: %w", err)
	}
	return libraries, nil
}

func (database *Database) ListLibrariesPage(ctx context.Context, params ListLibrariesPageParams) (LibraryPage, error) {
	if params.Limit < 1 || params.Limit > 200 || (params.AfterCreatedAt == nil) != (strings.TrimSpace(params.AfterID) == "") {
		return LibraryPage{}, fmt.Errorf("%w: page parameters are not valid", ErrInvalidLibrary)
	}

	query := `SELECT id, name, created_at, updated_at FROM libraries`
	arguments := make([]any, 0, 4)
	if params.AfterCreatedAt != nil {
		createdAt := params.AfterCreatedAt.UTC().Format(time.RFC3339Nano)
		query += ` WHERE (created_at > ? OR (created_at = ? AND id > ?))`
		arguments = append(arguments, createdAt, createdAt, params.AfterID)
	}
	query += ` ORDER BY created_at, id LIMIT ?`
	arguments = append(arguments, params.Limit+1)
	rows, err := database.sql.QueryContext(ctx, database.bind(query), arguments...)
	if err != nil {
		return LibraryPage{}, fmt.Errorf("list library page: %w", err)
	}
	defer rows.Close()

	libraries := make([]Library, 0, params.Limit+1)
	for rows.Next() {
		library, err := scanLibrary(rows)
		if err != nil {
			return LibraryPage{}, err
		}
		libraries = append(libraries, library)
	}
	if err := rows.Err(); err != nil {
		return LibraryPage{}, fmt.Errorf("iterate library page: %w", err)
	}
	hasMore := len(libraries) > params.Limit
	if hasMore {
		libraries = libraries[:params.Limit]
	}
	return LibraryPage{Items: libraries, HasMore: hasMore}, nil
}

func (database *Database) UpdateLibrary(ctx context.Context, id string, params CreateLibraryParams) (Library, error) {
	params.Name = strings.TrimSpace(params.Name)
	if strings.TrimSpace(id) == "" {
		return Library{}, ErrLibraryNotFound
	}
	if err := validateLibrary(params); err != nil {
		return Library{}, err
	}
	result, err := database.sql.ExecContext(ctx, database.bind(`UPDATE libraries
		SET name = ?, name_key = ?, updated_at = ? WHERE id = ?`),
		params.Name, strings.ToLower(params.Name), time.Now().UTC().Format(time.RFC3339Nano), id)
	if err != nil {
		if isUniqueConstraintError(err) {
			return Library{}, ErrLibraryConflict
		}
		return Library{}, fmt.Errorf("update library: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return Library{}, fmt.Errorf("read updated library count: %w", err)
	}
	if affected == 0 {
		return Library{}, ErrLibraryNotFound
	}
	return database.GetLibrary(ctx, id)
}

// LibraryContents counts what a library deletion would remove.
type LibraryContents struct {
	SourceCount int
	SceneCount  int
	// RemovedLocators are the locators of the sources a deletion removed,
	// read from the rows deleted.
	RemovedLocators []string
}

func (contents LibraryContents) Empty() bool {
	return contents.SourceCount == 0 && contents.SceneCount == 0
}

// LibraryNotEmptyError reports the contents that blocked an unconfirmed
// deletion. It matches ErrLibraryNotEmpty.
type LibraryNotEmptyError struct {
	Contents LibraryContents
}

func (err *LibraryNotEmptyError) Error() string { return ErrLibraryNotEmpty.Error() }

func (err *LibraryNotEmptyError) Is(target error) bool { return target == ErrLibraryNotEmpty }

type DeleteLibraryOptions struct {
	// Cascade removes the library's sources, locations, and catalog. Without
	// it, only an empty library is deleted.
	Cascade bool
}

// DeleteLibrary removes a library. A non-empty library is removed only with
// Cascade and returns the contents that were removed.
func (database *Database) DeleteLibrary(ctx context.Context, id string, options DeleteLibraryOptions) (LibraryContents, error) {
	if strings.TrimSpace(id) == "" {
		return LibraryContents{}, ErrLibraryNotFound
	}
	if id == DefaultLibraryID {
		return LibraryContents{}, ErrDefaultLibraryProtected
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return LibraryContents{}, fmt.Errorf("begin library deletion: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var exists int
	if err := tx.QueryRowContext(ctx, database.bind("SELECT 1 FROM libraries WHERE id = ? FOR UPDATE"), id).Scan(&exists); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return LibraryContents{}, ErrLibraryNotFound
		}
		return LibraryContents{}, fmt.Errorf("lock library for deletion: %w", err)
	}
	var contents LibraryContents
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT
		(SELECT COUNT(*) FROM library_source_memberships WHERE library_id = ?),
		(SELECT COUNT(*) FROM scenes WHERE library_id = ?)`), id, id).
		Scan(&contents.SourceCount, &contents.SceneCount); err != nil {
		return LibraryContents{}, fmt.Errorf("count library contents: %w", err)
	}
	if !contents.Empty() && !options.Cascade {
		return contents, &LibraryNotEmptyError{Contents: contents}
	}
	// gallery_items_image_id_fkey (gallery_items.image_id → catalog_images.id)
	// is the only RESTRICT or NO ACTION foreign key reachable from library or
	// source deletion. Delete galleries and their items before the library
	// cascade reaches images.
	if _, err := tx.ExecContext(ctx, database.bind("DELETE FROM catalog_galleries WHERE library_id = ?"), id); err != nil {
		return LibraryContents{}, fmt.Errorf("delete library galleries: %w", err)
	}
	// Memberships make source_id unique, so every member source is owned by
	// this library alone. The NOT EXISTS guard keeps that true if sharing is
	// ever introduced. Removing a source removes its locations, including
	// Velvet-managed image stores; catalog rows cascade. Files on disk stay.
	removed, err := tx.QueryContext(ctx, database.bind(`DELETE FROM library_sources WHERE id IN (
		SELECT source_id FROM library_source_memberships WHERE library_id = ?)
		AND NOT EXISTS (SELECT 1 FROM library_source_memberships other
			WHERE other.source_id = library_sources.id AND other.library_id <> ?)
		RETURNING locator`), id, id)
	if err != nil {
		return LibraryContents{}, fmt.Errorf("delete library sources: %w", err)
	}
	for removed.Next() {
		var locator string
		if err := removed.Scan(&locator); err != nil {
			_ = removed.Close()
			return LibraryContents{}, fmt.Errorf("read deleted library source: %w", err)
		}
		contents.RemovedLocators = append(contents.RemovedLocators, locator)
	}
	if err := removed.Close(); err != nil {
		return LibraryContents{}, fmt.Errorf("delete library sources: %w", err)
	}
	result, err := tx.ExecContext(ctx, database.bind("DELETE FROM libraries WHERE id = ?"), id)
	if err != nil {
		return LibraryContents{}, fmt.Errorf("delete library: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return LibraryContents{}, fmt.Errorf("read deleted library count: %w", err)
	}
	if affected == 0 {
		return LibraryContents{}, ErrLibraryNotFound
	}
	if err := tx.Commit(); err != nil {
		return LibraryContents{}, fmt.Errorf("commit library deletion: %w", err)
	}
	return contents, nil
}

func validateLibrary(params CreateLibraryParams) error {
	if params.Name == "" || len(params.Name) > 120 {
		return fmt.Errorf("%w: name must contain 1 to 120 characters", ErrInvalidLibrary)
	}
	return nil
}

func scanLibrary(row rowScanner, extra ...any) (Library, error) {
	var library Library
	var createdAt, updatedAt string
	fields := []any{&library.ID, &library.Name, &createdAt, &updatedAt}
	if err := row.Scan(append(fields, extra...)...); err != nil {
		return Library{}, fmt.Errorf("scan library: %w", err)
	}
	var err error
	library.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt)
	if err != nil {
		return Library{}, fmt.Errorf("parse library created time: %w", err)
	}
	library.UpdatedAt, err = time.Parse(time.RFC3339Nano, updatedAt)
	if err != nil {
		return Library{}, fmt.Errorf("parse library updated time: %w", err)
	}
	return library, nil
}
