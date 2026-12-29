package application

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/buildinfo"
	"github.com/Velvet-Project/velvet-server/internal/config"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

// recordedLifetimes observes every step start considers and every stop.
type recordedLifetimes struct {
	life    *lifetimes
	started []string
	stopped []string
}

// recordLifetimes fails the step named failAt, if any, before it opens.
func recordLifetimes(failAt string, injected error) *recordedLifetimes {
	recorded := &recordedLifetimes{}
	recorded.life = &lifetimes{observe: lifetimeObserver{
		starting: func(name string) error {
			if name == failAt {
				return injected
			}
			recorded.started = append(recorded.started, name)
			return nil
		},
		stopped: func(name string) { recorded.stopped = append(recorded.stopped, name) },
	}}
	return recorded
}

func reversed(names []string) []string {
	result := slices.Clone(names)
	slices.Reverse(result)
	return result
}

func TestFailedStepUnwindsEveryEarlierStepInReverse(t *testing.T) {
	injected := errors.New("step three cannot start")
	recorded := recordLifetimes("three", injected)
	opened := map[string]bool{}
	open := func(name string) error {
		_, err := start(recorded.life, name, func() (string, error) {
			opened[name] = true
			return name, nil
		}, func(string) error { return nil })
		return err
	}
	for _, name := range []string{"one", "two", "three", "four"} {
		if err := open(name); err != nil {
			if !errors.Is(err, injected) {
				t.Fatalf("step %s failed with %v", name, err)
			}
			break
		}
	}
	if err := recorded.life.stop(); err != nil {
		t.Fatalf("unwind: %v", err)
	}
	if opened["three"] || opened["four"] {
		t.Fatalf("steps after the failure opened: %v", opened)
	}
	if want := []string{"two", "one"}; !slices.Equal(recorded.stopped, want) {
		t.Fatalf("unwound %v, want %v", recorded.stopped, want)
	}
}

func TestFailedOpenRegistersNothingForItsStep(t *testing.T) {
	recorded := recordLifetimes("", nil)
	if _, err := start(recorded.life, "one", func() (int, error) { return 1, nil },
		func(int) error { return nil }); err != nil {
		t.Fatal(err)
	}
	failure := errors.New("open failed")
	if _, err := start(recorded.life, "two", func() (int, error) { return 0, failure },
		func(int) error { t.Error("failed step was stopped"); return nil }); !errors.Is(err, failure) {
		t.Fatalf("open failure = %v", err)
	}
	_ = recorded.life.stop()
	if !slices.Equal(recorded.stopped, []string{"one"}) {
		t.Fatalf("stopped %v", recorded.stopped)
	}
}

func TestStopContinuesPastFailuresReportsThemAndRunsOnce(t *testing.T) {
	recorded := recordLifetimes("", nil)
	firstFailure, lastFailure := errors.New("first"), errors.New("last")
	_, _ = start(recorded.life, "first", func() (int, error) { return 0, nil }, func(int) error { return firstFailure })
	_, _ = start(recorded.life, "middle", func() (int, error) { return 0, nil }, func(int) error { return nil })
	_, _ = start(recorded.life, "last", func() (int, error) { return 0, nil }, func(int) error { return lastFailure })
	err := recorded.life.stop()
	if !errors.Is(err, firstFailure) || !errors.Is(err, lastFailure) ||
		!strings.Contains(err.Error(), "stop first") || !strings.Contains(err.Error(), "stop last") {
		t.Fatalf("stop error = %v", err)
	}
	if want := []string{"last", "middle", "first"}; !slices.Equal(recorded.stopped, want) {
		t.Fatalf("stopped %v, want %v", recorded.stopped, want)
	}
	if err := recorded.life.stop(); err != nil || len(recorded.stopped) != 3 {
		t.Fatalf("second stop = %v, stopped %v", err, recorded.stopped)
	}
}

func TestLoopStopWaitsForTheLoopToExit(t *testing.T) {
	life := &lifetimes{}
	ticks := make(chan struct{}, 1)
	exited := false
	if err := life.loop("loop", time.Hour, func(ctx context.Context) {
		ticks <- struct{}{}
		<-ctx.Done()
		exited = true
	}); err != nil {
		t.Fatal(err)
	}
	<-ticks
	if err := life.stop(); err != nil || !exited {
		t.Fatalf("stop returned before the loop exited: %v %t", err, exited)
	}
}

// applicationConfiguration starts every component a database of the test's
// own and an extension root can start without media tools.
func applicationConfiguration(t *testing.T) config.Config {
	return config.Config{
		HTTPAddress: ":8080", ShutdownTimeout: time.Second, LogLevel: "info",
		DatabaseDriver: "postgres", DatabaseDSN: storagetest.DSN(t),
		ExtensionRoot: t.TempDir(),
	}
}

func TestCloseStopsComponentsInReverseStartOrder(t *testing.T) {
	recorded := recordLifetimes("", nil)
	app, err := newApplication(context.Background(), applicationConfiguration(t), buildinfo.Info{Version: "test"},
		Options{}, recorded.life)
	if err != nil {
		t.Fatalf("start application: %v", err)
	}
	for _, name := range []string{"storage", "user data handoff", "media inspector", "scanner", "job service",
		"extension event delivery", "catalog event dispatch", "retention"} {
		if !slices.Contains(recorded.started, name) {
			t.Fatalf("startup did not own %q: %v", name, recorded.started)
		}
	}
	if err := app.Close(); err != nil {
		t.Fatalf("close application: %v", err)
	}
	if want := reversed(recorded.started); !slices.Equal(recorded.stopped, want) {
		t.Fatalf("Close stopped %v, want %v", recorded.stopped, want)
	}
}

func TestStartupFailureAtAnyStepUnwindsEveryEarlierStepInReverse(t *testing.T) {
	complete := recordLifetimes("", nil)
	app, err := newApplication(context.Background(), applicationConfiguration(t), buildinfo.Info{Version: "test"},
		Options{}, complete.life)
	if err != nil {
		t.Fatalf("start application: %v", err)
	}
	_ = app.Close()
	steps := complete.started
	injected := errors.New("injected startup failure")
	for index, step := range steps {
		t.Run(step, func(t *testing.T) {
			recorded := recordLifetimes(step, injected)
			app, err := newApplication(context.Background(), applicationConfiguration(t), buildinfo.Info{Version: "test"},
				Options{}, recorded.life)
			if !errors.Is(err, injected) || app != nil {
				t.Fatalf("startup failing at %q = %v, %v", step, app, err)
			}
			if !slices.Equal(recorded.started, steps[:index]) {
				t.Fatalf("started %v before %q, want %v", recorded.started, step, steps[:index])
			}
			if want := reversed(steps[:index]); !slices.Equal(recorded.stopped, want) {
				t.Fatalf("unwound %v, want %v", recorded.stopped, want)
			}
		})
	}
}

// TestTheQuarantineDrainStopsAfterEveryStallProducer is a regression test: the GPU quarantine's drain ran before the job service
// stopped, so a stall could still be queued after it. It starts after
// storage and before every producer of stalls (the job service, generated
// assets' probes, playback delivery), so Close stops them first, then waits
// for the breaker's checks and the writer, then closes storage.
func TestTheQuarantineDrainStopsAfterEveryStallProducer(t *testing.T) {
	recorded := recordLifetimes("", nil)
	app, err := newApplication(context.Background(), applicationConfiguration(t), buildinfo.Info{Version: "test"},
		Options{}, recorded.life)
	if err != nil {
		t.Fatalf("start application: %v", err)
	}
	if err := app.Close(); err != nil {
		t.Fatalf("close application: %v", err)
	}
	drain := slices.Index(recorded.stopped, "GPU quarantine writes")
	if drain < 0 {
		t.Fatalf("the quarantine drain never stopped: %v", recorded.stopped)
	}
	for _, producer := range []string{"job service", "hardware graph probes", "playback delivery"} {
		if index := slices.Index(recorded.stopped, producer); index > drain {
			t.Fatalf("%q stopped after the quarantine drain: %v", producer, recorded.stopped)
		}
	}
	if !slices.Contains(recorded.stopped, "job service") {
		t.Fatalf("the job service never stopped: %v", recorded.stopped)
	}
	if storage := slices.Index(recorded.stopped, "storage"); storage < drain {
		t.Fatalf("storage closed before the quarantine drain: %v", recorded.stopped)
	}
}

func TestStartupRejectsUnusableListenPorts(t *testing.T) {
	for _, address := range []string{":0", "127.0.0.1:0", ":65536", ":http", "localhost", "[::1]"} {
		recorded := recordLifetimes("", nil)
		configuration := applicationConfiguration(t)
		configuration.HTTPAddress = address
		app, err := newApplication(context.Background(), configuration, buildinfo.Info{Version: "test"}, Options{}, recorded.life)
		if app != nil {
			_ = app.Close()
		}
		if err == nil || !strings.Contains(err.Error(), "VELVET_HTTP_ADDR") || len(recorded.started) != 0 {
			t.Fatalf("%q: err = %v, started = %v", address, err, recorded.started)
		}
	}
}

// A start that fails near its end leaves nothing behind: Close, which the unwinding calls, ends at once, and the
// queued jobs, which only the last step lets go, are untouched.
func TestFailedStartLeavesTheQueuedJobsAlone(t *testing.T) {
	ctx := context.Background()
	dsn := storagetest.DSN(t)
	database, err := storage.Open(ctx, storage.Config{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	job, _, err := database.CreateJob(ctx, storage.CreateJobParams{LibraryID: "00000000-0000-4000-8000-000000000001",
		Type: storage.JobTypeSyntheticMedia, MaxAttempts: 3, ProgressTotal: 2, ProgressUnit: "steps"})
	if err != nil {
		t.Fatal(err)
	}
	injected := errors.New("a late step cannot start")
	recorded := recordLifetimes("refresh search words", injected)
	ended := make(chan error, 1)
	go func() {
		_, err := newApplication(ctx, config.Config{HTTPAddress: ":8080", ShutdownTimeout: time.Second,
			DatabaseDriver: "postgres", DatabaseDSN: dsn, LogLevel: "info"}, buildinfo.Info{Version: "1.0.0"}, Options{}, recorded.life)
		ended <- err
	}()
	select {
	case err := <-ended:
		if !errors.Is(err, injected) {
			t.Fatalf("start: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the failed start does not end")
	}
	if !slices.Contains(recorded.stopped, "job service") {
		t.Fatalf("stopped only %v", recorded.stopped)
	}
	left, err := database.GetJob(ctx, job.LibraryID, job.ID)
	if err != nil || left.Status != storage.JobQueued || left.Attempt != 0 {
		t.Fatalf("queued job after a failed start: %+v, %v", left, err)
	}
}
