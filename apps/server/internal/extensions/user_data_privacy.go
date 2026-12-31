package extensions

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/Velvet-Project/velvet-server/internal/pluginid"
	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

// The parent retains all root keys. Each worker call gets only the keys for
// the documents it may access. Keys are never passed to WASI.
type userPrivacy struct {
	records, consent, wrapping, seed []byte
	persisted                        bool
}

// Keep paths, pseudonyms and underlying system errors out of startup logs.
type privacyProblem string

func (p privacyProblem) Error() string { return string(p) }

func UserDataFailureReason(err error) string {
	var problem privacyProblem
	switch {
	case errors.As(err, &problem):
		return problem.Error()
	case errors.Is(err, fs.ErrPermission):
		return "permission denied on the User Data namespace"
	case errors.Is(err, ErrConflict):
		return "check User Data storage limits and pending operations"
	default:
		return "check the User Data directory, available space and permissions"
	}
}

func subkey(key []byte, scope string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("velvet/user-data/v1\x00" + scope))
	return mac.Sum(nil)
}

const recordPrefix = "VUD1"
const recordOverhead = 4 + 12 + 16 // prefix, random nonce, authentication tag
const wrappedIdentitySize = 32 + 32 + recordOverhead

func documentKey(key []byte, name string) []byte {
	if len(key) != 32 {
		return nil
	}
	return subkey(key, "document/"+name)
}
func sealRecord(key []byte, name string, plain []byte) ([]byte, error) {
	return sealDocument(documentKey(key, name), name, plain)
}
func openRecord(key []byte, name string, encoded []byte) ([]byte, error) {
	return openDocument(documentKey(key, name), name, encoded)
}

func recordCipher(key []byte) (cipher.AEAD, error) {
	if len(key) != 32 {
		return nil, ErrInvalid
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}
func sealDocument(key []byte, name string, plain []byte) ([]byte, error) {
	aead, err := recordCipher(key)
	if err != nil {
		return nil, err
	}
	return aead.Seal([]byte(recordPrefix), nil, plain, []byte(name)), nil
}
func openDocument(key []byte, name string, encoded []byte) ([]byte, error) {
	aead, err := recordCipher(key)
	if err != nil || !bytes.HasPrefix(encoded, []byte(recordPrefix)) {
		return nil, ErrInvalid
	}
	return aead.Open(nil, nil, encoded[len(recordPrefix):], []byte(name))
}

// Clear counters and tombstones contain only generation numbers and restore
// markers. Core must merge them before invoking the guest, even on restore.
func privateRecord(name string) bool {
	return !restoredClearGenerationsEntry(name)
}

// The shared pseudonym key stays independent of the optional storage key.
func (r *Registry) seedPath() string { return filepath.Join(r.root, ".user-data-storage-key") }

// Called only after explicit uninstall-delete has removed the namespace,
// under the publication and registry locks. A reinstall in this process must
// also use a fresh seed. With a lost key, configure a new one on restart.
func (r *Registry) deleteUserDataSeed() error {
	if err := os.Remove(r.seedPath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	r.userDataWorker.close()
	if r.privacy != nil {
		r.privacy.persisted = false
		if len(r.privacy.wrapping) == 32 {
			fresh := make([]byte, 32)
			if _, err := rand.Read(fresh); err != nil {
				return err
			}
			r.useSeed(fresh)
		}
	}
	return syncDirectory(r.root)
}

func (r *Registry) saveSeed() error {
	if r.privacy.persisted {
		return nil
	}
	if len(r.privacy.seed) != 32 {
		return ErrInvalid
	}
	raw, err := sealRecord(r.privacy.wrapping, "storage-seed", r.privacy.seed)
	if err != nil {
		return err
	}
	if err := atomicWriteFile(r.seedPath(), raw, 0600); err != nil {
		return err
	}
	r.privacy.persisted = true
	return nil
}

func (r *Registry) useSeed(seed []byte) {
	r.privacy.seed = seed
	r.privacy.records = subkey(seed, "records")
	r.privacy.consent = subkey(seed, "consent")
}

func (r *Registry) decodeIdentity(raw []byte) ([]byte, []byte, error) {
	if len(raw) == 32 {
		return raw, nil, nil // pre-encryption installation
	}
	if r.privacy == nil || len(raw) != wrappedIdentitySize {
		return nil, nil, ErrInvalid
	}
	plain, err := openRecord(r.privacy.wrapping, "backup-identity", raw)
	if err != nil || len(plain) != 64 {
		return nil, nil, ErrInvalid
	}
	return plain[:32], plain[32:], nil
}

// ConfigureBackupPrivacy never rewrites live keys or starts a migration.
// A pre-upgrade archive must be possible before the first server startup.
func (r *Registry) ConfigureBackupPrivacy(key []byte) error {
	if err := r.bindPrivacy(key, nil, false); err != nil {
		r.privacy = &userPrivacy{}
		return err
	}
	return nil
}

func (r *Registry) bindPrivacy(key, previous []byte, migrate bool) error {
	r.privacy = &userPrivacy{}
	if len(key) != 0 && len(key) != 32 || len(previous) != 0 && len(previous) != 32 {
		return ErrInvalid
	}
	if len(key) == 0 && len(previous) != 0 {
		return ErrInvalid
	}
	if len(key) > 0 {
		r.privacy.wrapping = subkey(key, "wrapping")
	}
	raw, err := os.ReadFile(r.seedPath())
	if errors.Is(err, fs.ErrNotExist) {
		if _, err := os.Lstat(filepath.Join(r.extensionRoot(UserDataPluginID), ".sealed-v1")); !errors.Is(err, fs.ErrNotExist) {
			return privacyProblem("missing User Data storage seed")
		}
		if len(key) == 0 {
			return nil
		}
		seed := make([]byte, 32)
		if _, err = rand.Read(seed); err != nil {
			return err
		}
		r.useSeed(seed)
		return nil
	}
	if err != nil {
		return err
	}
	seed, err := openRecord(r.privacy.wrapping, "storage-seed", raw)
	if err != nil && migrate && len(previous) == 32 {
		seed, err = openRecord(subkey(previous, "wrapping"), "storage-seed", raw)
	} else if err == nil {
		r.privacy.persisted = true
	}
	if err != nil || len(seed) != 32 {
		return privacyProblem("cannot unlock User Data storage seed with VELVET_USER_DATA_KEY")
	}
	r.useSeed(seed)
	if migrate {
		return r.saveSeed()
	}
	return nil
}

func (r *Registry) ConfigureUserDataPrivacy(ctx context.Context, key, previous []byte) (failure error) {
	defer func() {
		if failure != nil {
			r.privacy = &userPrivacy{}
		}
	}()
	if err := r.bindPrivacy(key, previous, true); err != nil {
		return err
	}
	if len(key) == 0 {
		return nil
	}
	items, err := r.List(ctx)
	if err != nil {
		return err
	}
	// Uninstall with "retain data" keeps this namespace without a registry
	// row. Protect it too, including before any later reinstall.
	limit := int64(1 << 40) // maximum namespace accepted by ValidateManifest
	for _, item := range items {
		if item.Manifest.ID != UserDataPluginID {
			continue
		}
		if err := r.recoverInvocationData(ctx, item); err != nil {
			return err
		}
		limit = item.Manifest.Limits.MaxStorageBytes
		break
	}
	root := r.extensionRoot(UserDataPluginID)
	if _, err := os.Stat(root); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if err := r.saveSeed(); err != nil {
		return err
	}
	// Recovery above has already selected the published data. User Data
	// never uses direct workspaces. Incomplete copies may be truncated and
	// must not participate in validation of the published namespace.
	if err := r.removeStaleUserWorkspaces(ctx); err != nil {
		return err
	}
	previousDir := filepath.Join(root, "runtime", "previous-data")
	if _, err := os.Lstat(previousDir); err == nil {
		if err := r.protectTree(ctx, previousDir, limit, true); err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return r.protectUserData(ctx, limit)
}

// Startup only, before admitting any invocations. Confine cleanup to the
// registry root even if a workspace parent has been replaced with a link.
func (r *Registry) removeStaleUserWorkspaces(ctx context.Context) error {
	root, err := os.OpenRoot(r.root)
	if err != nil {
		return err
	}
	defer root.Close()
	dir, err := root.OpenRoot(filepath.Join("installed", UserDataPluginID, "runtime", "workspaces"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer dir.Close()
	entries, err := fs.ReadDir(dir.FS(), ".")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() && strings.HasPrefix(entry.Name(), "invoke-") {
			if err := dir.RemoveAll(entry.Name()); err != nil {
				return err
			}
		}
	}
	return nil
}

// The marker closes the one-time plaintext migration. An interrupted pass
// can safely encounter both file formats. Afterward, only a deliberate
// restore may supply legacy records.
func (r *Registry) protectUserData(ctx context.Context, limit int64) error {
	root := r.extensionRoot(UserDataPluginID)
	data := filepath.Join(root, "data")
	entries, err := os.ReadDir(data)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info, err := os.Stat(filepath.Join(r.root, ".identity-key")); err != nil || info.Size() != 32 {
		if len(entries) > 0 {
			return privacyProblem("user data exists without its extension identity")
		}
		return nil
	}
	if err := r.saveSeed(); err != nil {
		return err
	}
	marker := filepath.Join(root, ".sealed-v1")
	_, err = os.Stat(marker)
	legacy := errors.Is(err, fs.ErrNotExist)
	if err != nil && !legacy {
		return err
	}
	if err := r.protectTree(ctx, data, limit, legacy); err != nil {
		return err
	}
	if legacy {
		return atomicWriteFile(marker, []byte("1"), 0600)
	}
	return nil
}

func (r *Registry) protectTree(ctx context.Context, dir string, limit int64, allowLegacy bool) error {
	if len(r.privacy.records) != 32 {
		return privacyProblem("configure VELVET_USER_DATA_KEY before restoring user data")
	}
	size, err := ownedTreeSize(ctx, dir, limit)
	if err != nil {
		return err
	}
	// Authenticate existing records and reserve space for all remaining
	// envelopes before replacing any file. A failed preflight changes no data.
	type legacyDocument struct{ file, name string }
	var legacy []legacyDocument
	err = filepath.WalkDir(dir, func(file string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		if !entry.Type().IsRegular() {
			return ErrInvalid
		}
		rel, err := filepath.Rel(dir, file)
		if err != nil {
			return err
		}
		name := strings.TrimSuffix(filepath.ToSlash(rel), ".tmp")
		if !privateRecord(name) {
			return nil
		}
		data, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		if bytes.HasPrefix(data, []byte(recordPrefix)) {
			_, err = openRecord(r.privacy.records, name, data)
			return err
		}
		if !allowLegacy {
			return ErrInvalid
		}
		size += recordOverhead
		if size > limit {
			return ErrConflict
		}
		legacy = append(legacy, legacyDocument{file, name})
		return nil
	})
	if errors.Is(err, ErrConflict) {
		return privacyProblem("insufficient plugin storage quota to encrypt user data")
	}
	if err != nil {
		return privacyProblem("user data could not be authenticated or migrated")
	}
	for _, doc := range legacy {
		if err := ctx.Err(); err != nil {
			return err
		}
		data, err := os.ReadFile(doc.file)
		if err != nil {
			return privacyProblem("cannot read legacy user data")
		}
		encoded, err := sealRecord(r.privacy.records, doc.name, data)
		if err != nil {
			return err
		}
		check, err := openRecord(r.privacy.records, doc.name, encoded)
		if err != nil || !bytes.Equal(check, data) {
			return ErrInvalid
		}
		// Keep an interrupted temporary write outside the tree. Its random
		// temporary name would otherwise fail the path check on restart.
		if err := atomicWriteFileFrom(filepath.Dir(dir), doc.file, encoded, 0600); err != nil {
			return privacyProblem("cannot publish encrypted user data")
		}
	}
	return nil
}

// BackupNeedsEncryption checks the namespaces actually included in the
// archive. A retained namespace without a package is outside that archive.
func (r *Registry) BackupNeedsEncryption(ctx context.Context) (bool, error) {
	items, err := r.List(ctx)
	if err != nil {
		return false, err
	}
	for _, item := range items {
		if id, _ := pluginid.Canonical(item.Manifest.ID); id == UserDataPluginID {
			present, err := hasDocuments(ctx, filepath.Join(r.extensionRoot(item.Manifest.ID), "data"))
			if present || err != nil {
				return present, err
			}
		}
	}
	return false, nil
}

// Include retained files even when the storage grant has been revoked.
func (r *Registry) PrivateDataPresent(ctx context.Context) (bool, error) {
	return hasDocuments(ctx, filepath.Join(r.extensionRoot(UserDataPluginID), "data"))
}
func hasDocuments(ctx context.Context, root string) (bool, error) {
	if _, err := os.Lstat(root); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	found := false
	err := filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !d.IsDir() {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	return found, err
}

// PrivateStorageReady is used during restore planning for pre-encryption
// archives. Those have no wrapped identity to signal a required key.
func (r *Registry) PrivateStorageReady() bool {
	return r.privacy != nil && len(r.privacy.wrapping) == 32
}

// CheckBackupIdentity also verifies the wrapping key on an empty target.
// Randomized wrapping makes comparing archive hashes insufficient.
func (r *Registry) CheckBackupIdentity(raw []byte) error {
	id, seed, err := r.decodeIdentity(raw)
	if err != nil {
		return errors.New("cannot unlock backup identity with VELVET_USER_DATA_KEY")
	}
	if seed != nil && r.privacy.persisted && !hmac.Equal(seed, r.privacy.seed) {
		return ErrConflict
	}
	existing, err := os.ReadFile(filepath.Join(r.root, ".identity-key"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !hmac.Equal(existing, id) {
		return ErrConflict
	}
	return nil
}

// The opt-in is a host-only marker. Neither installation archives nor the
// mounted plugin workspace can grant consent on a user's behalf.
func (r *Registry) consentPath(actor string) string {
	return filepath.Join(r.extensionRoot(UserDataPluginID), "consent", hex.EncodeToString(subkey(r.privacy.consent, actor)))
}
func (r *Registry) consented(actor string) bool {
	enabled, _ := r.readConsent(actor)
	return enabled
}

// Only a missing marker means sync is off. A failed read cannot establish
// storage authority, even the decision to use local storage.
func (r *Registry) readConsent(actor string) (bool, error) {
	if len(r.privacy.consent) != 32 {
		return false, userdata.ErrUnavailable
	}
	raw, err := os.ReadFile(r.consentPath(actor))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil || !hmac.Equal(raw, subkey(r.privacy.consent, "enabled/"+actor)) {
		return false, userdata.ErrUnavailable
	}
	return true, nil
}

func (r *Registry) UserDataConsent(ctx context.Context, subject string, change *bool) (bool, error) {
	if !r.PrivateStorageReady() || !strings.HasPrefix(subject, "oidc\x00") {
		return false, userdata.ErrUnavailable
	}
	actor, err := r.extensionActor(UserDataPluginID, subject, "user")
	if err != nil {
		return false, err
	}
	lock := r.workspaceLock(UserDataPluginID)
	if err = lockContext(ctx, lock); err != nil {
		return false, err
	}
	defer lock.Unlock()
	if change == nil {
		return r.readConsent(actor.ID)
	}
	file := r.consentPath(actor.ID)
	if *change {
		if _, err := r.userDataStore(ctx); err != nil {
			return false, err
		}
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			return false, err
		}
		err = atomicWriteFile(file, subkey(r.privacy.consent, "enabled/"+actor.ID), 0600)
	} else {
		err = os.Remove(file)
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		if err == nil {
			err = syncUserDataPath(filepath.Dir(file))
		}
	}
	if err != nil {
		return false, fmt.Errorf("save user data consent: %w", err)
	}
	return *change, nil
}

type storageReview struct{}

// WithStorageReview records explicit acceptance of the hosting warning in
// this request. Background upgrades have no authority to grant it.
func WithStorageReview(ctx context.Context) context.Context {
	return context.WithValue(ctx, storageReview{}, true)
}

// Checked inside the workspace lock, after queueing. A queued operation can
// never publish after consent has been withdrawn on another device.
func (r *Registry) admitPrivateCall(ctx context.Context, item Installation, request Request) error {
	if request.Kind == "migration" && item.State == StateMigrating {
		return nil
	}
	if len(r.privacy.records) == 0 || !item.StorageReviewed {
		return userdata.ErrUnavailable
	}
	if request.Kind == "task" && request.userDataCall != nil && request.Actor != nil && request.Actor.Role == "system" && (request.Name == userdata.ClearGenerationsTask || request.Name == userdata.ReleaseScheduleTask) {
		return nil
	}
	if request.Kind != "resource" || request.Actor == nil || request.userDataCall == nil {
		return userdata.ErrUnavailable
	}
	// The internal legacy handoff moves existing server data. An authenticated
	// owner may always erase, including after stopping sync.
	op := request.userDataCall.Operation
	if (ctx.Value(restoreGateExempt{}) != nil && (op == userdata.OpGetClearGenerations || op == userdata.OpImport)) || op == userdata.OpEraseAll || r.consented(request.Actor.ID) {
		return nil
	}
	return userdata.ErrUnavailable
}
