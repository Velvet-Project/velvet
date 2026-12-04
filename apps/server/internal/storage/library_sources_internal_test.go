package storage

import (
	"errors"
	"testing"
)

// stoppedRows yields one relative locator, then stops with an error.
type stoppedRows struct {
	served bool
	closed bool
}

func (rows *stoppedRows) Next() bool {
	if rows.served {
		return false
	}
	rows.served = true
	return true
}

func (rows *stoppedRows) Scan(dest ...any) error {
	*dest[0].(*string), *dest[1].(*string) = "first", "legacy/media"
	return nil
}

func (rows *stoppedRows) Err() error   { return errors.New("connection reset") }
func (rows *stoppedRows) Close() error { rows.closed = true; return nil }

// A listing of relative locators that stops early
// fails, so startup never warns about, or converts, only a prefix.
func TestRelativeSourceLocatorsFailWhenIterationStopsEarly(t *testing.T) {
	t.Parallel()
	rows := &stoppedRows{}
	if relative, err := collectRelativeSourceLocators(rows); err == nil {
		t.Fatalf("listing that stopped early = %+v; want an error", relative)
	}
	if !rows.closed {
		t.Fatal("rows left open")
	}
}
