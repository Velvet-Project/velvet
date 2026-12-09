package playback

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestJoiningBlockedPublisherDoesNotBlockUnrelatedAdmission(t *testing.T) {
	repository := &progressiveRepository{}
	service, err := NewDeliveryService(repository, DeliveryConfig{FFmpegPath: "ffmpeg",
		PersistentRoot: t.TempDir(), RuntimeRoot: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	flight := &packageFlight{clients: map[string]*packageClient{}, cancel: func() {}}
	canceled := make(chan struct{})
	service.mu.Lock()
	service.flights["joining"] = flight
	service.active["unrelated"] = func() { close(canceled) }
	service.mu.Unlock()
	// Hold the same lock a slow snapshot probe or storage publication holds.
	flight.mu.Lock()
	joined := make(chan error, 1)
	go func() {
		joined <- service.followPackage(ctx, storage.PlaybackSessionWork{Session: storage.PlaybackSession{ID: "joining"}})
	}()
	defer func() {
		cancel()
		flight.mu.Unlock()
		<-joined
		_ = service.Close()
	}()
	// Allow the join to reach the deliberately blocked publisher.
	time.Sleep(50 * time.Millisecond)
	admitted := make(chan error, 1)
	go func() {
		service.Cancel("unrelated")
		admitted <- service.Start(context.Background(), "unrelated")
	}()
	select {
	case err := <-admitted:
		if err != nil {
			t.Fatal(err)
		}
		select {
		case <-canceled:
		default:
			t.Fatal("unrelated cancellation was not delivered")
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("joining a blocked publisher monopolized global admission/cancellation")
	}
}

func joinFlightService(t *testing.T) *DeliveryService {
	t.Helper()
	service, err := NewDeliveryService(&progressiveRepository{}, DeliveryConfig{FFmpegPath: "ffmpeg",
		PersistentRoot: t.TempDir(), RuntimeRoot: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Close() })
	return service
}

func injectFlight(service *DeliveryService, key string) *packageFlight {
	flight := &packageFlight{clients: map[string]*packageClient{}, cancel: func() {}}
	service.mu.Lock()
	service.flights[key] = flight
	service.mu.Unlock()
	return flight
}

func waitForClients(t *testing.T, flight *packageFlight) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for clientCount(flight) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("no viewer joined the encode")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func clientCount(flight *packageFlight) int {
	flight.mu.Lock()
	defer flight.mu.Unlock()
	return len(flight.clients)
}

// A viewer that joins an encode still waiting for an encoder slot (one a
// download started) is told the server is busy after the same bound as a
// viewer starting its own, and leaves the encode.
func TestStreamingViewerLeavesAnEncodeThatNeverStarts(t *testing.T) {
	previous := encoderSlotWait
	encoderSlotWait = 50 * time.Millisecond
	t.Cleanup(func() { encoderSlotWait = previous })
	service := joinFlightService(t)
	flight := injectFlight(service, "viewer")
	err := service.followPackage(context.Background(), storage.PlaybackSessionWork{
		Session: storage.PlaybackSession{ID: "viewer"}})
	if !errors.Is(err, ErrEncoderSlotsBusy) {
		t.Fatalf("got %v, want busy", err)
	}
	if clientCount(flight) != 0 {
		t.Fatal("the viewer stayed on the encode")
	}
}

func TestStreamingViewerFollowsAnEncodeThatStarts(t *testing.T) {
	previous := encoderSlotWait
	encoderSlotWait = 100 * time.Millisecond
	t.Cleanup(func() { encoderSlotWait = previous })
	service := joinFlightService(t)
	flight := injectFlight(service, "viewer")
	done := make(chan error, 1)
	go func() {
		done <- service.followPackage(context.Background(), storage.PlaybackSessionWork{
			Session: storage.PlaybackSession{ID: "viewer"}})
	}()
	waitForClients(t, flight)
	flight.markStarted()
	time.Sleep(3 * encoderSlotWait)
	flight.finish(nil)
	if err := <-done; err != nil {
		t.Fatalf("a viewer of a started encode got %v", err)
	}
}

// A download waits past the new-viewer bound and follows a new encode
// when the shared streaming encode ends busy or idle.
func TestDownloadWaitsThroughABusyOrIdleEncode(t *testing.T) {
	previous := encoderSlotWait
	encoderSlotWait = 20 * time.Millisecond
	t.Cleanup(func() { encoderSlotWait = previous })
	for _, test := range []struct {
		name  string
		cause error
	}{
		{"busy", ErrEncoderSlotsBusy},
		{"idle", errors.Join(ErrRestartRequired, errVODIdle)},
	} {
		t.Run(test.name, func(t *testing.T) {
			service := joinFlightService(t)
			first := injectFlight(service, "download")
			done := make(chan error, 1)
			go func() {
				done <- service.followPackage(context.Background(), storage.PlaybackSessionWork{
					Session: storage.PlaybackSession{ID: "download", Purpose: storage.PlaybackPurposeDownload}})
			}()
			waitForClients(t, first)
			time.Sleep(5 * encoderSlotWait)
			select {
			case err := <-done:
				t.Fatalf("the download stopped waiting: %v", err)
			default:
			}
			second := injectFlight(service, "download")
			first.finish(test.cause)
			waitForClients(t, second)
			second.finish(nil)
			if err := <-done; err != nil {
				t.Fatalf("the download got %v", err)
			}
		})
	}
}

func TestWaitingForAPackageLockIsLogged(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	key := filepath.Join(t.TempDir(), "package")
	unlock, err := lockPackage(context.Background(), key, "first")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logs.String(), "waits") {
		t.Fatal("a free lock logged a wait")
	}
	go func() {
		time.Sleep(30 * time.Millisecond)
		unlock()
	}()
	second, err := lockPackage(context.Background(), key, "second")
	if err != nil {
		t.Fatal(err)
	}
	second()
	if !strings.Contains(logs.String(), "playback waits for another holder of its package") ||
		!strings.Contains(logs.String(), "session=second") || !strings.Contains(logs.String(), "playback took its package") {
		t.Fatalf("the wait was not logged:\n%s", logs.String())
	}
}

// A viewer joining a download's encode promotes it past the download queue,
// so its wait measures only the encoder slots.
func TestViewerPromotesADownloadEncode(t *testing.T) {
	previous := encoderSlotWait
	encoderSlotWait = time.Second
	t.Cleanup(func() { encoderSlotWait = previous })
	service := joinFlightService(t)
	flight := injectFlight(service, "viewer")
	done := make(chan error, 1)
	go func() {
		done <- service.followPackage(context.Background(), storage.PlaybackSessionWork{
			Session: storage.PlaybackSession{ID: "viewer"}})
	}()
	waitForClients(t, flight)
	select {
	case <-flight.promotedSignal():
	case <-time.After(5 * time.Second):
		t.Fatal("a joining viewer did not promote the encode")
	}
	flight.markStarted()
	flight.finish(nil)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
