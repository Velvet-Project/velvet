package pluginsources

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"
)

var (
	// ErrIndexRollback is a signed official index older than one already
	// accepted from the same URL, or one without a serial after one with.
	ErrIndexRollback = errors.New("official plugin index is older than one already seen")
	// ErrIndexExpired is a signed official index past its expiry.
	ErrIndexExpired = errors.New("official plugin index has expired")
	// ErrVersionRevoked is a version the official index revokes.
	ErrVersionRevoked = errors.New("plugin version was revoked")
)

// RevokedVersion is one release the signed official index revokes.
type RevokedVersion struct {
	ID      string `json:"id"`
	Version string `json:"version"`
}

// officialIndexState is what Core keeps of the official index: the highest
// serial accepted per URL and the newest accepted revocation list.
type officialIndexState struct {
	Serials map[string]uint64 `json:"serials"`
	Revoked []RevokedVersion  `json:"revoked"`
}

const officialIndexStateFile = "official-index-state.json"

// loadState reads the persisted state; without a state directory it lives in
// memory for the catalog's lifetime.
func (catalog *Catalog) loadState() (officialIndexState, error) {
	state := officialIndexState{Serials: map[string]uint64{}}
	if catalog.stateDir == "" {
		if catalog.memoryState != nil {
			state = *catalog.memoryState
		}
		return state, nil
	}
	payload, err := os.ReadFile(filepath.Join(catalog.stateDir, officialIndexStateFile))
	if errors.Is(err, fs.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return state, fmt.Errorf("read official index state: %w", err)
	}
	if err := json.Unmarshal(payload, &state); err != nil {
		return state, fmt.Errorf("decode official index state: %w", err)
	}
	if state.Serials == nil {
		state.Serials = map[string]uint64{}
	}
	return state, nil
}

func (catalog *Catalog) saveState(state officialIndexState) error {
	if catalog.stateDir == "" {
		catalog.memoryState = &state
		return nil
	}
	payload, err := json.Marshal(state)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(catalog.stateDir, 0o750); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(catalog.stateDir, ".official-index-*")
	if err != nil {
		return err
	}
	name := temporary.Name()
	defer os.Remove(name)
	if _, err = temporary.Write(payload); err == nil {
		err = temporary.Sync()
	}
	if closeErr := temporary.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(name, filepath.Join(catalog.stateDir, officialIndexStateFile))
}

// acceptOfficialIndex checks a verified official index read from raw for
// expiry and rollback, then records its serial and revocations. An index
// without a serial is accepted until one with a serial has been seen.
func (catalog *Catalog) acceptOfficialIndex(raw string, index Index) error {
	if index.Expires != nil && !catalog.now().Before(*index.Expires) {
		return fmt.Errorf("%w on %s", ErrIndexExpired, index.Expires.UTC().Format(time.RFC3339))
	}
	catalog.stateMu.Lock()
	defer catalog.stateMu.Unlock()
	state, err := catalog.loadState()
	if err != nil {
		return err
	}
	seen, known := state.Serials[raw]
	switch {
	case index.Serial == nil && known:
		return fmt.Errorf("%w: it has no serial, and serial %d was seen", ErrIndexRollback, seen)
	case index.Serial == nil:
		slog.Info("official plugin index has no serial; rollback protection starts once it has one", "url", raw)
	case known && *index.Serial < seen:
		return fmt.Errorf("%w: serial %d, after %d", ErrIndexRollback, *index.Serial, seen)
	default:
		state.Serials[raw] = *index.Serial
	}
	state.Revoked = append([]RevokedVersion{}, index.Revoked...)
	return catalog.saveState(state)
}

// markRevoked flags every version of index the official index revokes.
func (catalog *Catalog) markRevoked(index *Index) error {
	catalog.stateMu.Lock()
	state, err := catalog.loadState()
	catalog.stateMu.Unlock()
	if err != nil {
		return err
	}
	revoked := make(map[RevokedVersion]bool, len(state.Revoked))
	for _, item := range state.Revoked {
		revoked[item] = true
	}
	for i := range index.Plugins {
		plugin := &index.Plugins[i]
		for j := range plugin.Versions {
			version := &plugin.Versions[j]
			// A revocation under a former ID covers the plugin's version too.
			version.Revoked = revoked[RevokedVersion{ID: plugin.ID, Version: version.Version}]
			for _, former := range plugin.FormerIDs {
				version.Revoked = version.Revoked || revoked[RevokedVersion{ID: former, Version: version.Version}]
			}
		}
	}
	return nil
}
