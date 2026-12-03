package extensions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/pluginid"
)

// A plugin ID rename moves an official plugin from its legacy ID to its
// current one. Its files, registry entry and broker-owned data follow it,
// while its actor pseudonyms keep deriving from the ID it had before, which
// the identity ledger records. Each move is journaled so a server stopped in
// the middle finishes it on the next start.

const (
	identityFile      = "identity-ids.json"
	renameJournalFile = "id-renames.json"
)

// Rename journal steps: files still to move, owned data still to move, done.
const (
	renameStepFiles = "files"
	renameStepData  = "data"
	renameStepDone  = "done"
)

type renameRecord struct {
	From       string     `json:"from"`
	To         string     `json:"to"`
	Step       string     `json:"step"`
	StartedAt  time.Time  `json:"startedAt"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
}

// RenameOutcome is what the ID migration did with one plugin.
type RenameOutcome string

const (
	// RenameMoved: the plugin and its data now use the new ID.
	RenameMoved RenameOutcome = "moved"
	// RenameDataPending: the plugin uses the new ID; its broker-owned data
	// moves once the brokers are ready.
	RenameDataPending RenameOutcome = "data_pending"
	// RenameSkipped: the plugin keeps its legacy ID for now (see Reason).
	RenameSkipped RenameOutcome = "skipped"
)

// RenameResult is one plugin the ID migration acted on.
type RenameResult struct {
	From, To string
	Outcome  RenameOutcome
	Reason   string
}

// CapabilityDataRenamer moves the data a broker keeps for one plugin ID to
// another. A move whose source is gone and target is present is done.
type CapabilityDataRenamer interface {
	RenameExtensionData(ctx context.Context, from, to string) error
}

// IdentityID is the ID a plugin's actor pseudonyms derive from: the ID it
// had before any rename, or id itself.
func (registry *Registry) IdentityID(id string) (string, error) {
	registry.identityMu.Lock()
	defer registry.identityMu.Unlock()
	return registry.identityIDLocked(id)
}

func (registry *Registry) identityIDLocked(id string) (string, error) {
	ledger, err := registry.identityLedgerLocked()
	if err != nil {
		return "", err
	}
	if identity, ok := ledger[id]; ok {
		return identity, nil
	}
	return id, nil
}

func (registry *Registry) identityLedgerLocked() (map[string]string, error) {
	if registry.identities != nil {
		return registry.identities, nil
	}
	payload, err := os.ReadFile(filepath.Join(registry.root, identityFile))
	if errors.Is(err, fs.ErrNotExist) {
		registry.identities = map[string]string{}
		return registry.identities, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read plugin identity ledger: %w", err)
	}
	ledger := map[string]string{}
	if err := json.Unmarshal(payload, &ledger); err != nil {
		return nil, fmt.Errorf("decode plugin identity ledger: %w", err)
	}
	for id, identity := range ledger {
		if !identifierPattern.MatchString(id) || !identifierPattern.MatchString(identity) {
			return nil, fmt.Errorf("decode plugin identity ledger: invalid entry %q", id)
		}
	}
	registry.identities = ledger
	return ledger, nil
}

// setIdentityID records that id's pseudonyms derive from identity. An
// identity equal to id removes the entry.
func (registry *Registry) setIdentityID(id, identity string) error {
	registry.identityMu.Lock()
	defer registry.identityMu.Unlock()
	return registry.setIdentityIDsLocked(map[string]string{id: identity})
}

func (registry *Registry) setIdentityIDsLocked(changes map[string]string) error {
	current, err := registry.identityLedgerLocked()
	if err != nil {
		return err
	}
	next := make(map[string]string, len(current)+len(changes))
	for id, identity := range current {
		next[id] = identity
	}
	for id, identity := range changes {
		if identity == "" || identity == id {
			delete(next, id)
		} else {
			next[id] = identity
		}
	}
	payload, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	if err := writeFileAtomic(filepath.Join(registry.root, identityFile), payload); err != nil {
		return fmt.Errorf("write plugin identity ledger: %w", err)
	}
	registry.identities = next
	return nil
}

// moveIdentity makes to derive pseudonyms as from did.
func (registry *Registry) moveIdentity(from, to string) error {
	registry.identityMu.Lock()
	defer registry.identityMu.Unlock()
	identity, err := registry.identityIDLocked(from)
	if err != nil {
		return err
	}
	return registry.setIdentityIDsLocked(map[string]string{to: identity, from: ""})
}

func (registry *Registry) readRenameJournal() ([]renameRecord, error) {
	payload, err := os.ReadFile(filepath.Join(registry.root, renameJournalFile))
	if errors.Is(err, fs.ErrNotExist) {
		return []renameRecord{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read plugin rename journal: %w", err)
	}
	var journal []renameRecord
	if err := json.Unmarshal(payload, &journal); err != nil {
		return nil, fmt.Errorf("decode plugin rename journal: %w", err)
	}
	return journal, nil
}

func (registry *Registry) writeRenameJournal(journal []renameRecord) error {
	payload, err := json.MarshalIndent(journal, "", "  ")
	if err != nil {
		return err
	}
	if err := writeFileAtomic(filepath.Join(registry.root, renameJournalFile), payload); err != nil {
		return fmt.Errorf("write plugin rename journal: %w", err)
	}
	return nil
}

// MigrateLegacyIDs moves every first-party plugin installed, or whose data an
// uninstall kept, under a legacy official ID to its current ID. It finishes
// moves a stopped server left first. Owned broker data moves once the
// capability brokers and provider credential store are set; until then the
// move stays journaled, and a later call completes it. Each call is safe to
// repeat.
func (registry *Registry) MigrateLegacyIDs(ctx context.Context) ([]RenameResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	registry.renameMu.Lock()
	defer registry.renameMu.Unlock()
	registry.mu.Lock()
	journal, err := registry.readRenameJournal()
	if err != nil {
		registry.mu.Unlock()
		return nil, err
	}
	candidates, results, err := registry.legacyCandidates(journal)
	registry.mu.Unlock()
	if err != nil {
		return nil, err
	}
	for _, candidate := range candidates {
		result, moveErr := registry.moveFiles(ctx, candidate, &journal)
		if moveErr != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return results, ctxErr
			}
			slog.Error("move plugin to its new ID", "from", candidate.from, "to", candidate.to, "error", moveErr)
			result.Outcome, result.Reason = RenameSkipped, "error"
		}
		results = append(results, result)
	}
	for index := range journal {
		record := &journal[index]
		if record.Step != renameStepData {
			continue
		}
		moved, dataErr := registry.renameOwnedData(ctx, record.From, record.To)
		if dataErr != nil {
			slog.Error("move plugin broker data to its new ID", "from", record.From, "to", record.To, "error", dataErr)
			continue
		}
		if !moved {
			continue
		}
		now := time.Now().UTC()
		record.Step, record.FinishedAt = renameStepDone, &now
		if err := registry.writeRenameJournal(journal); err != nil {
			return results, err
		}
		slog.Info("moved plugin broker data to its new ID", "from", record.From, "to", record.To)
		for resultIndex := range results {
			if results[resultIndex].To == record.To && results[resultIndex].Outcome == RenameDataPending {
				results[resultIndex].Outcome = RenameMoved
			}
		}
	}
	for _, result := range results {
		switch result.Outcome {
		case RenameSkipped:
			slog.Warn("plugin keeps its legacy ID", "from", result.From, "to", result.To, "reason", result.Reason)
		default:
			slog.Info("moved plugin to its new ID", "from", result.From, "to", result.To, "outcome", string(result.Outcome))
		}
	}
	return results, nil
}

// renameCandidate is one move to make: an unfinished journal record, or a
// new one.
type renameCandidate struct {
	from, to string
	resume   int
}

// legacyCandidates lists the moves to make, and the plugins that keep their
// legacy ID for now. Callers hold registry.mu.
func (registry *Registry) legacyCandidates(journal []renameRecord) ([]renameCandidate, []RenameResult, error) {
	candidates := []renameCandidate{}
	results := []RenameResult{}
	planned := map[string]bool{}
	for index, record := range journal {
		if record.Step == renameStepFiles {
			candidates = append(candidates, renameCandidate{from: record.From, to: record.To, resume: index})
			planned[record.From] = true
		}
	}
	items, err := registry.load()
	if err != nil {
		return nil, nil, err
	}
	installed := map[string]bool{}
	for _, item := range items {
		installed[item.Manifest.ID] = true
	}
	for _, item := range items {
		to, legacy := pluginid.Canonical(item.Manifest.ID)
		if !legacy || planned[item.Manifest.ID] {
			continue
		}
		if reason, err := registry.renameBlocked(item, to, installed); err != nil {
			return nil, nil, err
		} else if reason != "" {
			results = append(results, RenameResult{From: item.Manifest.ID, To: to, Outcome: RenameSkipped, Reason: reason})
			continue
		}
		candidates = append(candidates, renameCandidate{from: item.Manifest.ID, to: to, resume: -1})
		planned[item.Manifest.ID] = true
	}
	// Data an uninstall kept under a legacy ID moves too, so a reinstall
	// under the new ID finds it.
	entries, err := os.ReadDir(filepath.Join(registry.root, "installed"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, nil, fmt.Errorf("list installed plugin data: %w", err)
	}
	for _, entry := range entries {
		from := entry.Name()
		to, legacy := pluginid.Canonical(from)
		if !entry.IsDir() || !legacy || installed[from] || planned[from] {
			continue
		}
		origin, found, err := registry.retainedOrigin(from)
		if err != nil {
			return nil, nil, err
		}
		reason := ""
		switch {
		case !found:
			continue
		case !origin.FirstParty():
			reason = "third_party_origin"
		case installed[to]:
			reason = "target_installed"
		default:
			if exists, err := pathExists(registry.extensionRoot(to)); err != nil {
				return nil, nil, err
			} else if exists {
				reason = "target_data_exists"
			}
		}
		if reason != "" {
			results = append(results, RenameResult{From: from, To: to, Outcome: RenameSkipped, Reason: reason})
			continue
		}
		candidates = append(candidates, renameCandidate{from: from, to: to, resume: -1})
		planned[from] = true
	}
	sort.SliceStable(candidates, func(i, j int) bool { return candidates[i].from < candidates[j].from })
	return candidates, results, nil
}

// renameBlocked is why an installed legacy plugin cannot move yet, or "".
func (registry *Registry) renameBlocked(item Installation, to string, installed map[string]bool) (string, error) {
	id := item.Manifest.ID
	if !item.Origin.FirstParty() {
		return "third_party_origin", nil
	}
	if installed[to] {
		return "target_installed", nil
	}
	if item.UpdateInProgress != nil {
		return "update_in_progress", nil
	}
	for _, path := range []string{
		registry.extensionRoot(to),
		registry.durableInvocationPath(id),
		filepath.Join(registry.extensionRoot(id), "runtime", "protected-restore.json"),
		registry.clearGenerationsMarker(id),
	} {
		exists, err := pathExists(path)
		if err != nil {
			return "", err
		}
		if !exists {
			continue
		}
		if path == registry.extensionRoot(to) {
			return "target_data_exists", nil
		}
		return "recovery_pending", nil
	}
	return "", nil
}

// moveFiles moves one plugin's identity, files and registry entry, in an
// order a restart can resume: journal, identity, directories, registry.
func (registry *Registry) moveFiles(ctx context.Context, candidate renameCandidate, journal *[]renameRecord) (RenameResult, error) {
	result := RenameResult{From: candidate.from, To: candidate.to, Outcome: RenameDataPending}
	workspaceLock := registry.workspaceLock(candidate.from)
	if err := lockContext(ctx, workspaceLock); err != nil {
		return result, err
	}
	defer workspaceLock.Unlock()
	registry.mu.Lock()
	defer registry.mu.Unlock()
	index := candidate.resume
	if index < 0 {
		*journal = append(*journal, renameRecord{From: candidate.from, To: candidate.to, Step: renameStepFiles,
			StartedAt: time.Now().UTC()})
		index = len(*journal) - 1
		if err := registry.writeRenameJournal(*journal); err != nil {
			return result, err
		}
	}
	if err := registry.moveIdentity(candidate.from, candidate.to); err != nil {
		return result, err
	}
	for _, parent := range []string{"installed", "recovery"} {
		if err := moveDirectory(filepath.Join(registry.root, parent, candidate.from),
			filepath.Join(registry.root, parent, candidate.to)); err != nil {
			return result, fmt.Errorf("move plugin %s directory: %w", parent, err)
		}
	}
	items, err := registry.load()
	if err != nil {
		return result, err
	}
	if position := findInstallation(items, candidate.from); position >= 0 {
		if findInstallation(items, candidate.to) >= 0 {
			return result, fmt.Errorf("move plugin %s: %w", candidate.from, ErrConflict)
		}
		items[position].Manifest.ID = candidate.to
		if pending := items[position].PendingUpdate; pending != nil {
			pending.Manifest.ID = candidate.to
		}
		if err := registry.save(items); err != nil {
			return result, err
		}
	}
	(*journal)[index].Step = renameStepData
	if err := registry.writeRenameJournal(*journal); err != nil {
		return result, err
	}
	return result, nil
}

// renameOwnedData moves the plugin's broker-owned data and Core's records
// keyed by its ID. It reports false while the brokers are not set yet.
func (registry *Registry) renameOwnedData(ctx context.Context, from, to string) (bool, error) {
	mux, store := registry.capabilityMux(), registry.providerCredentialEraser()
	if mux == nil || store == nil {
		return false, nil
	}
	if renamer, ok := store.(CapabilityDataRenamer); ok {
		if err := renamer.RenameExtensionData(ctx, from, to); err != nil {
			return false, err
		}
	}
	if err := mux.RenameExtensionData(ctx, from, to); err != nil {
		return false, err
	}
	return true, nil
}

// moveDirectory renames from to to. A missing source with the target present
// is a finished move; both present is a conflict.
func moveDirectory(from, to string) error {
	sourceExists, err := pathExists(from)
	if err != nil {
		return err
	}
	targetExists, err := pathExists(to)
	if err != nil {
		return err
	}
	switch {
	case !sourceExists:
		return nil
	case targetExists:
		return ErrConflict
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o750); err != nil {
		return err
	}
	if err := os.Rename(from, to); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(to))
}

func pathExists(path string) (bool, error) {
	_, err := os.Lstat(path)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return false, err
}
