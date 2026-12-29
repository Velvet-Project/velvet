package playback

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// This is a bytes cache, never an authorization cache. Only fully verified,
// completed packages enter it. Every consumer receives its own session index.
const packageCacheMaxBytes int64 = 20 << 30
const packageCacheTTL = 24 * time.Hour

var packageLocks = struct {
	sync.Mutex
	entries map[string]*packageLock
	// leases are plans' reservations of cached packages, by package path.
	// They live under the same mutex prune holds while it decides and takes
	// a package out of the cache, so a check and its lease are atomic with
	// eviction.
	leases map[string]map[*PackageLease]struct{}
}{entries: make(map[string]*packageLock), leases: make(map[string]map[*PackageLease]struct{})}

type packageLock struct {
	token chan struct{}
	users int
}

// A plan that serves a cached package (an offset request answered from a
// complete package from the beginning) holds a lease on it until its own
// session's delivery takes the package lock, or its own TTL passes: a prune in
// between must not evict it and leave the viewer waiting on a full encode
// from 0. Each plan has its own lease, so one session's delivery never ends
// another plan's.
const packageLeaseTTL = 5 * time.Minute

// PackageLease is one plan's reservation of a cached package.
type PackageLease struct {
	path      string
	sessionID string
	until     time.Time
	resumeMS  int64
}

// testHookAfterPackageCheck runs between a planner's cache check and its
// lease, with the cache locked (tests only).
var testHookAfterPackageCheck func()

func (service *DeliveryService) packagePath(key string) string {
	return filepath.Join(service.config.PersistentRoot, "playback-packages", key)
}

// ReserveCompletePackage leases the complete cached package a session
// created with these parameters, from the source with this digest, would be
// served from. ok is false when there is none. The planner binds the lease
// to the session it creates (Bind) or drops it if it creates none (Release).
func (service *DeliveryService) ReserveCompletePackage(params storage.CreatePlaybackSessionParams,
	sourceSHA256 string) (*PackageLease, bool) {
	work := storage.PlaybackSessionWork{Session: params.PendingSession(), SourceSHA256: sourceSHA256}
	var start hardwareStart
	if _, progressive := service.repository.(progressiveDeliveryRepository); progressive && hardwareTranscode(work.Session) {
		start = service.hardwareStart(work.Session)
		if start.refused() {
			return nil, false
		}
		if start.site == decodeInSoftware {
			// Reservation happens before the session exists, so derive the plan without recording it.
			work.Session = softwareFallbackSession(work.Session)
		}
	}
	key := progressivePackageKey(work, start)
	if key == "" {
		return nil, false
	}
	packageLocks.Lock()
	defer packageLocks.Unlock()
	now := time.Now()
	// Swept on every reservation, a cache miss included.
	sweepExpiredLeases(now)
	if service.cachedPackageRoot(key) == "" {
		return nil, false
	}
	if testHookAfterPackageCheck != nil {
		testHookAfterPackageCheck()
	}
	path := service.packagePath(key)
	lease := &PackageLease{path: path, until: now.Add(packageLeaseTTL)}
	leases := packageLocks.leases[path]
	if leases == nil {
		leases = make(map[*PackageLease]struct{})
		packageLocks.leases[path] = leases
	}
	leases[lease] = struct{}{}
	return lease, true
}

// Bind names the session whose delivery ends the lease.
func (lease *PackageLease) Bind(sessionID string) {
	packageLocks.Lock()
	defer packageLocks.Unlock()
	lease.sessionID = sessionID
}

// ResumeAt records where the viewer starts in the package, so its delivery
// publishes that part first. It is a hint only.
func (lease *PackageLease) ResumeAt(positionMS int64) {
	packageLocks.Lock()
	defer packageLocks.Unlock()
	lease.resumeMS = positionMS
}

// sessionResumeMS is where sessionID's plan resumes in its cached package, or 0.
func sessionResumeMS(sessionID string) int64 {
	packageLocks.Lock()
	defer packageLocks.Unlock()
	for _, leases := range packageLocks.leases {
		for lease := range leases {
			if lease.sessionID == sessionID {
				return lease.resumeMS
			}
		}
	}
	return 0
}

// Release ends the lease (a plan that created no session).
func (lease *PackageLease) Release() {
	packageLocks.Lock()
	defer packageLocks.Unlock()
	if leases := packageLocks.leases[lease.path]; leases != nil {
		delete(leases, lease)
		if len(leases) == 0 {
			delete(packageLocks.leases, lease.path)
		}
	}
}

// releaseSessionLeases ends the leases a session's plan took, when its
// delivery ends, however it ends.
func releaseSessionLeases(sessionID string) {
	packageLocks.Lock()
	defer packageLocks.Unlock()
	for path, leases := range packageLocks.leases {
		for lease := range leases {
			if lease.sessionID == sessionID {
				delete(leases, lease)
			}
		}
		if len(leases) == 0 {
			delete(packageLocks.leases, path)
		}
	}
}

// sweepExpiredLeases removes every expired lease, for any package: a plan
// whose session never reached delivery (a crash, a closed queue) leaves one.
// The caller holds packageLocks.
func sweepExpiredLeases(now time.Time) {
	for path, leases := range packageLocks.leases {
		for lease := range leases {
			if !now.Before(lease.until) {
				delete(leases, lease)
			}
		}
		if len(leases) == 0 {
			delete(packageLocks.leases, path)
		}
	}
}

// packageLeased reports whether a live lease holds the package. The caller
// holds packageLocks.
func packageLeased(path string, now time.Time) bool {
	for lease := range packageLocks.leases[path] {
		if now.Before(lease.until) {
			return true
		}
	}
	return false
}

// lockPackage takes the package's lock for session. A wait behind another
// encode of the same package is logged, with how long it took.
func lockPackage(ctx context.Context, key, session string) (func(), error) {
	packageLocks.Lock()
	lock := packageLocks.entries[key]
	if lock == nil {
		lock = &packageLock{token: make(chan struct{}, 1)}
		packageLocks.entries[key] = lock
	}
	lock.users++
	packageLocks.Unlock()
	releaseRef := func() {
		packageLocks.Lock()
		defer packageLocks.Unlock()
		lock.users--
		if lock.users == 0 {
			delete(packageLocks.entries, key)
		}
	}
	select {
	case lock.token <- struct{}{}:
		return func() { <-lock.token; releaseRef() }, nil
	default:
	}
	began := time.Now()
	slog.Info("playback waits for another holder of its package", "session", session,
		"package", filepath.Base(key))
	select {
	case lock.token <- struct{}{}:
		slog.Info("playback took its package", "session", session, "package", filepath.Base(key),
			"waited_ms", time.Since(began).Milliseconds())
		return func() { <-lock.token; releaseRef() }, nil
	case <-ctx.Done():
		releaseRef()
		slog.Info("playback stopped waiting for its package", "session", session,
			"waited_ms", time.Since(began).Milliseconds())
		return nil, ctx.Err()
	}
}

func playbackPackageKey(work storage.PlaybackSessionWork) string {
	if len(work.SourceSHA256) != 64 {
		return ""
	}
	if _, err := hex.DecodeString(work.SourceSHA256); err != nil {
		return ""
	}
	session := work.Session
	value, _ := json.Marshal(struct {
		Version, Source, View, Projection, Stereo, Executor string
		Width, Height, Bitrate                              int64
		HorizontalFOV, VerticalFOV                          float64
		Plan                                                any
		// StartMS keeps packages of different start positions apart; it is
		// omitted at 0, so a package from the beginning keeps its identity.
		StartMS int64 `json:",omitempty"`
	}{"hls-event-v1", work.SourceSHA256, session.ViewMode, session.Projection, session.StereoLayout,
		session.Executor, session.RenditionWidth, session.RenditionHeight, session.Bitrate,
		session.HorizontalFOV, session.VerticalFOV, playbackStreamPlan(session), session.StartPositionMS})
	digest := sha256.Sum256(value)
	return hex.EncodeToString(digest[:])
}

// progressivePackageKey separates CPU-decode flights and their package locks by device.
func progressivePackageKey(work storage.PlaybackSessionWork, start hardwareStart) string {
	key := playbackPackageKey(work)
	if key == "" || start.site != decodeOnCPU {
		return key
	}
	device := hardwarestall.DeviceKey(work.Session.Executor, work.Session.ExecutorDevice)
	digest := sha256.Sum256([]byte(key + "\x00cpu-decode\x00" + device))
	return hex.EncodeToString(digest[:])
}

func copyPackage(ctx context.Context, source, target string) (int64, error) {
	entries, err := os.ReadDir(source)
	if err != nil {
		return 0, err
	}
	var size int64
	for _, entry := range entries {
		if entry.Name() == ".checksums.json" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			return 0, errors.New("invalid package entry")
		}
		size += info.Size()
		from, to := filepath.Join(source, entry.Name()), filepath.Join(target, entry.Name())
		if err := linkOrCopy(ctx, from, to); err != nil {
			return 0, err
		}
	}
	return size, nil
}

// linkFile is os.Link; tests replace it to stand for storage without hard links.
var linkFile = os.Link

func linkOrCopy(ctx context.Context, from, to string) error {
	if err := linkFile(from, to); err == nil {
		return nil
	}
	input, err := os.Open(from)
	if err != nil {
		return err
	}
	defer input.Close()
	output, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o640)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(output, &contextReader{ctx: ctx, reader: input})
	if copyErr == nil {
		copyErr = output.Sync()
	}
	closeErr := output.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

func (service *DeliveryService) loadCachedPackage(ctx context.Context, key, stage string) bool {
	root := service.cachedPackageRoot(key)
	if root == "" {
		return false
	}
	if _, err := copyPackage(ctx, root, stage); err != nil {
		_ = clearPlaybackStage(stage)
		return false
	}
	return true
}

func (service *DeliveryService) cachedPackageRoot(key string) string {
	if key == "" {
		return ""
	}
	root := filepath.Join(service.config.PersistentRoot, "playback-packages", key)
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || time.Since(info.ModTime()) > packageCacheTTL {
		return ""
	}
	body, err := os.ReadFile(filepath.Join(root, "media.m3u8"))
	if err != nil || !strings.Contains(string(body), "#EXT-X-ENDLIST") {
		return ""
	}
	index := readPackageIndex(root)
	if len(index) == 0 {
		return ""
	}
	for name, file := range index {
		if filepath.Base(name) != name || strings.HasPrefix(name, ".") {
			return ""
		}
		info, err := os.Lstat(filepath.Join(root, name))
		if err != nil || !info.Mode().IsRegular() || info.Size() != file.Size {
			return ""
		}
	}
	_ = os.Chtimes(root, time.Now(), time.Now())
	return root
}

type cachedPackageFile struct {
	SHA256 string
	Size   int64
	// Keyframe is the offset and length of a segment's leading keyframe, so a
	// replay lists I-frames without reading every segment.
	Keyframe *[2]int64 `json:",omitempty"`
}

func readPackageIndex(root string) map[string]cachedPackageFile {
	if root == "" {
		return nil
	}
	info, err := os.Stat(filepath.Join(root, ".checksums.json"))
	if err != nil || info.Size() > 8<<20 {
		return nil
	}
	body, err := os.ReadFile(filepath.Join(root, ".checksums.json"))
	if err != nil {
		return nil
	}
	var index map[string]cachedPackageFile
	if json.Unmarshal(body, &index) != nil || len(index) > storage.MaxPlaybackResources {
		return nil
	}
	return index
}

func cachedChecksums(root string) map[string]string {
	checksums := make(map[string]string)
	for name, file := range readPackageIndex(root) {
		if _, err := hex.DecodeString(file.SHA256); err == nil && len(file.SHA256) == 64 && filepath.Base(name) == name {
			checksums[name] = file.SHA256
		}
	}
	return checksums
}

// cacheProducedPackage caches a completed package under the key of the
// executor that actually produced it. A hardware session packaged in
// software (softwareFallback) is cached as software: under the GPU's key, a
// later session on the recovered GPU would be served the software package
// and its row would name the GPU. key, the session's own key, is locked by
// the caller; a software key is locked here for the promotion.
func (service *DeliveryService) cacheProducedPackage(ctx context.Context, work storage.PlaybackSessionWork, key string,
	softwareFallback bool, stage string, known map[string]string) error {
	// A package that overshot its budget after publication is never
	// cached, under either key; skip before taking the software-cache lock.
	if takeStageUncacheable(stage) {
		return nil
	}
	if !softwareFallback || key == "" {
		return service.cacheCompletedPackage(ctx, key, stage, known)
	}
	// The package holds the capped software plan of a late fallback, so it is
	// cached under that plan's key.
	produced := work
	produced.Session = softwareFallbackSession(work.Session)
	softwareKey := playbackPackageKey(produced)
	if softwareKey == key {
		return service.cacheCompletedPackage(ctx, key, stage, known)
	}
	unlock, err := lockPackage(ctx, filepath.Join(service.config.PersistentRoot, "playback-packages", softwareKey),
		work.Session.ID)
	if err != nil {
		return err
	}
	defer unlock()
	return service.cacheCompletedPackage(ctx, softwareKey, stage, known)
}

func (service *DeliveryService) cacheCompletedPackage(ctx context.Context, key, stage string, known map[string]string) error {
	// A package that overshot its budget after publication is served,
	// never cached for the next viewer.
	if takeStageUncacheable(stage) || key == "" {
		return nil
	}
	manifest, err := os.ReadFile(filepath.Join(stage, "media.m3u8"))
	if err != nil || !strings.Contains(string(manifest), "#EXT-X-ENDLIST") {
		return errors.New("incomplete package cannot be cached")
	}
	parent := filepath.Join(service.config.PersistentRoot, "playback-packages")
	if err := os.MkdirAll(parent, 0o750); err != nil {
		return err
	}
	temp, err := os.MkdirTemp(parent, ".package-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temp)
	size, err := copyPackage(ctx, stage, temp)
	if err != nil {
		return err
	}
	if size > packageCacheMaxBytes {
		return nil
	}
	checksums := make(map[string]cachedPackageFile)
	files, err := os.ReadDir(temp)
	if err != nil {
		return err
	}
	keyframes := packageKeyframes(temp)
	for _, file := range files {
		digest := known[file.Name()]
		if digest == "" {
			digest, err = fileSHA256(ctx, filepath.Join(temp, file.Name()))
			if err != nil {
				return err
			}
		}
		info, err := file.Info()
		if err != nil {
			return err
		}
		checksums[file.Name()] = cachedPackageFile{SHA256: digest, Size: info.Size(), Keyframe: keyframes[file.Name()]}
	}
	index, err := json.Marshal(checksums)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(temp, ".checksums.json"), index, 0o640); err != nil {
		return err
	}
	target := filepath.Join(parent, key)
	// The per-key lock covers generation, promotion, and cache adoption.
	if err := os.RemoveAll(target); err != nil {
		return err
	}
	if err := os.Rename(temp, target); err != nil {
		return err
	}
	service.prunePackageCache()
	return nil
}

// packageKeyframes finds each segment's leading keyframe. It is empty for a
// package without an I-frame playlist.
func packageKeyframes(root string) map[string]*[2]int64 {
	keyframes := map[string]*[2]int64{}
	unnamed := func(_ string, _ int, name string) (namedPlaybackResource, error) {
		return namedPlaybackResource{id: name}, nil
	}
	listed, err := namePlaybackPlaylist("", filepath.Join(root, "media.m3u8"), 0, unnamed)
	if err != nil {
		return keyframes
	}
	index := newIFrameIndex()
	if _, err := buildIFramePlaylist(root, listed.lines, listed.inits, listed.segments, index); err != nil {
		return keyframes
	}
	for name, span := range index.segments {
		keyframes[name] = &[2]int64{span.offset, span.length}
	}
	return keyframes
}

// evictedPackagePrefix names packages taken out of the cache whose files are still being removed. A stop can leave
// one behind; the next prune removes it. Servers that do not know it remove it as an abandoned build.
const evictedPackagePrefix = ".package-evicted-"

// removePackage deletes a package's files.
func (service *DeliveryService) removePackage(path string) error {
	if service.removeFiles != nil {
		return service.removeFiles(path)
	}
	return os.RemoveAll(path)
}

func (service *DeliveryService) stopped() bool {
	service.mu.Lock()
	defer service.mu.Unlock()
	return service.closed
}

func (service *DeliveryService) prunePackageCache() {
	// A session that has just cached its package does not wait for a removal that is under way; the next one in
	// two minutes sees that package.
	if !service.pruning.TryLock() {
		return
	}
	defer service.pruning.Unlock()
	root := filepath.Join(service.config.PersistentRoot, "playback-packages")
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	type cached struct {
		name     string
		modified time.Time
		bytes    int64
	}
	// What cannot be removed is tried again by every prune, so it is logged once for all of it.
	var failures []error
	defer func() {
		if len(failures) > 0 {
			slog.Warn("remove cached playback packages", "failures", len(failures), "error", failures[0])
		}
	}()
	packages := []cached{}
	var total int64
	for _, entry := range entries {
		if !entry.IsDir() || (len(entry.Name()) != 64 && !strings.HasPrefix(entry.Name(), ".package-")) {
			continue
		}
		if len(entry.Name()) == 64 {
			if _, err := hex.DecodeString(entry.Name()); err != nil {
				continue
			}
		}
		// A stop waits for one package at most. The next start finds the rest.
		if service.stopped() {
			return
		}
		evicted := strings.HasPrefix(entry.Name(), evictedPackagePrefix)
		if evicted {
			err := service.removePackage(filepath.Join(root, entry.Name()))
			if err == nil {
				continue
			}
			failures = append(failures, err)
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if !evicted && strings.HasPrefix(entry.Name(), ".package-") {
			// Builds are bounded to two hours; never evict an in-progress promotion.
			if time.Since(info.ModTime()) > packageCacheTTL {
				_ = os.RemoveAll(filepath.Join(root, entry.Name()))
			}
			continue
		}
		files, err := os.ReadDir(filepath.Join(root, entry.Name()))
		if err != nil {
			continue
		}
		item := cached{name: entry.Name(), modified: info.ModTime()}
		for _, file := range files {
			if stat, err := file.Info(); err == nil {
				item.bytes += stat.Size()
			}
		}
		total += item.bytes // Also of an evicted package that stays: its files take the room.
		if !evicted {
			packages = append(packages, item)
		}
	}
	sort.Slice(packages, func(i, j int) bool { return packages[i].modified.Before(packages[j].modified) })
	count := len(packages)
	packageLocks.Lock()
	sweepExpiredLeases(time.Now())
	packageLocks.Unlock()
	for _, item := range packages {
		if time.Since(item.modified) <= packageCacheTTL && total <= packageCacheMaxBytes && count <= 32 {
			continue
		}
		if service.stopped() {
			return
		}
		evicted, ok, err := evictPackage(root, item.name, item.modified)
		if err != nil {
			failures = append(failures, err)
		}
		if !ok {
			continue
		}
		count--
		if evicted != "" {
			if err := service.removePackage(evicted); err != nil {
				failures = append(failures, err)
				continue
			}
		}
		total -= item.bytes
	}
}

// evictPackage takes an unused package out of the cache and returns where its files are now. Every plan and every
// delivery needs packageLocks, and removing the files of a large package takes long, so only the rename happens
// under it: a session finds the package whole or not at all, and one that makes it again has its place free. A
// package used or made again since it was listed with this time stays.
//
// Where the rename fails, as on a full disk without room for the longer name, the files are deleted under the lock
// after all: then the cache must be able to shrink. The path is empty, and the error says why.
func evictPackage(root, name string, modified time.Time) (evicted string, ok bool, err error) {
	packageLocks.Lock()
	defer packageLocks.Unlock()
	now := time.Now()
	path := filepath.Join(root, name)
	if packageLocks.entries[path] != nil || packageLeased(path, now) {
		return "", false, nil
	}
	if info, err := os.Lstat(path); err != nil || !info.ModTime().Equal(modified) {
		return "", false, nil
	}
	evicted = filepath.Join(root, evictedPackagePrefix+name+"-"+strconv.FormatInt(now.UnixNano(), 36))
	if err := os.Rename(path, evicted); err != nil {
		removeErr := os.RemoveAll(path)
		return "", removeErr == nil, errors.Join(err, removeErr)
	}
	return evicted, true, nil
}
