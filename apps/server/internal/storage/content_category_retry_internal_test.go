package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// A row retried after a deadlock may not be the row the retry takes: SKIP LOCKED passes a row a
// writer holds, so the retry can take the next one. A row error is parked on the row its own attempt
// took (the first attempt's row was parked, and the failing one stayed queued).
func TestARetriedRowParksTheRowItsAttemptTook(t *testing.T) {
	ctx := context.Background()
	fixture := newContentRefreshFixture(t)
	database := fixture.database
	performers := []CatalogEntity{fixture.entity(CatalogEntityPerformer, "First"), fixture.entity(CatalogEntityPerformer, "Second")}
	sort.Slice(performers, func(i, j int) bool { return performers[i].ID < performers[j].ID })
	first, second := performers[0].ID, performers[1].ID
	if err := database.RefreshContentCategoriesNow(ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{first, second} {
		if _, err := database.sql.ExecContext(ctx, database.bind(`INSERT INTO content_category_dirty_genders (entity_id)
			VALUES (?) ON CONFLICT DO NOTHING`), id); err != nil {
			t.Fatal(err)
		}
	}
	// A writer takes the first row as soon as the attempt that failed on it lets it go. The drain
	// retries only once the writer holds that row, so the retry takes the next one.
	held := make(chan *sql.Tx, 2)
	pending := 0
	var writers []*sql.Tx
	takeFirst := func() {
		pending++
		go func() {
			tx, err := database.sql.BeginTx(ctx, nil)
			if err == nil {
				_, err = tx.ExecContext(ctx, database.bind(`SELECT entity_id FROM content_category_dirty_genders
					WHERE entity_id = ? FOR UPDATE`), first)
			}
			if err != nil {
				if tx != nil {
					_ = tx.Rollback()
				}
				tx = nil
			}
			held <- tx
		}()
	}
	contentCategoryRowRetrying = func(ctx context.Context) {
		for ; pending > 0; pending-- {
			select {
			case writer := <-held:
				writers = append(writers, writer)
			case <-ctx.Done():
				return
			}
		}
	}
	release := func() {
		for _, writer := range writers {
			if writer != nil {
				_ = writer.Rollback()
			}
		}
		writers = nil
	}
	t.Cleanup(func() {
		contentCategoryRowRetrying = nil
		release()
	})
	refresh := func(_ context.Context, _ *sql.Tx, ids []string) (func(), error) {
		switch {
		case len(ids) > 1:
			return nil, errors.New("the batch fails, so its rows are retried one at a time")
		case ids[0] == first:
			takeFirst()
			return nil, &pgconn.PgError{Code: "40P01", Message: "deadlock detected"}
		default:
			// The writer is done once the retry has taken the next row.
			release()
			return nil, fmt.Errorf("%w: the second row's own error", errContentCategoryRow)
		}
	}
	_, parked, err := database.drainContentCategoryQueue(t.Context(), contentGenderQueue, refresh)
	if err != nil || parked == 0 {
		t.Fatalf("parked %d, %v; want a row parked", parked, err)
	}
	rows, err := database.sql.QueryContext(ctx, `SELECT row_id FROM content_category_parked WHERE queue = 'genders'`)
	parkedIDs, err := scanStrings(rows, err)
	if err != nil {
		t.Fatal(err)
	}
	if len(parkedIDs) != 1 || parkedIDs[0] != second {
		t.Fatalf("parked %v, want only the second row (%s), whose own attempt failed", parkedIDs, second)
	}
}
