package scanner

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/sourceroot"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type titleStore interface {
	ListProvisionalTitles(context.Context, string, []string, storage.ProvisionalTitleQuery) ([]storage.ProvisionalTitle, error)
	ProvisionalTitle(context.Context, string, string) (storage.ProvisionalTitle, error)
}

// Only active scans accept priorities. Never start a path scan or a second
// hashing pool on behalf of a viewer.
type titlePriority struct {
	mu      sync.Mutex
	sources map[string]storage.LibrarySource
	scanIDs []string
	resumed bool
	pending []storage.ProvisionalTitle
	// A promoted file still has a turn in the ordinary queue. Consume it once.
	promoted map[string]bool
	active   map[string]bool // present while reading or committing, true when a viewer is waiting
	failed   map[string]bool
	wake     chan struct{}
}

func (p *titlePriority) init(id string, sources []storage.LibrarySource) {
	p.sources = map[string]storage.LibrarySource{}
	for _, src := range sources {
		p.sources[src.ID] = src
	}
	p.scanIDs = []string{id}
	p.promoted = map[string]bool{}
	p.active = map[string]bool{}
	p.failed = map[string]bool{}
	p.wake = make(chan struct{}, 1)
}

func (p *titlePriority) readerCount(workers int, isCeph func(string) bool) int {
	if workers <= maxCephHashReaders || len(p.sources) == 0 {
		return workers
	}
	for _, source := range p.sources {
		if !isCeph(source.Locator) {
			return workers
		}
	}
	return maxCephHashReaders
}

func (p *titlePriority) resume(ids []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.scanIDs = slices.Clone(ids)
	p.resumed = true
}

func (s *Service) currentPriority(ctx context.Context, lib string) (*titlePriority, error) {
	job, err := s.repository.GetActiveScanJob(ctx, lib)
	if err != nil {
		return nil, err
	}
	r := s.running(job.ID)
	if r == nil || job.Status != storage.ScanJobRunning || (job.Phase != storage.ScanPhaseDiscovering && job.Phase != storage.ScanPhaseVerifying) {
		return nil, storage.ErrScanJobNotFound
	}
	return &r.priority, nil
}

func (s *Service) ListProvisionalTitles(ctx context.Context, lib string, q storage.ProvisionalTitleQuery) ([]storage.ProvisionalTitle, error) {
	p, err := s.currentPriority(ctx, lib)
	if errors.Is(err, storage.ErrScanJobNotFound) {
		return []storage.ProvisionalTitle{}, nil
	}
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	ids := p.scanIDs
	p.mu.Unlock()
	store, ok := s.repository.(titleStore)
	if !ok {
		return nil, storage.ErrScanJobNotFound
	}
	q.After, _, _ = strings.Cut(q.After, ".")
	return store.ListProvisionalTitles(ctx, lib, ids, q)
}

func (s *Service) ProvisionalPlayback(ctx context.Context, lib, id string, play bool) (storage.ProvisionalTitle, error) {
	store, ok := s.repository.(titleStore)
	if !ok {
		return storage.ProvisionalTitle{}, storage.ErrScanJobNotFound
	}
	title, err := store.ProvisionalTitle(ctx, lib, id)
	if err != nil || title.Status != "queued" {
		return title, err
	}
	p, err := s.currentPriority(ctx, lib)
	if err != nil {
		return title, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.sources[title.SourceID]; !ok || !slices.Contains(p.scanIDs, title.ScanID) {
		return title, storage.ErrScanJobNotFound
	}
	key := locationKey(title.SourceID, title.RelativePath)
	_, active := p.active[key]
	switch {
	case p.failed[key]:
		title.Status = "unavailable"
	case active || p.promoted[key]:
		if play && active {
			p.active[key] = true
		}
		title.Status = "verifying"
	case play:
		for _, item := range p.pending {
			if item.ID == id {
				return title, nil
			}
		}
		if len(p.pending) >= 16 || len(p.promoted) >= 128 {
			title.Status = "busy"
			return title, nil
		}
		p.pending = append(p.pending, title)
		select {
		case p.wake <- struct{}{}:
		default:
		}
	}
	return title, nil
}

// next runs after hash admission. Even workers already waiting for a slot
// check viewer requests before starting an ordinary read.
func (p *titlePriority) next(normal *scanTask) (storage.ProvisionalTitle, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var key string
	if normal != nil {
		key = locationKey(normal.source.ID, normal.relativePath)
		if p.promoted[key] {
			delete(p.promoted, key)
			return storage.ProvisionalTitle{}, false
		}
	}
	for len(p.pending) > 0 {
		title := p.pending[0]
		p.pending = p.pending[1:]
		k := locationKey(title.SourceID, title.RelativePath)
		if _, active := p.active[k]; active || p.failed[k] || p.promoted[k] {
			continue
		}
		if key == k {
			p.active[key] = true
			return storage.ProvisionalTitle{}, true
		}
		p.active[k] = true
		p.promoted[k] = true
		return title, true
	}
	if normal == nil {
		return storage.ProvisionalTitle{}, false
	}
	p.active[key] = false
	return storage.ProvisionalTitle{}, true
}

// A Play request may have arrived after this hash started. Don't hold its
// result until a batch fills or the five-second checkpoint fires.
func (p *titlePriority) flushImmediately(key string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.active[key]
}

// Keep the current file moving when a provisional Play needs it or the
// next free verification slot. The startup pause still applies.
func (p *titlePriority) waitingForHash(key string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.active[key] || len(p.pending) > 0
}

func (p *titlePriority) finish(key string, failed bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.active, key)
	if failed && len(p.failed) < 1024 {
		p.failed[key] = true
	}
}

func (p *titlePriority) task(t storage.ProvisionalTitle) (scanTask, error) {
	src := p.sources[t.SourceID]
	path, err := sourceroot.Path(src.Locator, t.RelativePath)
	if err != nil {
		return scanTask{}, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return scanTask{}, err
	}
	if !info.Mode().IsRegular() || info.Size() != t.SizeBytes || info.ModTime().UTC().Format(time.RFC3339Nano) != t.ModifiedAt {
		return scanTask{}, errors.New("media changed before verification")
	}
	p.mu.Lock()
	resumed := p.resumed
	p.mu.Unlock()
	return scanTask{source: src, relativePath: t.RelativePath, fullPath: path, info: info, alreadyObserved: !resumed, hydrated: true}, nil
}

func (p *titlePriority) consumePromoted(task scanTask) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	key := locationKey(task.source.ID, task.relativePath)
	promoted := p.promoted[key]
	delete(p.promoted, key)
	return promoted
}

func (p *titlePriority) abandon(title storage.ProvisionalTitle) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	key := locationKey(title.SourceID, title.RelativePath)
	consumed := !p.promoted[key]
	delete(p.promoted, key)
	delete(p.active, key)
	return consumed
}

// Keep the correct destination reachable even during the first import, when
// the canonical catalog is still empty. No additional database poll is needed.
func (s *Service) ScanningVideoKinds(libraryID string) (scenes, films bool) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	for _, run := range s.active {
		if run.libraryID != libraryID {
			continue
		}
		for _, src := range run.priority.sources {
			switch src.ContentType {
			case "film":
				films = true
			case "gallery":
			default:
				scenes = true
			}
		}
	}
	return
}
