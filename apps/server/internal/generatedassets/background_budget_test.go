package generatedassets

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/mediaexec"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

func TestBackgroundFingerprintAdmissionLeavesRoomForColdPreview(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		budget := NewBackgroundBudget(func(context.Context) (int, bool) { return 50, true })
		budget.cores = 32
		service := New(nil, Config{BackgroundBudget: budget})
		defer service.CloseGraphProbes()
		ctx := context.WithValue(WithBackgroundMedia(t.Context()), backgroundBudgetKey{}, budget)
		claim := func(want int) func() {
			t.Helper()
			wait, cancel := context.WithTimeout(ctx, time.Second)
			defer cancel()
			work, release, err := service.ReserveBackgroundFingerprint(wait, ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(release)
			if got := work.Value(cpuAllotmentKey{}); got != want {
				t.Fatalf("fingerprint reserved %v threads, want %d", got, want)
			}
			return release
		}
		first := claim(8)
		second := claim(6)
		for i := 0; i < graphSpeedRounds; i++ {
			wait, cancel := context.WithTimeout(ctx, time.Second)
			sample, release, err := backgroundExecutor(wait, PlannedExecutor{Generator: ffmpegGenerator{}}, false)
			cancel()
			if err != nil || mediaexec.ThreadLimit(sample) != 2 || budget.inUse != 16 {
				t.Fatalf("round %d: preview admission %v, total %d", i, err, budget.inUse)
			}
			if i == 0 {
				second()
				second = claim(6) // the running sample already uses the headroom
			}
			release()
		}
		wait, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		if _, free, err := service.ReserveBackgroundFingerprint(wait, ctx); !errors.Is(err, context.DeadlineExceeded) {
			free()
			t.Fatal("third fingerprint took the sampling capacity")
		}
		time.Sleep(graphSpeedBudget)
		third := claim(2)
		first()
		second()
		third()
		if budget.preclaimed != 0 || budget.inUse != 0 {
			t.Fatal("CPU permits leaked")
		}
	})
}

func TestBackgroundPreviewKeepsRoomBetweenRoundsWithQueuedThumbnail(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		budget := NewBackgroundBudget(func(context.Context) (int, bool) { return 50, true })
		budget.cores = 32
		service := New(nil, Config{BackgroundBudget: budget})
		defer service.CloseGraphProbes()
		ctx := context.WithValue(WithBackgroundMedia(t.Context()), backgroundBudgetKey{}, budget)
		for range 2 {
			_, release, err := service.ReserveBackgroundFingerprint(ctx, ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer release()
		}
		// Exercise the live comparison independently of the startup window.
		time.Sleep(graphSpeedBudget)
		thumbnail := make(chan error, 1)
		rounds := 0
		service.graphs.timeRun = func(sample context.Context, g ffmpegGenerator, _ hwgraph.Operation, _ graphWorkload) (time.Duration, error) {
			if g.hwaccel != "" {
				if rounds == 0 {
					go func() {
						_, release, err := backgroundExecutor(ctx, PlannedExecutor{}, false)
						if err == nil {
							release()
						}
						thumbnail <- err
					}()
				}
				synctest.Wait()
				select {
				case err := <-thumbnail:
					t.Fatalf("thumbnail took the preview's CPU slots between rounds: %v", err)
				default:
				}
			} else {
				rounds++
				work, release, err := backgroundExecutor(sample, PlannedExecutor{Generator: g}, false)
				if err != nil {
					t.Fatal(err)
				}
				defer release()
				if mediaexec.ThreadLimit(work) != 2 || budget.inUse != 16 {
					t.Fatal("preview missed the shared CPU limit")
				}
			}
			return time.Second, nil
		}
		_, ok := service.graphs.measure(ctx, "key", "hevc-8bit-beyond_uhd", ffmpegGenerator{hwaccel: "vaapi"}, hwgraph.PreviewSegments, graphWorkload{})
		synctest.Wait()
		if !ok || rounds != graphSpeedRounds || budget.comparisons != 0 || budget.sampleThreads != 0 {
			t.Fatalf("incomplete measurement or leaked permits after %d rounds", rounds)
		}
		select {
		case err := <-thumbnail:
			if err != nil {
				t.Fatal(err)
			}
		default:
			t.Fatal("thumbnail did not wake when the comparison ended")
		}
	})
}

func TestBackgroundFingerprintAdmissionOnSmallAndSoftwareWorkers(t *testing.T) {
	for _, tc := range []struct {
		cores   int
		backend hwgraph.Backend
	}{{1, ""}, {2, ""}, {4, ""}, {8, hwgraph.Software}} {
		budget := NewBackgroundBudget(func(context.Context) (int, bool) { return 100, true })
		budget.cores = float64(tc.cores)
		service := New(nil, Config{BackgroundBudget: budget, BackgroundDevice: hwgraph.DeviceSelector{Backend: tc.backend}})
		defer service.CloseGraphProbes()
		work, release, err := service.ReserveBackgroundFingerprint(t.Context(), t.Context())
		if err != nil {
			t.Fatal(err)
		}
		release()
		if got := work.Value(cpuAllotmentKey{}); got != tc.cores {
			t.Fatalf("worker with %d cores reserved %v", tc.cores, got)
		}
	}
}

func TestBackgroundCPUAdmissionCountsParallelGrabsAndUsesLiveLimit(t *testing.T) {
	var percent atomic.Int32
	percent.Store(50)
	budget := NewBackgroundBudget(func(context.Context) (int, bool) { return int(percent.Load()), true })
	budget.cores = 12
	ctx := context.WithValue(WithBackgroundMedia(t.Context()), backgroundBudgetKey{}, budget)
	software := PlannedExecutor{Generator: ffmpegGenerator{}}
	fingerprint, releaseFingerprint, err := backgroundExecutor(ctx, software, true)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseFingerprint()
	if threads := mediaexec.ThreadLimit(fingerprint); threads != 3 {
		t.Fatalf("two parallel grabs at 50%% of twelve cores got %d threads each", threads)
	}
	limited, cancel := context.WithTimeout(ctx, 40*time.Millisecond)
	defer cancel()
	if _, release, err := backgroundExecutor(limited, software, false); !errors.Is(err, context.DeadlineExceeded) {
		release()
		t.Fatalf("a concurrent software job exceeded the six-thread budget: %v", err)
	}
	// An interactive job can run immediately while all background CPU
	// capacity is reserved. It also keeps the native FFmpeg options.
	foreground, release, err := backgroundExecutor(t.Context(), software, false)
	if err != nil || mediaexec.ThreadLimit(foreground) != 0 {
		t.Fatalf("foreground was subject to background admission: %v", err)
	}
	release()

	percent.Store(75)
	small, releaseSmall, err := backgroundExecutor(ctx, software, false)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseSmall()
	if threads := mediaexec.ThreadLimit(small); threads != 3 {
		t.Fatalf("live increase should allow the next job only the three remaining threads, got %d", threads)
	}

	// GPU slots are per device and independent of the saturated CPU pool.
	hardware := PlannedExecutor{Generator: ffmpegGenerator{hwaccel: "cuda", device: "0"}}
	_, releaseGPU, err := backgroundExecutor(ctx, hardware, false)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseGPU()
	other := PlannedExecutor{Generator: ffmpegGenerator{hwaccel: "vaapi", device: "/dev/dri/renderD128"}}
	_, releaseOther, err := backgroundExecutor(ctx, other, false)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseOther()
	limitedGPU, cancelGPU := context.WithTimeout(ctx, 40*time.Millisecond)
	defer cancelGPU()
	if _, free, err := backgroundExecutor(limitedGPU, hardware, false); !errors.Is(err, context.DeadlineExceeded) {
		free()
		t.Fatalf("a second job exceeded its GPU's slot limit: %v", err)
	}

	percent.Store(25)
	releaseSmall()
	lowered, cancelLowered := context.WithTimeout(ctx, 40*time.Millisecond)
	defer cancelLowered()
	if _, free, err := backgroundExecutor(lowered, software, false); !errors.Is(err, context.DeadlineExceeded) {
		free()
		t.Fatalf("the lower live limit admitted work while a prior allotment finished: %v", err)
	}
	releaseFingerprint()
	reopened, free, err := backgroundExecutor(ctx, software, false)
	if err != nil {
		t.Fatal(err)
	}
	defer free()
	if got := mediaexec.ThreadLimit(reopened); got != 3 {
		t.Fatalf("after old work drained, cap = %d, want 3", got)
	}
}

func TestHeavyGPUOutageHoldsForADayThenAllowsOneJob(t *testing.T) {
	now := time.Now()
	breaker := hardwarestall.New(time.Hour)
	breaker.SetClock(func() time.Time { return now })
	service, _ := newTwoDeviceService(t, Config{
		HardwareStall:    breaker,
		BackgroundBudget: NewBackgroundBudget(func(context.Context) (int, bool) { return 50, true }),
	})
	ctx := t.Context()
	trip := func(device Capability) {
		t.Helper()
		if !breaker.Trip(hardwarestall.Stall{Device: hardwarestall.DeviceKey(device.Backend, device.RuntimeSelector),
			Trigger: hardwarestall.TriggerProbeTimeout}) {
			t.Fatal("test stall did not pause the GPU")
		}
	}
	trip(fakeIntel)
	if mode := service.HeavyBackgroundMode(ctx); mode != HeavyBackgroundNormal {
		t.Fatalf("healthy alternate GPU should leave the queue open, got %q", mode)
	}
	trip(fakeNVIDIA)
	if mode := service.HeavyBackgroundMode(ctx); mode != HeavyBackgroundHeld {
		t.Fatalf("both GPUs stalled, got %q", mode)
	}
	now = now.Add(BackgroundGPUHold - time.Minute)
	if mode := service.HeavyBackgroundMode(ctx); mode != HeavyBackgroundHeld {
		t.Fatalf("outage resumed work before 24 hours, got %q", mode)
	}
	now = now.Add(2 * time.Minute)
	if mode := service.HeavyBackgroundMode(ctx); mode != HeavyBackgroundSlow {
		t.Fatalf("outage did not resume heavy jobs after 24 hours, got %q", mode)
	}
	release, ok := service.TryHeavyBackground()
	if !ok {
		t.Fatal("first heavy job did not resume")
	}
	defer release()
	if other, ok := service.TryHeavyBackground(); ok {
		other()
		t.Fatal("two heavy jobs were admitted during the outage")
	}
	release()
	if next, ok := service.TryHeavyBackground(); ok {
		next()
	} else {
		t.Fatal("next heavy job did not resume")
	}
	key := hardwarestall.DeviceKey(fakeIntel.Backend, fakeIntel.RuntimeSelector)
	if !breaker.DeviceProbesPassed(key, breaker.Generation(key)) {
		t.Fatal("a passing GPU recovery probe was rejected")
	}
	if mode := service.HeavyBackgroundMode(ctx); mode != HeavyBackgroundNormal {
		t.Fatalf("verified GPU recovery did not reopen the queue, got %q", mode)
	}
}

func TestRecoveryProbeClearsOutageWithTheCPUFull(t *testing.T) {
	const cooldown = time.Minute
	breaker := hardwarestall.New(cooldown)
	now := time.Now()
	breaker.SetClock(func() time.Time { return now })
	budget := NewBackgroundBudget(func(context.Context) (int, bool) { return 100, true })
	budget.cores = 1
	service := newBudgetProbeService(t, breaker, budget)
	service.graphs.timeout = 50 * time.Millisecond
	key := hardwarestall.DeviceKey(fakeIntel.Backend, fakeIntel.RuntimeSelector)
	if !service.graphProbePassed(t.Context(), fakeIntel, hwgraph.SpriteTile, true) {
		t.Fatal("initial hardware probe did not pass")
	}
	_, releaseCPU, err := budget.wait(t.Context(), "", 1)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseCPU()
	_, releaseGPU, err := budget.wait(t.Context(), key, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseGPU()

	breaker.Trip(hardwarestall.Stall{Device: key, Trigger: hardwarestall.TriggerProbeTimeout})
	check := func() {
		t.Helper()
		now = now.Add(cooldown)
		// A read after the cooldown triggers the device check.
		breaker.DeviceOutage(key)
		done := make(chan struct{})
		go func() {
			breaker.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("recovery probe did not complete while the background CPU was full")
		}
	}
	check()
	if duration, stalled := breaker.DeviceOutage(key); !stalled || duration != cooldown || breaker.Open(key) {
		t.Fatalf("inconclusive check changed the outage: %v, %t", duration, stalled)
	}
	releaseGPU()
	check()
	if _, stalled := breaker.DeviceOutage(key); stalled || !breaker.DeviceRecovered(key) {
		t.Fatal("passing recovery probe did not clear the outage")
	}
}

func TestCapabilityProbeStopsWaitingForABusyDevice(t *testing.T) {
	breaker := hardwarestall.New(0)
	budget := NewBackgroundBudget(func(context.Context) (int, bool) { return 100, true })
	service := newBudgetProbeService(t, breaker, budget)
	service.graphs.timeout = 50 * time.Millisecond
	key := hardwarestall.DeviceKey(fakeIntel.Backend, fakeIntel.RuntimeSelector)
	_, release, err := budget.wait(t.Context(), key, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	done := make(chan bool, 1)
	go func() { done <- service.graphProbePassed(t.Context(), fakeIntel, hwgraph.SpriteTile, true) }()
	select {
	case passed := <-done:
		if passed {
			t.Fatal("probe ran while its GPU slot was occupied")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("probe waited indefinitely for the GPU slot")
	}
	if _, known := service.graphProbeResult(fakeIntel, hwgraph.SpriteTile); known {
		t.Fatal("waiting for the slot yielded a capability result")
	}
	if _, stalled := breaker.DeviceOutage(key); stalled {
		t.Fatal("waiting for the slot was counted as a GPU stall")
	}
	release()
	if !service.graphProbePassed(t.Context(), fakeIntel, hwgraph.SpriteTile, true) {
		t.Fatal("probe did not pass once the device slot was free")
	}
}

func newBudgetProbeService(t *testing.T, breaker *hardwarestall.Breaker, budget *BackgroundBudget) *Service {
	t.Helper()
	service := New(&generatedAssetRepositoryStub{}, Config{PersistentRoot: t.TempDir(),
		RuntimeRoot: t.TempDir(), HardwareStall: breaker, BackgroundBudget: budget})
	service.planner = &twoDevicePlanner{devices: []Capability{fakeIntel}}
	service.graphs.sourceDir = t.TempDir()
	accept := func(context.Context, ffmpegGenerator, hwgraph.Operation, graphWorkload, string) error { return nil }
	service.graphs.run, service.graphs.validate = accept, accept
	t.Cleanup(func() {
		_ = service.CloseGraphProbes()
		breaker.Wait()
	})
	return service
}

func TestHardwareSpriteFreesDeviceBeforeWaitingForCPU(t *testing.T) {
	for _, test := range []struct {
		name       string
		failSecond bool
	}{
		{name: "mux"},
		{name: "software check", failSecond: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			ffmpeg := filepath.Join(root, "ffmpeg")
			script := "#!/bin/sh\nfor last do :; done\n"
			if test.failSecond {
				// The second tile is past the last keyframe on both decoders.
				script += "case \"$last\" in *frame-0001.jpg) exit 1;; esac\n"
			}
			script += "printf x > \"$last\"\n"
			if err := os.WriteFile(ffmpeg, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			cpuWaiting := make(chan struct{}, 1)
			budget := NewBackgroundBudget(func(context.Context) (int, bool) {
				select {
				case cpuWaiting <- struct{}{}:
				default:
				}
				return 100, true
			})
			budget.cores = 1
			ctx := context.WithValue(WithBackgroundMedia(t.Context()), backgroundBudgetKey{}, budget)
			_, releaseCPU, err := budget.wait(ctx, "", 1)
			if err != nil {
				t.Fatal(err)
			}
			defer releaseCPU()
			<-cpuWaiting

			ctx, cancel := context.WithCancel(ctx)
			defer cancel()
			generator := ffmpegGenerator{path: ffmpeg, hwaccel: "vaapi", device: fakeIntel.RuntimeSelector}
			executor := PlannedExecutor{Generator: generator}
			spriteCtx, releaseGPU, err := backgroundExecutor(ctx, executor, false)
			if err != nil {
				t.Fatal(err)
			}
			output := filepath.Join(root, "sprite.jpg")
			params := GenerateThumbnailParams{Width: 32, Height: 18, IntervalMS: 1_000, Columns: 2, Rows: 1}
			done := make(chan error, 1)
			go func() {
				defer close(done)
				defer releaseGPU()
				done <- generator.generateSprite(spriteCtx, "scene.mp4", output, params)
			}()
			t.Cleanup(func() {
				cancel()
				// Even on failure the sprite must finish before its scratch directory is removed.
				select {
				case <-done:
				case <-time.After(2 * time.Second):
					t.Error("sprite did not stop after cancellation")
				}
			})
			select {
			case <-cpuWaiting:
			case <-time.After(2 * time.Second):
				t.Fatal("sprite never reached its CPU step")
			}
			wait, stop := context.WithTimeout(ctx, 250*time.Millisecond)
			defer stop()
			_, next, err := backgroundExecutor(wait, executor, false)
			if err != nil {
				t.Fatalf("sprite kept its GPU slot while waiting for CPU: %v", err)
			}
			defer next()
			releaseCPU()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("sprite did not finish after the CPU permit was released")
			}
			if _, err := os.Stat(output); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestHeavyGPUOutageClockSurvivesRestartUntilRecovery(t *testing.T) {
	ctx := t.Context()
	dsn := storagetest.DSN(t)
	restart := func(now time.Time) *hardwarestall.Breaker {
		t.Helper()
		db, err := storage.Open(ctx, storage.Config{DSN: dsn})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		breaker := hardwarestall.New(time.Hour)
		breaker.SetClock(func() time.Time { return now })
		if err := breaker.RestoreDeviceOutages(ctx, db); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(breaker.Shutdown)
		return breaker
	}

	started := time.Now().UTC().Truncate(time.Second)
	intel := hardwarestall.DeviceKey(fakeIntel.Backend, fakeIntel.RuntimeSelector)
	nvidia := hardwarestall.DeviceKey(fakeNVIDIA.Backend, fakeNVIDIA.RuntimeSelector)
	trip := func(breaker *hardwarestall.Breaker, key string) {
		t.Helper()
		if !breaker.Trip(hardwarestall.Stall{Device: key, Trigger: hardwarestall.TriggerProbeTimeout}) {
			t.Fatal("device did not trip")
		}
	}
	first := restart(started)
	trip(first, intel)
	trip(first, nvidia)

	elapsed := BackgroundGPUHold + time.Minute
	second := restart(started.Add(elapsed))
	budget := NewBackgroundBudget(func(context.Context) (int, bool) { return 50, true })
	service, _ := newTwoDeviceService(t, Config{HardwareStall: second, BackgroundBudget: budget})
	if duration, stalled := second.DeviceOutage(intel); !stalled || duration != elapsed {
		t.Fatalf("restored outage = %v, %t, want %v, true", duration, stalled, elapsed)
	}
	if mode := service.HeavyBackgroundMode(ctx); mode != HeavyBackgroundSlow {
		t.Fatalf("heavy work after an outage lasting more than a day and a restart = %q", mode)
	}
	if !second.DeviceProbesPassed(intel, second.Generation(intel)) {
		t.Fatal("recovery probe was rejected")
	}
	third := restart(started.Add(elapsed + time.Minute))
	if _, stalled := third.DeviceOutage(intel); stalled {
		t.Fatal("a cleared outage returned after restart")
	}
	if duration, stalled := third.DeviceOutage(nvidia); !stalled || duration != elapsed+time.Minute {
		t.Fatalf("recovery erased the other device's outage: %v, %t", duration, stalled)
	}
	thirdService, _ := newTwoDeviceService(t, Config{HardwareStall: third, BackgroundBudget: budget})
	if mode := thirdService.HeavyBackgroundMode(ctx); mode != HeavyBackgroundNormal {
		t.Fatalf("healthy device did not reopen the queue after restart: %q", mode)
	}
	trip(third, intel)
	if duration, stalled := third.DeviceOutage(intel); !stalled || duration != 0 {
		t.Fatalf("new stall after restart used an old outage clock: %v, %t", duration, stalled)
	}
	if mode := thirdService.HeavyBackgroundMode(ctx); mode != HeavyBackgroundHeld {
		t.Fatalf("fresh outage did not hold heavy work: %q", mode)
	}
}

func TestBackgroundReadGateYieldsAtMostOnceAndHonorsDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		var pause time.Duration
		gate := &backgroundReadGate{remaining: func() time.Duration { return pause }}
		start := time.Now()
		if err := gate.wait(ctx); err != nil || !time.Now().Equal(start) {
			t.Fatal("idle pass was delayed")
		}
		pause = 12 * time.Second
		for range 3 {
			if err := gate.wait(ctx); err != nil {
				t.Fatal(err)
			}
		}
		if elapsed := time.Since(start); elapsed != 3*time.Second {
			t.Fatalf("yielded %s across one pass, want 3s", elapsed)
		}
		// Foreground and staged local inputs never join the Ceph read gate.
		if newBackgroundReadGate(ctx, "unused").remaining != nil {
			t.Fatal("foreground work gated")
		}
		cancel()
		if !errors.Is(gate.wait(ctx), context.Canceled) {
			t.Fatal("cancellation after pause was ignored")
		}
	})
}

func TestBackgroundReadGateCancelsWhileWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		start := time.Now()
		gate := &backgroundReadGate{remaining: func() time.Duration { return 12 * time.Second }}
		time.AfterFunc(time.Second, cancel)
		if err := gate.wait(ctx); !errors.Is(err, context.Canceled) || time.Since(start) != time.Second {
			t.Fatalf("cancellation during wait: %v, elapsed %s", err, time.Since(start))
		}
	})
}

func TestHighBitratePlaybackSerializesCephFrameGrabs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := NewBackgroundBudget(nil)
		active := true
		b.HighBitratePlayback = func() bool { return active }
		ctx := context.WithValue(t.Context(), backgroundBudgetKey{}, b)
		delay := func() time.Duration { return 0 }
		release, err := acquireFrameRead(ctx, delay)
		if err != nil {
			t.Fatal(err)
		}
		waiter, cancel := context.WithCancel(ctx)
		result := make(chan error, 1)
		go func() {
			done, err := acquireFrameRead(waiter, delay)
			if done != nil {
				done()
			}
			result <- err
		}()
		synctest.Wait()
		if len(result) != 0 {
			t.Fatal("concurrent random seek admitted")
		}
		local, err := acquireFrameRead(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		local()
		cancel()
		if !errors.Is(<-result, context.Canceled) {
			t.Fatal("queued grab ignored cancellation")
		}
		active = false
		done, err := acquireFrameRead(ctx, delay)
		if err != nil {
			t.Fatal(err)
		}
		done()
		release()
		if len(b.frameSlot) != 0 {
			t.Fatal("leaked frame slot")
		}
	})
}
