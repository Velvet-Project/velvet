package playback

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/mediaexec"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// DolbyVisionStore finds a rendition's file and keeps the Dolby Vision
// configuration read from it.
type DolbyVisionStore interface {
	ResolveRenditionOriginal(ctx context.Context, sceneID, renditionID string) (storage.OriginalMediaLocation, error)
	SetInspectionDolbyVision(ctx context.Context, blobID string, configuration storage.DolbyVisionConfiguration) error
}

// DolbyVisionBackfillStore is the store the background read works through.
type DolbyVisionBackfillStore interface {
	ListUnprobedDolbyVision(ctx context.Context, after string, limit int) ([]storage.DolbyVisionProbeTarget, error)
	SetInspectionDolbyVision(ctx context.Context, blobID string, configuration storage.DolbyVisionConfiguration) error
}

// DolbyVisionProbe reads the Dolby Vision configuration record of an open
// file: the file checked against its inspection, never a path that could
// be replaced between that check and the read.
type DolbyVisionProbe func(ctx context.Context, file *os.File) (storage.DolbyVisionConfiguration, error)

// ErrNoDolbyVisionRecord is a file read in full that carries no Dolby Vision
// configuration record: a final answer, unlike a read that failed.
var ErrNoDolbyVisionRecord = errors.New("no Dolby Vision configuration record")

// unreadableDolbyVisionError is a file FFprobe opened and could not decode:
// also final. A timeout or an I/O error is not one.
type unreadableDolbyVisionError struct{ err error }

func (err *unreadableDolbyVisionError) Error() string { return err.err.Error() }

func (err *unreadableDolbyVisionError) Unwrap() error { return err.err }

// finalDolbyVisionFailure reports whether a failed read will fail again the
// same way (no record, or a file that cannot be decoded).
func finalDolbyVisionFailure(err error) bool {
	var unreadable *unreadableDolbyVisionError
	return errors.Is(err, ErrNoDolbyVisionRecord) || errors.As(err, &unreadable)
}

const (
	// dolbyVisionProbeTimeout bounds one read; the record is in the container
	// header, so a healthy file answers in milliseconds.
	dolbyVisionProbeTimeout = 3 * time.Second
	// planTimeDolbyVisionBudget bounds everything a plan waits for: finding
	// the files and reading them.
	planTimeDolbyVisionBudget = 3 * time.Second
	// planTimeDolbyVisionProbes bounds the reads one plan may make.
	planTimeDolbyVisionProbes = 2
)

// SetDolbyVisionProbe lets the planner read the profile of a Dolby Vision
// rendition inspected before profiles were stored, when it decides whether
// the stream may be copied.
func (service *Service) SetDolbyVisionProbe(store DolbyVisionStore, probe DolbyVisionProbe) {
	service.dolbyVision = newDolbyVisionReads(store, probe)
}

// FFprobeDolbyVision reads the configuration record with FFprobe, from the
// open file passed to it as descriptor 3 (/dev/fd/3 names that open file on
// Linux and macOS, whatever its path names by then).
func FFprobeDolbyVision(ffprobe string) DolbyVisionProbe {
	return func(ctx context.Context, file *os.File) (storage.DolbyVisionConfiguration, error) {
		ctx, cancel := context.WithTimeout(ctx, dolbyVisionProbeTimeout)
		defer cancel()
		var stderr bytes.Buffer
		command := mediaexec.FFprobe(ctx, ffprobe, "-v", "error", "-select_streams", "v:0", "-show_entries",
			"stream=index:stream_side_data=side_data_type,dv_profile,dv_level,dv_bl_signal_compatibility_id",
			"-of", "json", "/dev/fd/3")
		command.ExtraFiles = []*os.File{file}
		command.Stderr = &stderr
		output, err := command.Output()
		if err != nil {
			err = fmt.Errorf("probe Dolby Vision configuration: %w", err)
			// FFprobe opened the file and could not decode it: final. A
			// timeout, or a disk that failed to answer, is worth a retry.
			if ctx.Err() == nil && strings.Contains(stderr.String(), "Invalid data found") {
				return storage.DolbyVisionConfiguration{}, &unreadableDolbyVisionError{err: err}
			}
			return storage.DolbyVisionConfiguration{}, err
		}
		return parseDolbyVisionProbe(output)
	}
}

func parseDolbyVisionProbe(output []byte) (storage.DolbyVisionConfiguration, error) {
	var document struct {
		Streams []struct {
			SideData []struct {
				Type          string `json:"side_data_type"`
				Profile       *int64 `json:"dv_profile"`
				Level         *int64 `json:"dv_level"`
				Compatibility *int64 `json:"dv_bl_signal_compatibility_id"`
			} `json:"side_data_list"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(output, &document); err != nil {
		return storage.DolbyVisionConfiguration{}, &unreadableDolbyVisionError{
			err: fmt.Errorf("decode Dolby Vision probe: %w", err)}
	}
	for _, stream := range document.Streams {
		for _, side := range stream.SideData {
			if !strings.Contains(strings.ToLower(side.Type), "dovi") || side.Profile == nil ||
				*side.Profile < 0 || *side.Profile > 20 {
				continue
			}
			configuration := storage.DolbyVisionConfiguration{Profile: *side.Profile, Level: -1, Compatibility: -1}
			if side.Level != nil {
				configuration.Level = *side.Level
			}
			if side.Compatibility != nil {
				configuration.Compatibility = *side.Compatibility
			}
			return configuration, nil
		}
	}
	return storage.DolbyVisionConfiguration{}, ErrNoDolbyVisionRecord
}

// readDolbyVisionProfiles reads, at plan time, the unknown profile of the
// Dolby Vision candidates that could win this plan: those whose best case
// (a profile this client plays) would rank above its best other candidate,
// so a playable Dolby Vision file is read before a lesser SDR one wins, and
// a winning SDR or known-profile choice never waits on a Dolby Vision one
// that would lose even at best. It reads unless the client plays every
// profile (then the profile changes nothing), at most
// planTimeDolbyVisionProbes files, and all of it (finding the files, reading
// them) within planTimeDolbyVisionBudget. Concurrent plans share one read per
// file, a read profile is remembered in-process and stored once in the
// background (dolbyVisionWriter), and a failed read leaves the profile
// unknown, so this play tone-maps and a later play reads again. It reports
// whether a profile was read.
func (service *Service) readDolbyVisionProfiles(ctx context.Context, sceneID string,
	graph *storage.CanonicalSceneGraph, request Request, blocks map[storage.DirectPlayFailureKey]blockedCopy,
	candidates []candidate) bool {
	if service.dolbyVision == nil || transcode.PlaysEveryDolbyVisionProfile(request.Capabilities.HDRFormats) {
		return false
	}
	// The best choice whose profile is already known (or that is not Dolby
	// Vision): an unknown one is read only when its best case (a profile
	// this client plays, so the stream may be copied) would beat it.
	// Unknown profiles come from the scene, not the candidates: one that
	// would need a conversion the client does not allow is no candidate yet,
	// though a playable profile would let it be copied.
	unknown := make(map[string]bool)
	for _, edition := range graph.Editions {
		for _, presentation := range edition.Presentations {
			for _, rendition := range presentation.Renditions {
				if rendition.Rendition.HDRFormat == "dolby_vision" &&
					rendition.Rendition.DolbyVisionProfile == storage.DolbyVisionUnprobed {
					unknown[rendition.Rendition.ID] = true
				}
			}
		}
	}
	var best int64
	haveBest := false
	for _, candidate := range candidates {
		if !unknown[candidate.rendition.ID] && (!haveBest || candidate.score > best) {
			best, haveBest = candidate.score, true
		}
	}
	if len(unknown) == 0 {
		return false
	}
	bestCase, _ := collectCandidates(withPlayableDolbyVision(*graph), request, blocks)
	sort.SliceStable(bestCase, func(left, right int) bool { return bestCase[left].score > bestCase[right].score })
	type target struct{ renditionID, blobID string }
	targets := make([]target, 0, planTimeDolbyVisionProbes)
	for _, candidate := range bestCase {
		rendition := candidate.rendition
		if haveBest && candidate.score <= best {
			break // even at best this and everything below lose
		}
		if unknown[rendition.ID] && len(targets) < planTimeDolbyVisionProbes &&
			!slices.ContainsFunc(targets, func(t target) bool { return t.renditionID == rendition.ID }) {
			targets = append(targets, target{rendition.ID, rendition.BlobID})
		}
	}
	if len(targets) == 0 {
		return false
	}
	deadline, cancel := context.WithTimeout(ctx, planTimeDolbyVisionBudget)
	defer cancel()
	read := make(map[string]storage.DolbyVisionConfiguration, len(targets))
	for _, target := range targets {
		configuration, err := service.dolbyVision.read(deadline, sceneID, target.renditionID, target.blobID)
		if err != nil {
			slog.Info("Dolby Vision profile unknown; tone-mapping this play", "rendition", target.renditionID,
				"error", err)
			continue
		}
		read[target.renditionID] = configuration
	}
	if len(read) == 0 {
		return false
	}
	for e := range graph.Editions {
		for p := range graph.Editions[e].Presentations {
			renditions := graph.Editions[e].Presentations[p].Renditions
			for r := range renditions {
				rendition := &renditions[r].Rendition
				configuration, ok := read[rendition.ID]
				if !ok || rendition.DolbyVisionProfile != storage.DolbyVisionUnprobed {
					continue
				}
				rendition.DolbyVisionProfile = configuration.Profile
				rendition.DolbyVisionLevel = configuration.Level
				rendition.DolbyVisionCompatibility = configuration.Compatibility
			}
		}
	}
	return true
}

// withPlayableDolbyVision copies a scene graph with every unknown Dolby
// Vision profile set to one a Dolby Vision client plays (8): the best case
// a read could reveal.
func withPlayableDolbyVision(graph storage.CanonicalSceneGraph) storage.CanonicalSceneGraph {
	graph.Editions = slices.Clone(graph.Editions)
	for e := range graph.Editions {
		edition := &graph.Editions[e]
		edition.Presentations = slices.Clone(edition.Presentations)
		for p := range edition.Presentations {
			presentation := &edition.Presentations[p]
			presentation.Renditions = slices.Clone(presentation.Renditions)
			for r := range presentation.Renditions {
				rendition := &presentation.Renditions[r].Rendition
				if rendition.HDRFormat == "dolby_vision" && rendition.DolbyVisionProfile == storage.DolbyVisionUnprobed {
					rendition.DolbyVisionProfile = 8
					rendition.DolbyVisionCompatibility = bestCaseCompatibility(rendition.Colour.Transfer)
				}
			}
		}
	}
	return graph
}

// bestCaseCompatibility is the base layer an unread profile 8 stream would carry, given its transfer.
func bestCaseCompatibility(transfer string) int64 {
	switch strings.ToLower(strings.TrimSpace(transfer)) {
	case "arib-std-b67":
		return 4
	case "smpte2084", "":
		return 1
	}
	return 2
}

// dolbyVisionReads shares plan-time reads: one read per file at a time
// across concurrent plans, read profiles remembered in-process, and each
// one stored once through a bounded writer.
type dolbyVisionReads struct {
	store  DolbyVisionStore
	probe  DolbyVisionProbe
	writes *dolbyVisionWriter

	mu      sync.Mutex
	known   map[string]storage.DolbyVisionConfiguration
	flights map[string]*dolbyVisionFlight
}

type dolbyVisionFlight struct {
	done          chan struct{}
	configuration storage.DolbyVisionConfiguration
	err           error
}

// dolbyVisionKnownLimit bounds the in-process profiles; past it they are
// forgotten (stored rows keep them).
const dolbyVisionKnownLimit = 4096

func newDolbyVisionReads(store DolbyVisionStore, probe DolbyVisionProbe) *dolbyVisionReads {
	return &dolbyVisionReads{store: store, probe: probe, writes: newDolbyVisionWriter(store),
		known: make(map[string]storage.DolbyVisionConfiguration), flights: make(map[string]*dolbyVisionFlight)}
}

// read returns a rendition's profile: remembered, or read once for every
// plan asking at the same time (each waits at most until its own ctx ends).
func (reads *dolbyVisionReads) read(ctx context.Context, sceneID, renditionID,
	blobID string) (storage.DolbyVisionConfiguration, error) {
	reads.mu.Lock()
	if configuration, ok := reads.known[blobID]; ok {
		reads.mu.Unlock()
		return configuration, nil
	}
	flight, following := reads.flights[blobID]
	if !following {
		flight = &dolbyVisionFlight{done: make(chan struct{})}
		reads.flights[blobID] = flight
	}
	reads.mu.Unlock()
	if !following {
		flight.configuration, flight.err = reads.readFile(ctx, sceneID, renditionID, blobID)
		reads.mu.Lock()
		delete(reads.flights, blobID)
		if flight.err == nil {
			if len(reads.known) >= dolbyVisionKnownLimit {
				clear(reads.known)
			}
			reads.known[blobID] = flight.configuration
		}
		reads.mu.Unlock()
		close(flight.done)
		if flight.err == nil {
			reads.writes.enqueue(blobID, flight.configuration)
		}
	}
	select {
	case <-flight.done:
		return flight.configuration, flight.err
	case <-ctx.Done():
		return storage.DolbyVisionConfiguration{}, ctx.Err()
	}
}

func (reads *dolbyVisionReads) readFile(ctx context.Context, sceneID, renditionID,
	blobID string) (storage.DolbyVisionConfiguration, error) {
	original, err := reads.store.ResolveRenditionOriginal(ctx, sceneID, renditionID)
	if err != nil {
		return storage.DolbyVisionConfiguration{}, err
	}
	// The rendition may have been replaced since the plan read it; a
	// profile read from another blob must never be kept under this one.
	if original.BlobID != blobID {
		return storage.DolbyVisionConfiguration{}, fmt.Errorf("rendition %s now names blob %s, not %s",
			renditionID, original.BlobID, blobID)
	}
	file, err := openInspectedWithin(ctx, storage.PlaybackLocation{SourceRoot: original.SourceRoot,
		RelativePath: original.RelativePath}, original.SizeBytes, original.ModifiedAt)
	if err != nil {
		return storage.DolbyVisionConfiguration{}, err
	}
	defer file.Close()
	return reads.probe(ctx, file)
}

// dolbyVisionWriter stores read profiles in the background: one write at a
// time, a bounded queue that coalesces writes for the same blob, never the
// same profile for a blob twice, and drops (the backfill reads the file
// later) when full. Plans never wait for it.
type dolbyVisionWriter struct {
	store DolbyVisionStore

	mu      sync.Mutex
	pending map[string]storage.DolbyVisionConfiguration
	written map[string]storage.DolbyVisionConfiguration
	order   []string
	running bool
	// active counts writes in progress (a test reads it).
	active, most int
}

// dolbyVisionWriteQueue bounds the writes waiting to be stored.
const dolbyVisionWriteQueue = 64

func newDolbyVisionWriter(store DolbyVisionStore) *dolbyVisionWriter {
	return &dolbyVisionWriter{store: store, pending: make(map[string]storage.DolbyVisionConfiguration),
		written: make(map[string]storage.DolbyVisionConfiguration)}
}

func (writer *dolbyVisionWriter) enqueue(blobID string, configuration storage.DolbyVisionConfiguration) {
	writer.mu.Lock()
	defer writer.mu.Unlock()
	if done, ok := writer.written[blobID]; ok && done == configuration {
		return
	}
	if _, queued := writer.pending[blobID]; queued {
		writer.pending[blobID] = configuration
		return
	}
	if len(writer.pending) >= dolbyVisionWriteQueue {
		slog.Warn("Dolby Vision profile write queue full; the backfill will store it", "blob", blobID)
		return
	}
	writer.pending[blobID] = configuration
	writer.order = append(writer.order, blobID)
	if !writer.running {
		writer.running = true
		go writer.drain()
	}
}

func (writer *dolbyVisionWriter) drain() {
	for {
		writer.mu.Lock()
		if len(writer.order) == 0 {
			writer.running = false
			writer.mu.Unlock()
			return
		}
		blobID := writer.order[0]
		writer.order = writer.order[1:]
		configuration := writer.pending[blobID]
		delete(writer.pending, blobID)
		if len(writer.written) >= dolbyVisionKnownLimit {
			clear(writer.written)
		}
		writer.written[blobID] = configuration
		writer.active++
		writer.most = max(writer.most, writer.active)
		writer.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := writer.store.SetInspectionDolbyVision(ctx, blobID, configuration); err != nil {
			slog.Warn("store Dolby Vision profile", "blob", blobID, "error", err)
		}
		cancel()
		writer.mu.Lock()
		writer.active--
		writer.mu.Unlock()
	}
}

// resolveSlots bounds the source-path resolutions (symlinks, a stat) in
// flight: one a sleeping disk never answers keeps its slot, so abandoned
// resolutions never pile up past it.
var resolveSlots = make(chan struct{}, 2)

// resolveSourcePath resolves a source path; tests replace it.
var resolveSourcePath = securePlaybackInput

// errSourceChanged is a source file that is no longer the one its blob was
// inspected as (replaced, or rewritten since).
var errSourceChanged = errors.New("source file changed since it was inspected")

// openInspectedWithin resolves a source path and opens it once, within ctx
// (a sleeping disk must not hold the plan past its deadline; at most
// len(resolveSlots) resolutions are ever outstanding), and checks that the
// open file is the one its blob was inspected as: its size, and its
// modification time within 2 s. Whatever replaces the path afterwards, the
// open file is what is read.
func openInspectedWithin(ctx context.Context, location storage.PlaybackLocation, size int64,
	modified time.Time) (*os.File, error) {
	select {
	case resolveSlots <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	type opened struct {
		file *os.File
		err  error
	}
	done := make(chan opened, 1)
	go func() {
		defer func() { <-resolveSlots }()
		path, err := resolveSourcePath(location)
		if err != nil {
			done <- opened{nil, err}
			return
		}
		file, err := os.Open(path)
		done <- opened{file, err}
	}()
	var result opened
	select {
	case result = <-done:
	case <-ctx.Done():
		// Close the file whenever the abandoned open finishes.
		go func() {
			if late := <-done; late.file != nil {
				_ = late.file.Close()
			}
		}()
		return nil, ctx.Err()
	}
	if result.err != nil {
		return nil, result.err
	}
	info, err := result.file.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = errors.New("source is not a regular file")
	}
	if err == nil && ((size > 0 && info.Size() != size) ||
		(!modified.IsZero() && info.ModTime().Sub(modified).Abs() > 2*time.Second)) {
		err = errSourceChanged
	}
	if err != nil {
		_ = result.file.Close()
		return nil, err
	}
	return result.file, nil
}

// DolbyVisionBackfillGate admits one background read: it waits for the
// resource admission (memory, I/O or CPU pressure defers it like any
// background job) and then takes a backfill permit, which honors an
// administrator's pause. It returns the permit's release.
func DolbyVisionBackfillGate(admitted func(context.Context) bool,
	permit func(context.Context) (func(), error)) func(context.Context) (func(), error) {
	return func(ctx context.Context) (func(), error) {
		if admitted != nil && !admitted(ctx) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return nil, errors.New("background work not admitted")
		}
		return permit(ctx)
	}
}

// DolbyVisionBackfill reads, at background priority, the profile of every
// Dolby Vision file inspected before profiles were stored.
type DolbyVisionBackfill struct {
	store DolbyVisionBackfillStore
	probe DolbyVisionProbe
	wait  func(context.Context) (func(), error)
	now   func() time.Time

	mu    sync.Mutex
	retry map[string]dolbyVisionRetry
}

// dolbyVisionRetry backs off a file whose read failed for a reason that may
// pass (a timeout, a sleeping disk).
type dolbyVisionRetry struct {
	attempts int
	next     time.Time
}

const (
	dolbyVisionRetryFirst = 30 * time.Minute
	dolbyVisionRetryMost  = 24 * time.Hour
)

// NewDolbyVisionBackfill reads through store with probe; wait admits each
// read (DolbyVisionBackfillGate) and returns its release.
func NewDolbyVisionBackfill(store DolbyVisionBackfillStore, probe DolbyVisionProbe,
	wait func(context.Context) (func(), error)) *DolbyVisionBackfill {
	return &DolbyVisionBackfill{store: store, probe: probe, wait: wait, now: time.Now,
		retry: make(map[string]dolbyVisionRetry)}
}

// Run reads every unprobed file once, in blob order. A read profile is
// stored; a file that has no record or cannot be decoded is marked so it is
// not read again (its profile stays unknown); a read that timed out or hit
// an I/O error leaves the file unprobed and backs it off (30 minutes,
// doubling to a day), so one bad file never spins. It returns how many files
// it settled.
func (backfill *DolbyVisionBackfill) Run(ctx context.Context) (int, error) {
	settled, after := 0, ""
	for {
		targets, err := backfill.store.ListUnprobedDolbyVision(ctx, after, 50)
		if err != nil || len(targets) == 0 {
			return settled, err
		}
		for _, target := range targets {
			after = target.BlobID
			if !backfill.due(target.BlobID) {
				continue
			}
			release, err := backfill.wait(ctx)
			if err != nil {
				return settled, err
			}
			configuration, probeErr := readDolbyVisionTarget(ctx, backfill.probe, target)
			release()
			if ctx.Err() != nil {
				return settled, ctx.Err()
			}
			switch {
			case probeErr == nil:
			case finalDolbyVisionFailure(probeErr):
				configuration = storage.DolbyVisionConfiguration{Profile: storage.DolbyVisionProbeFailed}
			default:
				backfill.backOff(target.BlobID, probeErr)
				continue
			}
			if err := backfill.store.SetInspectionDolbyVision(ctx, target.BlobID, configuration); err != nil {
				return settled, err
			}
			backfill.settle(target.BlobID)
			settled++
		}
	}
}

func (backfill *DolbyVisionBackfill) due(blobID string) bool {
	backfill.mu.Lock()
	defer backfill.mu.Unlock()
	retry, ok := backfill.retry[blobID]
	return !ok || !backfill.now().Before(retry.next)
}

func (backfill *DolbyVisionBackfill) backOff(blobID string, err error) {
	backfill.mu.Lock()
	defer backfill.mu.Unlock()
	retry := backfill.retry[blobID]
	retry.attempts++
	wait := dolbyVisionRetryFirst << min(retry.attempts-1, 6)
	retry.next = backfill.now().Add(min(wait, dolbyVisionRetryMost))
	backfill.retry[blobID] = retry
	slog.Info("Dolby Vision profile read failed; retrying later", "blob", blobID, "attempts", retry.attempts,
		"error", err)
}

func (backfill *DolbyVisionBackfill) settle(blobID string) {
	backfill.mu.Lock()
	defer backfill.mu.Unlock()
	delete(backfill.retry, blobID)
}

func readDolbyVisionTarget(ctx context.Context, probe DolbyVisionProbe,
	target storage.DolbyVisionProbeTarget) (storage.DolbyVisionConfiguration, error) {
	file, err := openInspectedWithin(ctx, storage.PlaybackLocation{SourceRoot: target.SourceRoot,
		RelativePath: target.RelativePath}, target.SizeBytes, target.ModifiedAt)
	if err != nil {
		return storage.DolbyVisionConfiguration{}, err
	}
	defer file.Close()
	return probe(ctx, file)
}
