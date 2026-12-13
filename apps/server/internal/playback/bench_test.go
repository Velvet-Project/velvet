package playback

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/generatedassets"
	"github.com/Velvet-Project/velvet-server/internal/scanner"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

type benchmarkDeliveryStarter struct{}

func (benchmarkDeliveryStarter) Start(context.Context, string) error { return nil }

type benchmarkCapabilities struct{}

func (benchmarkCapabilities) GeneratedAssetCapabilities(context.Context) ([]generatedassets.Capability, error) {
	return nil, nil
}

// BenchmarkPlaybackSessionCreation measures the session-creation decision
// path without FFmpeg: canonical graph load, capability negotiation across a
// flat and a VR presentation, candidate scoring, and the opaque session record
// write. Delivery start is a no-op.
func BenchmarkPlaybackSessionCreation(b *testing.B) {
	benchmarkPlaybackSessionCreation(b, false)
}

// Compare session latency with a second library hashing on the same database.
// Run with -benchtime=40x to keep the sample inside the scan window.
func BenchmarkPlaybackStartupDuringScan(b *testing.B) {
	benchmarkPlaybackSessionCreation(b, true)
}

func benchmarkPlaybackSessionCreation(b *testing.B, duringScan bool) {
	ctx := context.Background()
	database, sceneID := seedPlaybackBenchmarkScene(b)
	service := New(database, benchmarkCapabilities{})
	service.SetDelivery(benchmarkDeliveryStarter{})
	request := Request{OwnerSubjectDigest: storage.SubjectDigest("bench-user"), ClientXRMode: "theater",
		Capabilities: ClientCapabilities{Containers: []string{"mp4", "mov", "hls"}, VideoCodecs: []string{"h264", "hevc"},
			AudioCodecs: []string{"aac", "opus"}, SubtitleFormats: []string{"webvtt"}, MaxWidth: 3840, MaxHeight: 2160,
			MaxBitrate: 40_000_000, AllowRemux: true, AllowTranscode: true,
			DevicePresentationClass: DevicePresentationTheaterOnly}}
	plan, err := service.Resolve(ctx, sceneID, request)
	if err != nil || plan.SessionID == "" {
		b.Fatalf("warm playback plan = %#v, %v", plan, err)
	}
	if duringScan {
		scan := startBenchmarkScan(b, database)
		defer func() {
			b.StopTimer()
			if !scan.Hashing() {
				b.Fatal("scan finished before playback sample ended; use a shorter -benchtime")
			}
		}()
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, err := service.Resolve(ctx, sceneID, request); err != nil {
			b.Fatal(err)
		}
	}
}

func startBenchmarkScan(b *testing.B, database *storage.Database) *scanner.Service {
	ctx := context.Background()
	root := b.TempDir()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Concurrent scan"})
	if err != nil {
		b.Fatal(err)
	}
	_, err = database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID, Name: "Scan", Kind: storage.LibrarySourceKindFilesystem, Locator: root, Enabled: true})
	if err != nil {
		b.Fatal(err)
	}
	// Distinct sparse files exercise the hasher without reserving gigabytes on disk.
	for i := range 16 {
		path := filepath.Join(root, fmt.Sprintf("scan-%02d.mp4", i))
		if err := os.WriteFile(path, []byte{byte(i)}, 0600); err != nil {
			b.Fatal(err)
		}
		if err := os.Truncate(path, 128<<20); err != nil {
			b.Fatal(err)
		}
	}
	monitor := NewStreamingMonitor(DefaultStreamingWindow)
	b.Cleanup(monitor.Begin())
	scan := scanner.NewWithOptions(database, scanner.Options{Streaming: monitor.Streaming})
	started := make(chan struct{})
	var once sync.Once
	scanner.HoldFileHashForTest(b, func(context.Context, string) { once.Do(func() { close(started) }) })
	b.Cleanup(func() {
		if err := scan.Suspend(); err != nil {
			b.Error(err)
		}
	})
	if _, _, err := scan.Start(ctx, library.ID); err != nil {
		b.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		b.Fatal("scan never started hashing")
	}
	return scan
}

func seedPlaybackBenchmarkScene(b *testing.B) (*storage.Database, string) {
	b.Helper()
	ctx := context.Background()
	root := b.TempDir()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(b)})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Playback benchmark"})
	if err != nil {
		b.Fatal(err)
	}
	mediaRoot := filepath.Join(root, "media")
	if err := os.MkdirAll(mediaRoot, 0o750); err != nil {
		b.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Local", Kind: storage.LibrarySourceKindFilesystem, Locator: mediaRoot, Enabled: true})
	if err != nil {
		b.Fatal(err)
	}
	observed := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	files := []storage.ObservedFile{}
	for index, name := range []string{"flat-4k.mp4", "flat-1080.mp4", "vr.mkv"} {
		files = append(files, storage.ObservedFile{LibraryID: library.ID, SourceID: source.ID, RelativePath: name,
			SHA256: strings.Repeat(string(rune('a'+index)), 64), Size: int64(index + 1), ModifiedAt: observed,
			ObservedAt: observed, SkipInspection: true})
	}
	if err := database.CommitObservedFiles(ctx, files); err != nil {
		b.Fatal(err)
	}
	locations, err := database.ListFileLocations(ctx, library.ID)
	if err != nil {
		b.Fatal(err)
	}
	blobs := map[string]string{}
	for _, location := range locations {
		blobs[location.RelativePath] = location.BlobID
	}
	graph, err := database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{
		LibraryID: library.ID, Title: "Playback benchmark scene",
		Editions: []storage.CreateEditionParams{{Name: "Original", Presentations: []storage.CreatePresentationParams{
			{Kind: "flat", Projection: "rectilinear", StereoLayout: "mono", EyeOrder: "not_applicable", FlatViewMode: "native",
				Renditions: []storage.CreateRenditionParams{
					{BlobID: blobs["flat-4k.mp4"], Label: "4K", Container: "mp4", VideoCodec: "h264", AudioCodec: "aac",
						Width: 3840, Height: 2160, Bitrate: 18_000_000, DurationMS: 1_800_000},
					{BlobID: blobs["flat-1080.mp4"], Label: "1080p", Container: "mp4", VideoCodec: "h264", AudioCodec: "aac",
						Width: 1920, Height: 1080, Bitrate: 8_000_000, DurationMS: 1_800_000},
				}},
			{Kind: "vr180", Projection: "equirectangular_180", StereoLayout: "side_by_side", EyeOrder: "left_first",
				FlatViewMode: "viewport", HorizontalFOV: 180, VerticalFOV: 180,
				Renditions: []storage.CreateRenditionParams{{BlobID: blobs["vr.mkv"], Label: "VR", Container: "mkv",
					VideoCodec: "hevc", AudioCodec: "aac", Width: 3840, Height: 3840, Bitrate: 24_000_000, DurationMS: 1_800_000}}},
		}}},
	})
	if err != nil {
		b.Fatal(err)
	}
	return database, graph.Scene.ID
}
