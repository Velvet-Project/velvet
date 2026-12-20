package extensions

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

// Restoring the user-data plugin's owned data. The plugin keeps
// each account's clear generations in /data/clear-generations/<actor>.json
// ({"generations":{...}}) and a never-deleted tombstone per account in
// /data/clear-generations-established/<actor>.json ({"highWater":N}, with
// "advancedFor" once a restore advanced it). A restore must never lower them:
// that would let a write made before a clear apply again. So Core merges the
// archive's counters and tombstones with the current ones upward (per actor,
// the larger of each category and of the high-water mark; the union of
// actors), publishes, and then runs the plugin's system-only clear-generations
// task until it reports every account advanced. Until then no ordinary
// user-data invocation runs: the provider lookup runs the pending advance
// first, and the runner refuses ordinary invocations under the workspace lock
// while the advance is pending. The pending advance is a marker beside the
// owned data, so it survives restarts and a restore into an installation that
// cannot run the task yet. While Core's legacy handoff is pending the advance
// is held, so the handoff imports against the generations as they were.

// clearGenerationsDirectories are the plugin's counter directories under /data.
var clearGenerationsDirectories = []string{"clear-generations", "clear-generations-established"}

// clearGenerationsActorFile is a per-actor counter or tombstone file name.
var clearGenerationsActorFile = regexp.MustCompile(`^[a-f0-9]{64}\.json$`)

// clearGenerationsRestoreID is a tombstone's restore record exactly as the
// plugin accepts it.
var clearGenerationsRestoreID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

// storedClearGeneration is a counter as the plugin stores it.
var storedClearGeneration = regexp.MustCompile(`^(0|[1-9][0-9]{0,14})$`)

// errClearGenerationsAdvance is a restore whose generations are not advanced
// yet; user data stays unavailable until the advance succeeds.
var errClearGenerationsAdvance = errors.New("the restored user data's clear generations are not advanced yet")

// errClearGenerationsHeld is a pending advance held back while Core's legacy
// handoff still has rows to import. It is a kind of errClearGenerationsAdvance.
var errClearGenerationsHeld = fmt.Errorf("%w: held until the legacy handoff completes", errClearGenerationsAdvance)

// errUserDataRestorePending is an ordinary user-data invocation refused under
// the workspace lock because a restore's advance is pending.
var errUserDataRestorePending = errors.New("user data is unavailable until the restore's clear generations are advanced")

// restoreGateExempt marks a context whose user-data invocations may run while
// an advance is pending: Core's legacy handoff, which imports against the
// generations as they were before the advance.
type restoreGateExempt struct{}

// restoredClearGenerationsEntry reports whether a path under data/ belongs to
// the counter directories.
func restoredClearGenerationsEntry(relative string) bool {
	first, _, _ := strings.Cut(relative, string(os.PathSeparator))
	for _, directory := range clearGenerationsDirectories {
		if first == directory {
			return true
		}
	}
	return false
}

// clearCounters is one actor's counter file.
type clearCounters map[string]int64

// clearTombstone is one actor's tombstone.
type clearTombstone struct {
	HighWater   int64
	AdvancedFor string
}

func parseStoredClearGeneration(raw json.RawMessage) (int64, bool) {
	if !storedClearGeneration.Match(raw) {
		return 0, false
	}
	value, err := strconv.ParseInt(string(raw), 10, 64)
	return value, err == nil && userdata.ValidClearGeneration(value)
}

// parseClearCounters reads a counter file exactly as the plugin does: every
// home-rails.v6 category (user-data 0.4.0), plus saved_searches (0.5.0), clips
// (0.6.0 and 0.7.0) and ratings (0.8.0), each a stored integer; any other key set fails.
func parseClearCounters(payload []byte) (clearCounters, error) {
	var stored map[string]json.RawMessage
	if json.Unmarshal(payload, &stored) != nil || len(stored) != 1 {
		return nil, ErrInvalid
	}
	var values map[string]json.RawMessage
	if json.Unmarshal(stored["generations"], &values) != nil {
		return nil, ErrInvalid
	}
	counters := clearCounters{}
	for key, raw := range values {
		value, ok := parseStoredClearGeneration(raw)
		if !userdata.KnownCategory(key) || !ok {
			return nil, ErrInvalid
		}
		counters[key] = value
	}
	if !userdata.ClearGenerations(counters).Valid() {
		return nil, ErrInvalid
	}
	return counters, nil
}

// encode writes the categories the counters hold, in canonical order, so a
// file keeps the key set of the plugin that wrote it.
func (counters clearCounters) encode() []byte {
	var buffer bytes.Buffer
	buffer.WriteString(`{"generations":{`)
	written := 0
	for _, key := range userdata.Categories {
		value, held := counters[key]
		if !held {
			continue
		}
		if written > 0 {
			buffer.WriteByte(',')
		}
		buffer.WriteString(strconv.Quote(key) + ":" + strconv.FormatInt(value, 10))
		written++
	}
	buffer.WriteString("}}")
	return buffer.Bytes()
}

// parseClearTombstone reads a tombstone exactly as the plugin does.
func parseClearTombstone(payload []byte) (clearTombstone, error) {
	var stored map[string]json.RawMessage
	if json.Unmarshal(payload, &stored) != nil || len(stored) < 1 || len(stored) > 2 {
		return clearTombstone{}, ErrInvalid
	}
	highWater, ok := parseStoredClearGeneration(stored["highWater"])
	if !ok {
		return clearTombstone{}, ErrInvalid
	}
	record := clearTombstone{HighWater: highWater}
	if raw, present := stored["advancedFor"]; present {
		if json.Unmarshal(raw, &record.AdvancedFor) != nil || !clearGenerationsRestoreID.MatchString(record.AdvancedFor) {
			return clearTombstone{}, ErrInvalid
		}
	} else if len(stored) != 1 {
		return clearTombstone{}, ErrInvalid
	}
	return record, nil
}

func (record clearTombstone) encode() []byte {
	encoded, _ := json.Marshal(struct {
		HighWater   int64  `json:"highWater"`
		AdvancedFor string `json:"advancedFor,omitempty"`
	}{record.HighWater, record.AdvancedFor})
	return encoded
}

// mergeClearGenerationFiles merges one counter directory upward: for each
// actor present on either side, the larger value of every category (counters)
// or the larger high-water mark (tombstones, keeping the current restore
// record when there is one). Any other file is kept from current only. A
// malformed actor file on either side fails closed.
func mergeClearGenerationFiles(directory string, current, archived map[string][]byte) (map[string][]byte, error) {
	merged := map[string][]byte{}
	for name, payload := range current {
		if !clearGenerationsActorFile.MatchString(name) {
			merged[name] = payload
		}
	}
	names := map[string]bool{}
	for name := range current {
		names[name] = clearGenerationsActorFile.MatchString(name)
	}
	for name := range archived {
		if clearGenerationsActorFile.MatchString(name) {
			names[name] = true
		}
	}
	for name, actor := range names {
		if !actor {
			continue
		}
		if directory == "clear-generations" {
			result := clearCounters{}
			for _, payload := range [][]byte{current[name], archived[name]} {
				if payload == nil {
					continue
				}
				counters, err := parseClearCounters(payload)
				if err != nil {
					return nil, fmt.Errorf("%w: clear generations %s", ErrInvalid, name)
				}
				// The union of both key sets: a saved_searches counter
				// either side holds survives, and two 0.4.0 files stay
				// 0.4.0 files.
				for key, value := range counters {
					result[key] = max(result[key], value)
				}
			}
			merged[name] = result.encode()
			continue
		}
		var result clearTombstone
		for index, payload := range [][]byte{current[name], archived[name]} {
			if payload == nil {
				continue
			}
			record, err := parseClearTombstone(payload)
			if err != nil {
				return nil, fmt.Errorf("%w: clear generation tombstone %s", ErrInvalid, name)
			}
			result.HighWater = max(result.HighWater, record.HighWater)
			if result.AdvancedFor == "" || index == 0 {
				result.AdvancedFor = record.AdvancedFor
			}
		}
		merged[name] = result.encode()
	}
	return merged, nil
}

// readFlatDirectory reads the regular files of one directory level.
func readFlatDirectory(directory string) (map[string][]byte, error) {
	files := map[string][]byte{}
	entries, err := os.ReadDir(directory)
	if errors.Is(err, fs.ErrNotExist) {
		return files, nil
	}
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			return nil, ErrInvalid
		}
		payload, err := os.ReadFile(filepath.Join(directory, entry.Name()))
		if err != nil {
			return nil, err
		}
		files[entry.Name()] = payload
	}
	return files, nil
}

// mergeClearGenerations replaces the counter directories of a restore
// workspace (which hold the archive's) with the archive's merged upward into
// the installation's current ones, and records the advance the restore needs,
// under a fresh restore ID, before the workspace is published. The caller
// holds clearGenerationsMu and the workspace lock.
func (registry *Registry) mergeClearGenerations(item Installation, workspace string) error {
	for _, directory := range clearGenerationsDirectories {
		current, err := readFlatDirectory(filepath.Join(registry.extensionRoot(item.Manifest.ID), "data", directory))
		if err != nil {
			return fmt.Errorf("read the current clear generations: %w", err)
		}
		archived, err := readFlatDirectory(filepath.Join(workspace, directory))
		if err != nil {
			return fmt.Errorf("read the archive's clear generations: %w", err)
		}
		merged, err := mergeClearGenerationFiles(directory, current, archived)
		if err != nil {
			return err
		}
		target := filepath.Join(workspace, directory)
		if err := os.RemoveAll(target); err != nil {
			return err
		}
		if len(merged) == 0 {
			continue
		}
		if err := os.MkdirAll(target, 0o700); err != nil {
			return err
		}
		for name, payload := range merged {
			if err := os.WriteFile(filepath.Join(target, name), payload, 0o600); err != nil {
				return err
			}
		}
	}
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return err
	}
	payload, err := json.Marshal(clearGenerationsRestore{RestoreID: "restore-" + hex.EncodeToString(random[:])})
	if err != nil {
		return err
	}
	return atomicWriteFile(registry.clearGenerationsMarker(item.Manifest.ID), payload, 0o600)
}

// archiveFiles reads an owned-data export archive into its counter files (per
// directory) and a digest of every other file. Compare authenticated contents
// in memory because sealing a legacy document uses a fresh nonce each time.
func (registry *Registry) archiveFiles(ctx context.Context, path string, limit int64, current bool) (map[string]map[string][]byte, map[string][sha256.Size]byte, error) {
	archive, err := zip.OpenReader(path)
	if err != nil {
		return nil, nil, ErrInvalid
	}
	defer archive.Close()
	counters := map[string]map[string][]byte{}
	for _, directory := range clearGenerationsDirectories {
		counters[directory] = map[string][]byte{}
	}
	files := map[string][sha256.Size]byte{}
	for _, entry := range archive.File {
		if entry.FileInfo().IsDir() {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if limit < 0 || entry.UncompressedSize64 > uint64(limit) {
			return nil, nil, ErrInvalid
		}
		limit -= int64(entry.UncompressedSize64)
		name := filepath.Clean(filepath.FromSlash(entry.Name))
		input, err := entry.Open()
		if err != nil {
			return nil, nil, ErrInvalid
		}
		payload, readErr := io.ReadAll(io.LimitReader(input, int64(entry.UncompressedSize64)+1))
		closeErr := input.Close()
		if readErr != nil || closeErr != nil || uint64(len(payload)) != entry.UncompressedSize64 {
			return nil, nil, ErrInvalid
		}
		relative, inData := strings.CutPrefix(name, "data"+string(os.PathSeparator))
		if inData && restoredClearGenerationsEntry(relative) {
			directory, file, nested := strings.Cut(relative, string(os.PathSeparator))
			if !nested || strings.Contains(file, string(os.PathSeparator)) {
				return nil, nil, ErrInvalid
			}
			if _, repeated := counters[directory][file]; repeated {
				return nil, nil, ErrInvalid
			}
			counters[directory][file] = payload
			continue
		}
		if _, repeated := files[name]; repeated {
			return nil, nil, ErrInvalid
		}
		if inData && registry.privacy != nil {
			if bytes.HasPrefix(payload, []byte(recordPrefix)) {
				logical := strings.TrimSuffix(filepath.ToSlash(relative), ".tmp")
				payload, err = openRecord(registry.privacy.records, logical, payload)
				if err != nil {
					return nil, nil, ErrInvalid
				}
			} else if current && registry.privacy.persisted {
				// Only the incoming legacy archive may supply plaintext.
				return nil, nil, ErrInvalid
			}
		}
		files[name] = sha256.Sum256(payload)
	}
	return counters, files, nil
}

// SameUserDataBackup reports whether restoring the archive at wanted over
// the data exported at current would change nothing: every file outside the
// counter directories is the same, and merging the archive's counters upward
// into the current ones leaves the current ones as they are.
func (registry *Registry) SameUserDataBackup(ctx context.Context, current, wanted string, limit int64) (bool, error) {
	currentCounters, currentFiles, err := registry.archiveFiles(ctx, current, limit, true)
	if err != nil {
		return false, err
	}
	wantedCounters, wantedFiles, err := registry.archiveFiles(ctx, wanted, limit, false)
	if err != nil {
		return false, err
	}
	if len(currentFiles) != len(wantedFiles) {
		return false, nil
	}
	for name, digest := range currentFiles {
		if other, found := wantedFiles[name]; !found || other != digest {
			return false, nil
		}
	}
	for _, directory := range clearGenerationsDirectories {
		merged, err := mergeClearGenerationFiles(directory, currentCounters[directory], wantedCounters[directory])
		if err != nil {
			// A malformed counter file, current or archived, is reported as
			// such rather than as a conflict.
			return false, err
		}
		for name, payload := range merged {
			if !clearGenerationsActorFile.MatchString(name) {
				continue
			}
			before, found := currentCounters[directory][name]
			if !found {
				return false, nil
			}
			same := false
			if directory == "clear-generations" {
				left, leftErr := parseClearCounters(before)
				right, rightErr := parseClearCounters(payload)
				same = leftErr == nil && rightErr == nil && fmt.Sprint(left) == fmt.Sprint(right)
			} else {
				left, leftErr := parseClearTombstone(before)
				right, rightErr := parseClearTombstone(payload)
				same = leftErr == nil && rightErr == nil && left == right
			}
			if !same {
				return false, nil
			}
		}
	}
	return true, nil
}

// clearGenerationsAdvancedHook runs after the plugin reported every account
// advanced and before the marker is checked; tests replace it.
var clearGenerationsAdvancedHook = func(*Registry, string) {}

// An owned-data restore is refused (each wraps ErrConflict):
var (
	// ErrExtensionMigrating: the installation is running its migrations.
	ErrExtensionMigrating = fmt.Errorf("extension is migrating: %w", ErrConflict)
	// ErrChangedDuringRestore: the installation changed while the upload was
	// read (an upgrade, approval, migration, disable, enable or reinstall).
	ErrChangedDuringRestore = fmt.Errorf("extension changed during restore: %w", ErrConflict)
	// ErrUserDataHandoffPending: Core's legacy user data is still being
	// imported into the user-data plugin.
	ErrUserDataHandoffPending = fmt.Errorf("legacy user-data handoff pending: %w", ErrConflict)
	// ErrUserDataHandoffStopped: Core's legacy user data is still there, but
	// its import stopped on a permanent failure and needs the administrator.
	ErrUserDataHandoffStopped = fmt.Errorf("legacy user-data handoff stopped: %w", ErrConflict)
)

// restoreSnapshot is what an owned-data restore's publication depends on. It
// is taken when the restore starts, before its upload is read without any
// lock, and again under the publication locks. Lifecycle
// changes (upgrade, approval, migration, disable, enable, uninstall) take the
// workspace lock, so none can land between the second snapshot and
// publication; a migration publishes its data and records itself in the
// ledger in one hold of that lock.
type restoreSnapshot struct {
	// installation is the installation's registry record, canonically
	// encoded: identity, manifest (version, limits, migrations), package
	// digest, state, grants, credential, the applied-migration ledger, the
	// storage choice and the install and update times. Only the event
	// delivery bookkeeping, which changes on its own, is left out.
	installation string
	// migrating reports the installation is running its migrations.
	migrating bool
	// updating reports an update owns the installation.
	updating bool
	// legacyHandoffPending reports, for the user-data plugin, that Core's
	// legacy handoff still has rows (the settlement hold).
	legacyHandoffPending bool
	// handoffHolds counts, for the user-data plugin, the accounts the legacy
	// handoff has held: it changes when the handoff imports an account while
	// the upload is read, even if the handoff both started and finished then.
	handoffHolds uint64
}

func (registry *Registry) takeRestoreSnapshot(ctx context.Context, item Installation) (restoreSnapshot, error) {
	item.EventQueueGap = nil
	encoded, err := json.Marshal(item)
	if err != nil {
		return restoreSnapshot{}, err
	}
	snapshot := restoreSnapshot{installation: string(encoded), migrating: item.State == StateMigrating,
		updating: item.UpdateInProgress != nil}
	if item.Manifest.ID == UserDataPluginID {
		snapshot.legacyHandoffPending = registry.settlementHeld(ctx)
		snapshot.handoffHolds = registry.handoffHolds.Load()
	}
	return snapshot, nil
}

// restoreRefusal reports why no restore may publish over the installation
// the snapshot shows, or nil. It is checked when the restore starts, before
// the upload is read, and again before publication.
//
// While the installation is migrating, a restore would replace data a
// migration has published or is about to; the migration, recorded in the
// ledger, would not run again over the restored data.
//
// While Core's legacy handoff is pending, a user-data restore is refused: the
// handoff imports Core's rows account by account and then drops them, so a
// restore published while it runs would replace imported rows with a backup
// that lacks them, and Core would no longer have them either.
func (registry *Registry) restoreRefusal(snapshot restoreSnapshot) error {
	switch {
	case snapshot.updating:
		return ErrUpdateInProgress
	case snapshot.migrating:
		return ErrExtensionMigrating
	case snapshot.legacyHandoffPending && registry.handoffStopped():
		return ErrUserDataHandoffStopped
	case snapshot.legacyHandoffPending:
		return ErrUserDataHandoffPending
	}
	return nil
}

// publicationRefusal reports why a restore that started at started may not
// publish now, or nil: a refusal for the current snapshot, or an
// installation that is no longer the one the restore started on (an
// upgrade, approval or migration while the upload was read would otherwise be
// overwritten by data from before it), or a legacy handoff that imported an
// account while the upload was read.
func (registry *Registry) publicationRefusal(started, current restoreSnapshot) error {
	if err := registry.restoreRefusal(current); err != nil {
		return err
	}
	if current != started {
		return ErrChangedDuringRestore
	}
	return nil
}

// SetUserDataHandoffStopped sets the check that tells a stopped legacy
// handoff (a permanent failure that needs the administrator) from one still
// running or retrying, for the error a refused restore reports.
func (registry *Registry) SetUserDataHandoffStopped(stopped func() bool) {
	registry.hostMu.Lock()
	registry.handoffStoppedCheck = stopped
	registry.hostMu.Unlock()
}

func (registry *Registry) handoffStopped() bool {
	registry.hostMu.RLock()
	stopped := registry.handoffStoppedCheck
	registry.hostMu.RUnlock()
	return stopped != nil && stopped()
}

// restoreLockWaitHook runs when a user-data restore, its upload spooled, is
// about to wait for the publication lock; tests replace it.
var restoreLockWaitHook = func() {}

func (registry *Registry) clearGenerationsMarker(id string) string {
	return filepath.Join(registry.extensionRoot(id), "clear-generations-restore.json")
}

type clearGenerationsRestore struct {
	RestoreID string `json:"restoreId"`
}

// restorePending reports whether a restore's advance is pending for id.
func (registry *Registry) restorePending(id string) bool {
	_, err := os.Stat(registry.clearGenerationsMarker(id))
	return !errors.Is(err, fs.ErrNotExist)
}

// readClearGenerationsRestore reads the pending advance's restore ID.
func (registry *Registry) readClearGenerationsRestore(id string) (string, bool, error) {
	encoded, err := os.ReadFile(registry.clearGenerationsMarker(id))
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}
	var restore clearGenerationsRestore
	if err != nil || json.Unmarshal(encoded, &restore) != nil || restore.RestoreID == "" {
		return "", true, fmt.Errorf("%w: unreadable restore marker", errClearGenerationsAdvance)
	}
	return restore.RestoreID, true, nil
}

// SetUserDataSettlementHold sets the check that holds a restore's pending
// advance back: while it reports true (Core's legacy handoff still has rows)
// the advance does not run and user data stays unavailable, so the handoff
// imports against the generations as they were.
func (registry *Registry) SetUserDataSettlementHold(hold func(context.Context) bool) {
	registry.hostMu.Lock()
	registry.settlementHold = hold
	registry.hostMu.Unlock()
}

func (registry *Registry) settlementHeld(ctx context.Context) bool {
	registry.hostMu.RLock()
	hold := registry.settlementHold
	registry.hostMu.RUnlock()
	return hold != nil && hold(ctx)
}

// settleRestoredClearGenerations runs the pending advance of a restore, if
// any: the plugin's clear-generations task, as its system actor, repeated with
// the restore's ID until no account remains. An ok:false answer, an answer
// outside the contract, no progress, or a held advance leave the marker, so
// user data stays unavailable and the next use tries again. One advance runs
// at a time, and restores publish under the same lock; with wait false a
// caller arriving meanwhile is told user data is unavailable. The marker is
// removed only while holding that lock and only when it still names the
// restore just advanced.
func (registry *Registry) settleRestoredClearGenerations(ctx context.Context, item Installation, wait bool) error {
	if !registry.restorePending(item.Manifest.ID) {
		return nil
	}
	if registry.settlementHeld(ctx) {
		return errClearGenerationsHeld
	}
	if wait {
		if err := lockContext(ctx, &registry.clearGenerationsMu); err != nil {
			return err
		}
	} else if !registry.clearGenerationsMu.TryLock() {
		return errClearGenerationsAdvance
	}
	defer registry.clearGenerationsMu.Unlock()
	restoreID, pending, err := registry.readClearGenerationsRestore(item.Manifest.ID)
	if err != nil || !pending {
		return err
	}
	if !containsString(item.Manifest.Tasks, userdata.ClearGenerationsTask) {
		return fmt.Errorf("%w: the plugin does not declare the %s task", errClearGenerationsAdvance, userdata.ClearGenerationsTask)
	}
	payload, err := json.Marshal(map[string]string{"contract": userdata.ContractV6,
		"operation": userdata.OpAdvanceAllClearGenerations, "restoreId": restoreID})
	if err != nil {
		return err
	}
	host := userDataHost{registry: registry}
	provider := userdata.Provider{ID: item.Manifest.ID}
	remaining := int64(-1)
	for {
		reply, err := host.Invoke(ctx, provider, userdata.Call{RequestID: userdata.NewRequestID(), Kind: "task",
			Name: userdata.ClearGenerationsTask, Subject: "system:extension:" + item.Manifest.ID, Role: "system",
			Method: "PUT", Payload: payload})
		if err != nil {
			return fmt.Errorf("%w: %v", errClearGenerationsAdvance, err)
		}
		if !reply.OK {
			return fmt.Errorf("%w: the plugin refused: %s", errClearGenerationsAdvance, reply.Error)
		}
		var answer struct {
			Contract    string `json:"contract"`
			Actors      *int64 `json:"actors"`
			Advanced    *int64 `json:"advanced"`
			Established *int64 `json:"established"`
			Remaining   *int64 `json:"remaining"`
		}
		if json.Unmarshal(reply.Payload, &answer) != nil || answer.Contract != userdata.ContractV6 || answer.Actors == nil ||
			answer.Advanced == nil || answer.Established == nil || answer.Remaining == nil || *answer.Actors < 0 ||
			*answer.Advanced < 0 || *answer.Established < 0 || *answer.Remaining < 0 {
			return fmt.Errorf("%w: the answer is outside the contract", errClearGenerationsAdvance)
		}
		if *answer.Remaining == 0 {
			break
		}
		if remaining >= 0 && *answer.Remaining >= remaining {
			return fmt.Errorf("%w: no progress", errClearGenerationsAdvance)
		}
		remaining = *answer.Remaining
	}
	clearGenerationsAdvancedHook(registry, item.Manifest.ID)
	current, pending, err := registry.readClearGenerationsRestore(item.Manifest.ID)
	if err != nil {
		return err
	}
	if !pending {
		return nil
	}
	if current != restoreID {
		// A newer restore published while this one advanced; its own
		// advance runs next.
		return fmt.Errorf("%w: a newer restore is pending", errClearGenerationsAdvance)
	}
	marker := registry.clearGenerationsMarker(item.Manifest.ID)
	if err := os.Remove(marker); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return syncDirectory(filepath.Dir(marker))
}
