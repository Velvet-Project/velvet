package generatedassets

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func captureScan(t *testing.T, fixture proofFixture, s *ScanSnapshots) *scanCopy {
	t.Helper()
	src, err := os.Open(fixture.path)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	info, err := src.Stat()
	if err != nil {
		t.Fatal(err)
	}
	w, finish := s.Begin(info)
	if w == nil {
		t.Fatal("snapshot refused")
	}
	if _, err = io.Copy(w, src); err != nil {
		t.Fatal(err)
	}
	finish(fixture.digest)
	return w.(*scanCopy)
}

func TestScanSnapshotReusesProvenBytes(t *testing.T) {
	for _, mode := range []string{"success", "recover", "damaged", "changed", "corrupt", "probe"} {
		t.Run(mode, func(t *testing.T) {
			f := newProofFixture(t)
			s := NewScanSnapshots(f.persistent, f.location.Size, nil)
			defer s.Close()
			c := captureScan(t, f, s)
			if mode == "corrupt" {
				if err := os.WriteFile(c.file.Name(), []byte(strings.Repeat("X", int(f.location.Size))), 0600); err != nil {
					t.Fatal(err)
				}
			}
			// An unverified mount cannot corroborate damage in this test.
			opener := &flakyOpener{}
			useSourceOpener(t, opener.open)
			var inputs []string
			generator := recordingGenerator{inputs: &inputs, payload: fingerprintPayload(t), fail: func(in string) error {
				if mode == "damaged" || mode == "recover" && len(inputs) == 1 {
					return errMediaDamaged
				}
				if mode == "changed" {
					return os.WriteFile(f.path, []byte("replaced"), 0600)
				}
				return nil
			}}
			repo := &generatedAssetRepositoryStub{work: storage.GeneratedAssetWork{
				Asset: storage.GeneratedAsset{ID: "fingerprint-asset", BlobID: "blob-1", Type: "perceptual_fingerprint",
					GeneratorVersion: perceptualFingerprintVersion, Parameters: []byte(`{"durationMS":60000,"intervalMs":10000}`)},
				Locations: []storage.InspectionLocation{f.location}, StorageKey: "fingerprint-asset.json", SourceSHA256: f.digest,
			}}
			config := Config{ScanSnapshots: s, PersistentRoot: f.persistent, RuntimeRoot: t.TempDir()}
			if mode == "probe" {
				config.FFprobePath = pathRejectingProbe(t, f.path)
			}
			service := NewWithGenerator(repo, config, generator)
			_, err := service.Run(t.Context(), "fingerprint-asset", "job-1")
			if mode == "damaged" {
				if repo.failedAssetCode != "media_damaged" {
					t.Fatalf("damage lost: %q %v", repo.failedAssetCode, err)
				}
			} else if mode == "changed" {
				if repo.failedAssetCode == "" {
					t.Fatal("published after original changed")
				}
			} else if err != nil || repo.failedAssetCode != "" {
				t.Fatalf("%v %s", err, repo.failedAssetCode)
			}
			want := 1
			if mode == "damaged" || mode == "recover" {
				want = 2
			}
			if len(inputs) != want || opener.opens.Load() != 0 {
				t.Fatalf("inputs %v, proof reads %d", inputs, opener.opens.Load())
			}
			for _, input := range inputs {
				if mode == "corrupt" && input != f.path || mode != "corrupt" && input != c.file.Name() {
					t.Fatalf("wrong input %s", input)
				}
			}
			if s.reserved != 0 || len(f.staged(t)) != 0 {
				t.Fatal("leaked snapshot")
			}
		})
	}
}

func TestScanSnapshotBoundaries(t *testing.T) {
	f := newProofFixture(t)
	info, err := os.Stat(f.path)
	if err != nil {
		t.Fatal(err)
	}
	busy := true
	s := NewScanSnapshots(f.persistent, info.Size(), func() bool { return busy })
	defer s.Close()
	checkRefusal := func() {
		t.Helper()
		if w, _ := s.Begin(info); w != nil {
			t.Fatal("unexpected admission")
		}
	}
	checkRefusal()
	busy = false
	free := stagingFreeSpace
	stagingFreeSpace = func(string) (uint64, uint64, error) { return 1 << 30, 64 << 30, nil }
	t.Cleanup(func() { stagingFreeSpace = free })
	checkRefusal()
	stagingFreeSpace = free
	for _, mode := range []string{"partial", "cancel", "failed", "growth"} {
		w, finish := s.Begin(info)
		if w == nil {
			t.Fatalf("%s refused", mode)
		}
		checkRefusal()
		size := int(info.Size())
		digest := f.digest
		switch mode {
		case "partial":
			size--
		case "cancel":
			digest = ""
		case "failed":
			_ = w.(*scanCopy).file.Close()
		case "growth":
			size++
		}
		if n, err := w.Write(make([]byte, size)); err != nil || n != size {
			t.Fatalf("hash saw cache failure: %d %v", n, err)
		}
		finish(digest)
		if s.count != 0 || s.reserved != 0 || len(f.staged(t)) != 0 {
			t.Fatalf("%s leaked", mode)
		}
	}
	c := captureScan(t, f, s)
	checkRefusal()
	if s.take(t.Context(), f.location, f.path, "not-the-digest") != nil {
		t.Fatal("wrong digest matched")
	}
	c.timer.Stop()
	s.expire(f.digest, c)
	if len(f.staged(t)) != 0 {
		t.Fatal("idle copy stayed")
	}
	checkRefusal()
	s.retryAt = time.Now()
	captureScan(t, f, s)
	s.expire(f.digest, c) // delayed callback for the prior copy
	lease := s.take(t.Context(), f.location, f.path, f.digest)
	if lease == nil {
		t.Fatal("no lease")
	}
	checkRefusal()
	_ = s.Close()
	if _, err := os.Stat(lease.input); err != nil {
		t.Fatal("closed leased file")
	}
	lease.cleanup()
	checkRefusal()
	if len(f.staged(t)) != 0 || s.count != 0 {
		t.Fatal("cleanup failed")
	}
}

func TestScanSnapshotRejectsChangedSource(t *testing.T) {
	f := newProofFixture(t)
	s := NewScanSnapshots(f.persistent, 2<<20, nil)
	defer s.Close()
	captureScan(t, f, s)
	if err := os.Chtimes(f.path, time.Now(), f.location.ModifiedAt.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if s.take(t.Context(), f.location, f.path, f.digest) != nil || s.count != 0 {
		t.Fatal("reused a changed file")
	}
}

func TestScanSnapshotConcurrentOwnership(t *testing.T) {
	f := newProofFixture(t)
	s := NewScanSnapshots(f.persistent, 8<<20, nil)
	c := captureScan(t, f, s)
	w, finish := s.Begin(c.source)
	if w == nil {
		t.Fatal("second reservation denied")
	}
	if w, _ := s.Begin(c.source); w != nil {
		t.Fatal("third reservation admitted")
	}
	var group sync.WaitGroup
	for range 8 {
		group.Go(func() {
			if lease := s.take(context.Background(), f.location, f.path, f.digest); lease != nil {
				if _, err := os.Stat(lease.input); errors.Is(err, os.ErrNotExist) {
					t.Error("leased file deleted")
				}
				lease.cleanup()
			}
		})
	}
	group.Go(func() { s.expire(f.digest, c) })
	group.Go(func() { _ = s.Close() })
	group.Wait()
	finish("")
	if len(f.staged(t)) != 0 || s.count != 0 || s.reserved != 0 {
		t.Fatal("concurrent cleanup leaked")
	}
}

// Reach a periodic check without allocating an entire VR source in a test.
func TestScanSnapshotYieldsToPlaybackAndLowDisk(t *testing.T) {
	for _, playback := range []bool{true, false} {
		f := newProofFixture(t)
		const interval = 64 << 20
		if err := os.Truncate(f.path, interval); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(f.path)
		if err != nil {
			t.Fatal(err)
		}
		busy := false
		s := NewScanSnapshots(f.persistent, interval, func() bool { return busy })
		w, done := s.Begin(info)
		if w == nil {
			t.Fatal("no capture")
		}
		c := w.(*scanCopy)
		c.written = interval - 1
		free := stagingFreeSpace
		busy = playback
		if !busy {
			stagingFreeSpace = func(string) (uint64, uint64, error) { return 0, 64 << 30, nil }
		}
		n, err := c.Write([]byte{1})
		stagingFreeSpace = free
		done(f.digest)
		if n != 1 || err != nil || s.count != 0 || len(f.staged(t)) != 0 {
			t.Fatalf("optional write did not yield, playback=%t", playback)
		}
		_ = s.Close()
	}
}

func TestScanSnapshotBackoffAllowsOneTrialUntilProvenReuse(t *testing.T) {
	f := newProofFixture(t)
	s := NewScanSnapshots(f.persistent, 3*f.location.Size, nil)
	defer s.Close()
	for _, want := range []time.Duration{15 * time.Minute, 30 * time.Minute, time.Hour, time.Hour} {
		c := captureScan(t, f, s)
		if s.backoff > 0 {
			if w, _ := s.Begin(c.source); w != nil {
				t.Fatal("second trial admitted")
			}
		}
		c.timer.Stop()
		s.expire(f.digest, c)
		if s.backoff != want || s.count != 0 || s.reserved != 0 {
			t.Fatalf("backoff %v, want %v; count %d", s.backoff, want, s.count)
		}
		if w, _ := s.Begin(c.source); w != nil {
			t.Fatal("copy during cooldown")
		}
		s.retryAt = time.Now()
	}
	c := captureScan(t, f, s)
	lease := s.take(t.Context(), f.location, f.path, f.digest)
	if lease == nil {
		t.Fatal("trial was not claimed")
	}
	defer lease.cleanup()
	w, done := s.Begin(c.source)
	if w == nil {
		t.Fatal("successful reuse did not restore normal capacity")
	}
	done("")
}
