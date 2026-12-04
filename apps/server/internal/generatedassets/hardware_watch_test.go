package generatedassets

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

func TestCompareHardwareNamesAddedRemovedAndRebuilt(t *testing.T) {
	previous := hardwareSnapshot{devices: map[string]string{"a": "vaapi", "b": "nvidia"}, digest: "d1"}
	current := hardwareSnapshot{devices: map[string]string{"b": "nvidia", "c": "qsv"}, digest: "d1"}
	change := compareHardware(previous, current)
	if !slices.Equal(change.added, []string{"c"}) || !slices.Equal(change.removed, []string{"a"}) || change.rebuilt {
		t.Fatalf("change = %+v", change)
	}
	current.digest = "d2"
	if !compareHardware(previous, current).rebuilt {
		t.Fatal("a new build digest was not a rebuild")
	}
	if change := compareHardware(current, current); len(change.added)+len(change.removed) != 0 || change.rebuilt {
		t.Fatalf("no change = %+v", change)
	}
}

// A pass that finds a GPU gone records it as lost; nothing new is probed.
func TestAHardwarePassReportsAGoneGPU(t *testing.T) {
	ctx := context.Background()
	nvidia := Capability{Backend: "nvidia", RuntimeSelector: "0", DeviceID: "nvidia-0", Operation: "transcode",
		Packaged: true, Visible: true, Usable: true, Healthy: true, Eligible: true}
	vaapi := Capability{Backend: "vaapi", RuntimeSelector: "/dev/dri/renderD128", DeviceID: "vaapi-0",
		Operation: "transcode", Packaged: true, Visible: true, Usable: true, Healthy: true, Eligible: true}
	planner := &twoDevicePlanner{devices: []Capability{nvidia, vaapi}, digest: "d1"}
	service := &Service{planner: planner, inventory: &deviceInventory{}}
	devices, _ := service.devicesByKey(ctx)
	first := service.hardwareSnapshotOf(devices)
	service.inventory.observe(ctx, first.devices, time.Unix(1_000, 0))
	planner.devices = []Capability{vaapi}
	second := service.hardwarePass(ctx, first)
	if len(second.devices) != 1 {
		t.Fatalf("second pass devices = %v", second.devices)
	}
	lost := service.inventory.lost(ctx, second.devices)
	if len(lost) != 1 || lost[0].Backend != "nvidia" {
		t.Fatalf("lost = %+v; want the NVIDIA GPU", lost)
	}
}

func TestAHardwarePassProbesOnlyTheAppearingGPU(t *testing.T) {
	for _, test := range []struct {
		name   string
		cached bool
		refuse bool
	}{
		{name: "new GPU"},
		{name: "returning GPU", cached: true},
		{name: "returning GPU with a refused probe", cached: true, refuse: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			breaker := hardwarestall.New(0)
			service, planner := newTwoDeviceService(t, Config{HardwareStall: breaker})
			fake := &fakeProber{}
			prober := fake.install(t, service)
			third := Capability{Backend: "qsv", DeviceID: "qsv-card", RuntimeSelector: "/dev/dri/renderD129"}
			key := hardwarestall.DeviceKey(third.Backend, third.RuntimeSelector)
			if test.cached {
				if probed, failed := service.probeDevice(ctx, []Capability{third}); probed == 0 || failed != 0 {
					t.Fatalf("previous probes = %d probed, %d failed; want passing results", probed, failed)
				}
			}
			previous := service.hardwarePass(ctx, hardwareSnapshot{})
			clear(fake.runs)

			if test.refuse {
				run := prober.run
				prober.run = func(ctx context.Context, generator ffmpegGenerator, operation hwgraph.Operation,
					work graphWorkload, directory string) error {
					if err := run(ctx, generator, operation, work, directory); err != nil {
						return err
					}
					if generator.device == third.RuntimeSelector && operation == hwgraph.PlaybackTranscode {
						return errProbeAdmission
					}
					return nil
				}
			}
			planner.devices = append(planner.devices, third)
			current := service.hardwarePass(ctx, previous)
			if len(current.devices) != 3 || current.devices[key] != third.Backend {
				t.Errorf("devices after the new GPU appeared = %v; want three GPUs including %q", current.devices, key)
			}
			if want := watchProbeRuns("qsv"); !maps.Equal(fake.runs, want) {
				t.Errorf("probe runs = %v; want %v", fake.runs, want)
			}
			if recovered, want := breaker.DeviceRecovered(key), !test.refuse; recovered != want {
				t.Errorf("appearing GPU recovery = %t; want %t", recovered, want)
			}
		})
	}
}

func TestAHardwarePassProbesEveryGPUUnderTheNewBuildDigest(t *testing.T) {
	ctx := context.Background()
	service, planner := newTwoDeviceService(t, Config{})
	fake := &fakeProber{}
	prober := fake.install(t, service)
	now := time.Unix(1, 0)
	prober.now = func() time.Time { return now }
	previous := service.hardwarePass(ctx, hardwareSnapshot{})
	clear(fake.runs)

	now = now.Add(time.Second)
	planner.digest = "build-b"
	current := service.hardwarePass(ctx, previous)
	if current.digest != "build-b" {
		t.Errorf("build digest = %q; want build-b", current.digest)
	}
	if want := watchProbeRuns("vaapi", "nvidia"); !maps.Equal(fake.runs, want) {
		t.Errorf("probe runs = %v; want %v", fake.runs, want)
	}
	for _, device := range planner.devices {
		for _, operation := range hwgraph.Operations {
			if operation == hwgraph.PHashFrame {
				continue
			}
			result, known := service.graphProbeResult(device, operation)
			if !known || !result.Passed || !result.At.Equal(now) {
				t.Errorf("%s %s under the new digest = %+v (known %t); want a fresh pass", device.Backend, operation, result, known)
			}
		}
	}
}

func watchProbeRuns(backends ...string) map[string]int {
	runs := make(map[string]int)
	for _, backend := range backends {
		for _, operation := range hwgraph.Operations {
			if operation != hwgraph.PHashFrame {
				runs[backend+"/"+string(operation)] = 1
			}
		}
		runs[backend+"/playback_transcode/hevc"] = 1
		runs[backend+"/playback_encode/hevc"] = 1
		runs[backend+"/playback_transcode/hevc/hdr"] = 1
		runs[backend+"/playback_encode/hevc/hdr"] = 1
	}
	return runs
}

func TestAReprobeWaitsForABusyDeviceAndGivesUp(t *testing.T) {
	savedPoll, savedLimit := reprobeIdlePoll, reprobeIdleLimit
	reprobeIdlePoll, reprobeIdleLimit = 10*time.Millisecond, 200*time.Millisecond
	t.Cleanup(func() { reprobeIdlePoll, reprobeIdleLimit = savedPoll, savedLimit })
	breaker := hardwarestall.New(0)
	service := &Service{config: Config{HardwareStall: breaker}}
	end := breaker.BeginHardwareRun("gpu-a")
	go func() {
		time.Sleep(50 * time.Millisecond)
		end()
	}()
	if _, idle := service.awaitIdleDevice(context.Background(), "gpu-a"); !idle {
		t.Fatal("did not see the device go idle")
	}
	breaker.BeginHardwareRun("gpu-b") // never ends
	started := time.Now()
	if _, idle := service.awaitIdleDevice(context.Background(), "gpu-b"); idle {
		t.Fatal("a device busy past the limit counted as idle")
	}
	if waited := time.Since(started); waited < reprobeIdleLimit {
		t.Fatalf("gave up after %s; want at least %s", waited, reprobeIdleLimit)
	}
}

func TestAReprobeResetsTheLostGPUs(t *testing.T) {
	ctx := context.Background()
	vaapi := Capability{Backend: "vaapi", RuntimeSelector: "/dev/dri/renderD128", DeviceID: "vaapi-0",
		Operation: "transcode", Packaged: true, Visible: true, Usable: true, Healthy: true, Eligible: true}
	planner := &twoDevicePlanner{devices: []Capability{vaapi}, digest: "d1"}
	service := &Service{planner: planner, inventory: &deviceInventory{}}
	fake := &fakeProber{}
	prober := fake.install(t, service)
	service.inventory.observe(ctx, map[string]string{"gone": "nvidia", "/dev/dri/renderD128": "vaapi"}, time.Unix(1, 0))
	if lost, _ := service.LostDevices(ctx); len(lost) != 1 {
		t.Fatalf("lost before the re-probe = %+v", lost)
	}
	if err := service.ReprobeDevices(ctx); err != nil {
		t.Fatal(err)
	}
	prober.warming.Wait()
	if lost, _ := service.LostDevices(ctx); len(lost) != 0 {
		t.Fatalf("lost after the re-probe = %+v; want none", lost)
	}
}

func TestAReprobeRetainsThePreviousPlaybackProbe(t *testing.T) {
	for _, test := range []struct {
		name           string
		paused         bool
		startsPlayback bool
		runErr         error
		// errOn limits runErr to one operation; empty fails every run.
		errOn hwgraph.Operation
		// startsOn starts playback on that operation's run; empty starts it on the first.
		startsOn hwgraph.Operation
	}{
		{name: "paused device", paused: true},
		{name: "admission refused", runErr: errProbeAdmission},
		{name: "playback starts during probing", startsPlayback: true, runErr: errors.New("probe failed")},
		// The CPU-decode probe passes in the default mode: it must not stay next
		// to the restored transcode result of another mode.
		{name: "transcode refused, cpu decode passes", runErr: errProbeAdmission, errOn: hwgraph.PlaybackTranscode},
		// A new transcode pass must not stay next to a restored CPU-decode result.
		{name: "playback starts during the cpu decode probe", startsPlayback: true, startsOn: hwgraph.PlaybackEncode,
			runErr: errors.New("probe failed"), errOn: hwgraph.PlaybackEncode},
	} {
		t.Run(test.name, func(t *testing.T) {
			breaker := hardwarestall.New(0)
			service, planner := newTwoDeviceService(t, Config{HardwareStall: breaker})
			planner.devices = []Capability{fakeIntel}
			device := hardwarestall.DeviceKey(fakeIntel.Backend, fakeIntel.RuntimeSelector)
			if test.paused {
				breaker.Trip(hardwarestall.Stall{Device: device, Trigger: hardwarestall.TriggerProbeTimeout})
			}

			fake := &fakeProber{}
			prober := fake.install(t, service)
			previous := GraphProbe{Passed: true, EncodeMode: "low_power_on", At: time.Unix(1, 0)}
			prober.results[graphProbeKey(planner.digest, fakeIntel, hwgraph.PlaybackTranscode)] = previous
			previousEncode := GraphProbe{Passed: true, EncodeMode: "low_power_on", At: time.Unix(2, 0)}
			prober.results[graphProbeKey(planner.digest, fakeIntel, hwgraph.PlaybackEncode)] = previousEncode
			run := prober.run
			var endPlayback func()
			transcodeKey := graphProbeKey(planner.digest, fakeIntel, hwgraph.PlaybackTranscode)
			emptied := false
			prober.run = func(ctx context.Context, generator ffmpegGenerator, operation hwgraph.Operation,
				work graphWorkload, directory string) error {
				if _, known := prober.cached(transcodeKey); !known {
					emptied = true
				}
				if test.startsPlayback && endPlayback == nil && (test.startsOn == "" || operation == test.startsOn) {
					endPlayback = breaker.BeginHardwareRun(device)
				}
				if err := run(ctx, generator, operation, work, directory); err != nil {
					return err
				}
				if test.errOn != "" && operation != test.errOn {
					return nil
				}
				return test.runErr
			}

			if err := service.ReprobeDevices(context.Background()); err != nil {
				t.Fatal(err)
			}
			prober.warming.Wait()
			if endPlayback != nil {
				defer endPlayback()
			}

			if test.paused {
				if len(fake.runs) != 0 {
					t.Errorf("probes ran on a paused GPU: %v", fake.runs)
				}
			} else if fake.count("vaapi/playback_transcode") == 0 {
				t.Error("the playback graph was not re-probed")
			}
			result, known := service.graphProbeResult(fakeIntel, hwgraph.PlaybackTranscode)
			if !known || !result.Passed || result.EncodeMode != previous.EncodeMode || !result.At.Equal(previous.At) {
				t.Errorf("playback probe after re-probe = %+v (known %t); want %+v", result, known, previous)
			}
			// A graph with no earlier result that failed during playback is not kept.
			if test.startsPlayback && test.errOn == "" {
				if failed, known := service.graphProbeResult(fakeIntel, hwgraph.Operations[0]); known {
					t.Errorf("%s kept a failure recorded during playback: %+v", hwgraph.Operations[0], failed)
				}
			}
			if emptied {
				t.Error("a probe ran while the playback result was missing; a background probe could fill it")
			}
			// The CPU-decode result is in the same encoder mode as the transcode result.
			encode, known := service.graphProbeResult(fakeIntel, hwgraph.PlaybackEncode)
			if !known || encode.EncodeMode != result.EncodeMode {
				t.Errorf("CPU-decode probe after re-probe = %+v (known %t); want mode %q", encode, known, result.EncodeMode)
			}
		})
	}
}

func TestAReprobeRestoresHEVCResultsWhenPlaybackStartsDuringRefresh(t *testing.T) {
	ctx := context.Background()
	breaker := hardwarestall.New(0)
	service, planner := newTwoDeviceService(t, Config{HardwareStall: breaker})
	planner.devices = []Capability{fakeNVIDIA}
	device := hardwarestall.DeviceKey(fakeNVIDIA.Backend, fakeNVIDIA.RuntimeSelector)
	fake := &fakeProber{}
	prober := fake.install(t, service)
	now := time.Unix(1, 0)
	prober.now = func() time.Time { return now }
	service.probeDevice(ctx, planner.devices)

	run := prober.run
	startPlayback := false
	prober.run = func(ctx context.Context, generator ffmpegGenerator, operation hwgraph.Operation,
		work graphWorkload, directory string) error {
		if err := run(ctx, generator, operation, work, directory); err != nil || generator.outputCodec != transcode.CodecHEVC ||
			generator.hdr {
			return err
		}
		want := hwgraph.HEVC8K
		if startPlayback {
			want = hwgraph.HEVC4K
		}
		if class := service.PlaybackHEVCClass(fakeNVIDIA.Backend, fakeNVIDIA.RuntimeSelector, operation); class != want {
			t.Errorf("%s while re-probing = %s; want previous %s", operation, class, want)
		}
		if startPlayback {
			if operation == hwgraph.PlaybackEncode {
				breaker.BeginHardwareRun(device)()
			}
			return nil
		}
		if work.transcodeBoxW == 8192 {
			return errBelowRealTime
		}
		return nil
	}

	refresh := func() {
		t.Helper()
		if err := service.ReprobeDevices(ctx); err != nil {
			t.Fatal(err)
		}
		prober.warming.Wait()
	}
	now = now.Add(time.Second)
	refresh()
	for _, operation := range []hwgraph.Operation{hwgraph.PlaybackTranscode, hwgraph.PlaybackEncode} {
		if class := service.PlaybackHEVCClass(fakeNVIDIA.Backend, fakeNVIDIA.RuntimeSelector, operation); class != hwgraph.HEVC4K {
			t.Fatalf("%s after an idle refresh = %s; want 4K", operation, class)
		}
	}

	keptAt := now
	now = now.Add(time.Second)
	startPlayback = true
	refresh()
	for _, operation := range []hwgraph.Operation{hwgraph.PlaybackTranscode, hwgraph.PlaybackEncode} {
		if runs := fake.count("nvidia/" + string(operation) + "/hevc"); runs != 4 {
			t.Errorf("%s ran %d HEVC probes; want one at startup, two while idle, and one during playback", operation, runs)
		}
		if class := service.PlaybackHEVCClass(fakeNVIDIA.Backend, fakeNVIDIA.RuntimeSelector, operation); class != hwgraph.HEVC4K {
			t.Errorf("%s after a refresh during playback = %s; want the previous 4K result", operation, class)
		}
		if result, known := service.graphProbeResult(fakeNVIDIA, operation); !known || !result.At.Equal(keptAt) {
			t.Errorf("%s H.264 result after a refresh during playback = %+v (known %t); want the result from %s",
				operation, result, known, keptAt)
		}
	}
}

func TestAReprobeReportsRecoveryOnlyAfterKeepingNewProbes(t *testing.T) {
	ctx := context.Background()
	breaker := hardwarestall.New(0)
	service, planner := newTwoDeviceService(t, Config{HardwareStall: breaker})
	planner.devices = []Capability{fakeIntel}
	device := hardwarestall.DeviceKey(fakeIntel.Backend, fakeIntel.RuntimeSelector)
	fake := &fakeProber{}
	prober := fake.install(t, service)
	if probed, failed := service.probeDevice(ctx, planner.devices); probed == 0 || failed != 0 {
		t.Fatalf("previous probes = %d probed, %d failed; want passing results", probed, failed)
	}

	run := prober.run
	prober.run = func(ctx context.Context, generator ffmpegGenerator, operation hwgraph.Operation,
		work graphWorkload, directory string) error {
		if operation == hwgraph.PlaybackTranscode {
			return errProbeAdmission
		}
		return run(ctx, generator, operation, work, directory)
	}
	if err := service.ReprobeDevices(ctx); err != nil {
		t.Fatal(err)
	}
	prober.warming.Wait()
	if breaker.DeviceRecovered(device) {
		t.Error("a refresh with a refused probe reported recovery from the previous results")
	}

	prober.run = run
	if err := service.ReprobeDevices(ctx); err != nil {
		t.Fatal(err)
	}
	prober.warming.Wait()
	if !breaker.DeviceRecovered(device) {
		t.Error("a complete refresh with passing probes did not report recovery")
	}
}

func TestRecoveryWithNoPriorPassKeepsOnlyAnUninterruptedRefresh(t *testing.T) {
	for _, test := range []struct {
		name    string
		overlap bool
	}{
		{name: "idle refresh"},
		{name: "playback overlaps", overlap: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			breaker := hardwarestall.New(0)
			service, planner := newTwoDeviceService(t, Config{HardwareStall: breaker})
			planner.devices = []Capability{fakeNVIDIA}
			device := hardwarestall.DeviceKey(fakeNVIDIA.Backend, fakeNVIDIA.RuntimeSelector)
			fake := &fakeProber{fail: map[string]bool{"nvidia/playback_transcode": true}}
			prober := fake.install(t, service)
			now := time.Unix(1, 0)
			prober.now = func() time.Time { return now }
			if service.graphProbePassed(ctx, fakeNVIDIA, hwgraph.PlaybackTranscode, true) {
				t.Fatal("setup: the previous H.264 probe should have failed")
			}
			previousH264, _ := service.graphProbeResult(fakeNVIDIA, hwgraph.PlaybackTranscode)
			previousHEVC := GraphProbe{Passed: true, HEVCClass: hwgraph.HEVC4K, At: now, EncodeMode: hwgraph.DefaultEncodeMode}
			for _, operation := range hevcPlaybackOperations {
				key := graphProbeKeyFor(planner.digest, fakeNVIDIA, operation, transcode.CodecHEVC)
				prober.replaceDevice([]string{key}, map[string]GraphProbe{key: previousHEVC})
			}

			now = now.Add(time.Second)
			delete(fake.fail, "nvidia/playback_transcode")
			run := prober.run
			prober.run = func(ctx context.Context, generator ffmpegGenerator, operation hwgraph.Operation,
				work graphWorkload, directory string) error {
				if test.overlap && operation == hwgraph.PlaybackTranscode && generator.outputCodec != transcode.CodecHEVC {
					breaker.BeginHardwareRun(device)()
				}
				return run(ctx, generator, operation, work, directory)
			}

			if recovered := service.checkDeviceRecovered(device); recovered == test.overlap {
				t.Errorf("recovered = %t; playback overlapped = %t", recovered, test.overlap)
			}
			h264, known := service.graphProbeResult(fakeNVIDIA, hwgraph.PlaybackTranscode)
			if test.overlap {
				if !known || !reflect.DeepEqual(h264, previousH264) {
					t.Errorf("H.264 result after playback overlap = %+v (known %t), want the old failure", h264, known)
				}
			} else if !known || !h264.Passed || !h264.At.Equal(now) {
				t.Errorf("H.264 result after idle recovery = %+v (known %t), want a fresh pass", h264, known)
			}
			for _, operation := range hevcPlaybackOperations {
				if runs := fake.count("nvidia/" + string(operation) + "/hevc"); runs != 0 {
					t.Errorf("%s ran %d HEVC probes during cooldown recovery", operation, runs)
				}
				hevc, known := service.graphProbeResultFor(fakeNVIDIA, operation, transcode.CodecHEVC)
				if !known || !reflect.DeepEqual(hevc, previousHEVC) {
					t.Errorf("%s HEVC result changed during recovery: %+v (known %t)", operation, hevc, known)
				}
			}
		})
	}
}

// An HEVC probe that records nothing must not block recovery: HEVC never counts toward health.
func TestARefusedHEVCProbeDoesNotWithholdRecovery(t *testing.T) {
	ctx := context.Background()
	breaker := hardwarestall.New(0)
	service, planner := newTwoDeviceService(t, Config{HardwareStall: breaker})
	planner.devices = []Capability{fakeIntel}
	device := hardwarestall.DeviceKey(fakeIntel.Backend, fakeIntel.RuntimeSelector)
	fake := &fakeProber{}
	prober := fake.install(t, service)
	if probed, failed := service.probeDevice(ctx, planner.devices); probed == 0 || failed != 0 {
		t.Fatalf("previous probes = %d probed, %d failed; want passing results", probed, failed)
	}
	run := prober.run
	prober.run = func(ctx context.Context, generator ffmpegGenerator, operation hwgraph.Operation,
		work graphWorkload, directory string) error {
		if generator.outputCodec == transcode.CodecHEVC {
			return errProbeAdmission
		}
		return run(ctx, generator, operation, work, directory)
	}
	if err := service.ReprobeDevices(ctx); err != nil {
		t.Fatal(err)
	}
	prober.warming.Wait()
	if !breaker.DeviceRecovered(device) {
		t.Error("a refused HEVC probe withheld recovery from passing H.264 probes")
	}
}

type playbackDuringBuildPlanner struct {
	*twoDevicePlanner
	onBuild func()
}

func (planner playbackDuringBuildPlanner) GraphBuild() (hwgraph.Build, string) {
	planner.onBuild()
	return planner.twoDevicePlanner.GraphBuild()
}

func TestAReprobeRetainsResultsWhenPlaybackFinishesBeforeProbing(t *testing.T) {
	breaker := hardwarestall.New(0)
	service, planner := newTwoDeviceService(t, Config{HardwareStall: breaker})
	planner.devices = []Capability{fakeIntel}
	device := hardwarestall.DeviceKey(fakeIntel.Backend, fakeIntel.RuntimeSelector)
	fake := &fakeProber{}
	prober := fake.install(t, service)
	previous := GraphProbe{Passed: true, EncodeMode: "low_power_on", At: time.Unix(1, 0)}
	prober.results[graphProbeKey(planner.digest, fakeIntel, hwgraph.PlaybackTranscode)] = previous
	buildReads := 0
	service.planner = playbackDuringBuildPlanner{twoDevicePlanner: planner, onBuild: func() {
		buildReads++
		if buildReads == 2 {
			// Playback finishes during refresh setup, after the idle check.
			breaker.BeginHardwareRun(device)()
		}
	}}

	if err := service.ReprobeDevices(context.Background()); err != nil {
		t.Fatal(err)
	}
	prober.warming.Wait()
	if fake.count("vaapi/playback_transcode") == 0 {
		t.Fatal("the playback graph was not re-probed")
	}
	if result, known := service.graphProbeResult(fakeIntel, hwgraph.PlaybackTranscode); !known || !result.At.Equal(previous.At) {
		t.Errorf("playback probe after the refresh = %+v (known %t); want the previous result", result, known)
	}
}

type failingHardwareSensor struct {
	twoDevicePlanner
	err error
}

func (planner *failingHardwareSensor) SensedDevices(ctx context.Context) ([]Capability, error) {
	if planner.err != nil {
		return nil, planner.err
	}
	return planner.twoDevicePlanner.SensedDevices(ctx)
}

type hardwareWatchInventoryStore struct {
	memoryInventoryStore
	saves int
}

func (store *hardwareWatchInventoryStore) SaveGPUDeviceInventory(ctx context.Context, devices map[string]storage.GPUDeviceSighting) error {
	store.saves++
	return store.memoryInventoryStore.SaveGPUDeviceInventory(ctx, devices)
}

func TestAHardwarePassKeepsTheLastGPUsWhenSensingFails(t *testing.T) {
	ctx := context.Background()
	planner := &failingHardwareSensor{
		twoDevicePlanner: twoDevicePlanner{devices: []Capability{fakeIntel}, digest: "d1"},
	}
	store := &hardwareWatchInventoryStore{}
	service := &Service{planner: planner, inventory: &deviceInventory{store: store}}
	fake := &fakeProber{}
	fake.install(t, service)
	previous := service.hardwarePass(ctx, hardwareSnapshot{})
	clear(fake.runs)
	planner.err = errors.New("sensing unavailable")

	snapshot := service.hardwarePass(ctx, previous)
	if !maps.Equal(snapshot.devices, previous.devices) || snapshot.digest != previous.digest {
		t.Errorf("snapshot after failed sensing = %+v; want %+v", snapshot, previous)
	}
	if store.saves != 1 {
		t.Errorf("inventory was saved %d times; want only the initial observation", store.saves)
	}
	if len(fake.runs) != 0 {
		t.Errorf("probes ran on a failed pass: %v", fake.runs)
	}

	planner.err = nil
	service.hardwarePass(ctx, snapshot)
	if len(fake.runs) != 0 {
		t.Errorf("unchanged GPU was probed when sensing resumed: %v", fake.runs)
	}
}

func TestLostDevicesReturnsTheSensingError(t *testing.T) {
	ctx := context.Background()
	sensingError := errors.New("sensing unavailable")
	service := &Service{
		planner:   &failingHardwareSensor{err: sensingError},
		inventory: &deviceInventory{},
	}
	service.inventory.observe(ctx, map[string]string{"gpu-a": "nvidia"}, time.Unix(1, 0))

	lost, err := service.LostDevices(ctx)
	if !errors.Is(err, sensingError) || len(lost) != 0 {
		t.Fatalf("LostDevices = %v, %v; want no devices and %v", lost, err, sensingError)
	}
}

func TestPlaybackProbeInventoryRefreshesAcrossHotplug(t *testing.T) {
	ctx := t.Context()
	service, planner := newTwoDeviceService(t, Config{
		HardwareStall: hardwarestall.New(0), BackgroundDevice: hwgraph.DeviceSelector{Backend: hwgraph.Software},
		PlaybackProbeWatchInterval: time.Second,
	})
	prober := (&fakeProber{}).install(t, service)
	planner.build = hwgraph.AnyBuild
	planner.devices = []Capability{fakeIntel, fakeNVIDIA}

	assertNVIDIA := func(present bool, h264, hevc hwgraph.ProbeState, class hwgraph.HEVCClass) {
		t.Helper()
		devices := service.PlaybackProbeDevices()
		wantDevices := 1
		if present {
			wantDevices++
		}
		if len(devices) != wantDevices {
			t.Fatalf("inventory has %d encoders, want %d: %+v", len(devices), wantDevices, devices)
		}
		for _, device := range devices {
			if device.Capability.DeviceID != fakeNVIDIA.DeviceID {
				continue
			}
			if device.H264.State != h264 || device.HEVC.State != hevc || device.HEVC.HEVCClass != class {
				t.Errorf("NVIDIA proof: H.264 = %+v, HEVC = %+v, want %q and %q %v", device.H264, device.HEVC, h264, hevc, class)
			}
			return
		}
		if present {
			t.Fatal("inventory is missing the NVIDIA GPU")
		}
	}

	previous := service.hardwarePass(ctx, hardwareSnapshot{})
	assertNVIDIA(true, hwgraph.ProbeProven, hwgraph.ProbeProven, hwgraph.HEVC8K)
	planner.devices = []Capability{fakeIntel}
	previous = service.hardwarePass(ctx, previous)
	assertNVIDIA(false, "", "", hwgraph.HEVCNone)

	started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	run := prober.run
	prober.run = func(ctx context.Context, generator ffmpegGenerator, operation hwgraph.Operation, work graphWorkload, directory string) error {
		if generator.device == fakeNVIDIA.RuntimeSelector && generator.outputCodec != transcode.CodecHEVC && operation == hwgraph.PlaybackTranscode {
			close(started)
			<-release
		}
		if generator.device == fakeNVIDIA.RuntimeSelector && generator.outputCodec == transcode.CodecHEVC && work.transcodeBoxW > 4096 {
			return errors.New("below real time at 8K")
		}
		return run(ctx, generator, operation, work, directory)
	}
	planner.devices = []Capability{fakeIntel, fakeNVIDIA}
	go func() {
		defer close(done)
		service.hardwarePass(ctx, previous)
	}()
	defer func() {
		unblock()
		<-done
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("returning GPU did not start a new probe")
	}
	assertNVIDIA(true, hwgraph.ProbeProbing, hwgraph.ProbeProbing, hwgraph.HEVCNone)
	unblock()
	<-done
	assertNVIDIA(true, hwgraph.ProbeProven, hwgraph.ProbeProven, hwgraph.HEVC4K)
}

func TestPlaybackProbeWatchRetriesFailedEncoderAfterCooldown(t *testing.T) {
	service, planner := newTwoDeviceService(t, Config{
		HardwareStall: hardwarestall.New(0), BackgroundDevice: hwgraph.DeviceSelector{Backend: hwgraph.Software},
		PlaybackProbeWatchInterval: time.Second,
	})
	planner.devices = []Capability{fakeNVIDIA}
	failures := map[string]bool{"nvidia/playback_transcode": true}
	prober := (&fakeProber{fail: failures}).install(t, service)
	now := time.Unix(1_000, 0)
	prober.now = func() time.Time { return now }
	checkState := func(want hwgraph.ProbeState) {
		t.Helper()
		devices := service.PlaybackProbeDevices()
		if len(devices) != 1 || devices[0].H264.State != want {
			t.Fatalf("encoder proof = %+v, want %s", devices, want)
		}
	}

	previous := service.hardwarePass(t.Context(), hardwareSnapshot{})
	checkState(hwgraph.ProbeFailed)
	clear(failures)
	now = now.Add(graphProbeRetryAfter - time.Second)
	previous = service.hardwarePass(t.Context(), previous)
	checkState(hwgraph.ProbeFailed)
	now = now.Add(time.Second)
	service.hardwarePass(t.Context(), previous)
	checkState(hwgraph.ProbeProven)
}
