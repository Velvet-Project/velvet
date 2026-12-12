package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/generatedassets"
	"github.com/Velvet-Project/velvet-server/internal/processing"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// policyRepository serves only the generated-asset read that lane selection
// needs; any other repository call panics, proving planning runs no work.
type policyRepository struct {
	Repository
	assets map[string]storage.GeneratedAsset
}

func (repository policyRepository) GetGeneratedAsset(_ context.Context, _ string, assetID string) (storage.GeneratedAsset, error) {
	asset, ok := repository.assets[assetID]
	if !ok {
		return storage.GeneratedAsset{}, storage.ErrGeneratedAssetNotFound
	}
	return asset, nil
}

func runnerName(run jobRunner) string {
	name := runtime.FuncForPC(reflect.ValueOf(run).Pointer()).Name()
	return name[strings.LastIndex(name, ".")+1:]
}

func requestJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func TestJobPolicyPlansEachJobTypeWithoutRunningIt(t *testing.T) {
	service, err := New(policyRepository{assets: map[string]storage.GeneratedAsset{
		"background-preview": {ID: "background-preview", Type: string(storage.SeekAssetPreview)},
		"fingerprint":        {ID: "fingerprint", Type: string(storage.SeekAssetFingerprint)},
		"sprite":             {ID: "sprite", Type: string(storage.SeekAssetSprite)},
		"legacy-thumbnail":   {ID: "legacy-thumbnail", Type: "thumbnail", Parameters: json.RawMessage(`{}`)},
		"provider-cover":     {ID: "provider-cover", Type: "thumbnail", Parameters: json.RawMessage(`{"recipeVersion":"provider-scene-cover-v1"}`)},
		"recipe-thumbnail":   {ID: "recipe-thumbnail", Type: "thumbnail", Parameters: json.RawMessage(`{"recipeVersion":"v2"}`)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	asset := func(id string, interactive bool) json.RawMessage {
		return requestJSON(t, map[string]any{"assetId": id, "interactive": interactive})
	}
	tests := []struct {
		name      string
		job       storage.Job
		lane      workerLane
		lease     time.Duration
		admission admissionRule
		work      processing.Work
		runner    string
	}{
		{name: "synthetic media", job: storage.Job{Type: storage.JobTypeSyntheticMedia},
			lane: laneGeneral, lease: leaseDuration, runner: "runSynthetic"},
		{name: "assisted apply", job: storage.Job{Type: storage.JobTypeAssistedApply},
			lane: laneGeneral, lease: leaseDuration, runner: "runAssistedApply"},
		{name: "extension task", job: storage.Job{Type: storage.JobTypeExtensionTask},
			lane: laneGeneral, lease: generatedAssetLeaseDuration, runner: "runExtensionTask"},
		{name: "background path scan", job: storage.Job{Type: storage.JobTypePathScan,
			RequestJSON: requestJSON(t, pathScanRequest{Path: "/media/a.mp4"})},
			lane: laneGeneral, lease: generatedAssetLeaseDuration, admission: admitWhenResourcesAllow, work: processing.Gate, runner: "runPathScan"},
		{name: "interactive path scan", job: storage.Job{Type: storage.JobTypePathScan,
			RequestJSON: requestJSON(t, pathScanRequest{Path: "/media/a.mp4", Interactive: true})},
			lane: laneInteractiveAsset, lease: generatedAssetLeaseDuration, runner: "runPathScan"},
		{name: "scheduled metadata refresh", job: storage.Job{Type: storage.JobTypeMetadataProvider,
			RequestJSON: requestJSON(t, metadataProviderRequest{ProviderID: "p", EntityID: "e", Actor: "system:scheduler"})},
			lane: laneMetadata, lease: generatedAssetLeaseDuration, admission: admitThroughDiskStall, work: processing.Metadata, runner: "runMetadataProvider"},
		{name: "background metadata request", job: storage.Job{Type: storage.JobTypeMetadataProvider,
			RequestJSON: requestJSON(t, metadataProviderRequest{ProviderID: "p", EntityID: "e", Actor: "admin", Background: true})},
			lane: laneMetadata, lease: generatedAssetLeaseDuration, admission: admitThroughDiskStall, work: processing.Metadata, runner: "runMetadataProvider"},
		{name: "scheduled performer refresh", job: storage.Job{Type: storage.JobTypeMetadataProvider,
			RequestJSON: requestJSON(t, metadataProviderRequest{ProviderID: "p", EntityID: "e", Actor: "system:metadata-refresh", Kind: "performer"})},
			lane: lanePeople, lease: generatedAssetLeaseDuration, admission: admitThroughDiskStall, work: processing.Metadata, runner: "runMetadataProvider"},
		{name: "scheduled studio refresh", job: storage.Job{Type: storage.JobTypeMetadataProvider,
			RequestJSON: requestJSON(t, metadataProviderRequest{ProviderID: "p", EntityID: "e", Actor: "system:metadata-refresh", Kind: "studio"})},
			lane: lanePeople, lease: generatedAssetLeaseDuration, admission: admitThroughDiskStall, work: processing.Metadata, runner: "runMetadataProvider"},
		{name: "scheduled scene discovery", job: storage.Job{Type: storage.JobTypeMetadataProvider,
			RequestJSON: requestJSON(t, metadataProviderRequest{ProviderID: "p", EntityID: "e", Actor: "system:stash-migration-discovery", Kind: "scene"})},
			lane: laneMetadata, lease: generatedAssetLeaseDuration, admission: admitThroughDiskStall, work: processing.Metadata, runner: "runMetadataProvider"},
		{name: "operator performer search", job: storage.Job{Type: storage.JobTypeMetadataProvider,
			RequestJSON: requestJSON(t, metadataProviderRequest{ProviderID: "p", EntityID: "e", Actor: "admin", Kind: "performer"})},
			lane: laneInteractiveMetadata, lease: generatedAssetLeaseDuration, runner: "runMetadataProvider"},
		{name: "operator metadata search", job: storage.Job{Type: storage.JobTypeMetadataProvider,
			RequestJSON: requestJSON(t, metadataProviderRequest{ProviderID: "p", EntityID: "e", Actor: "system:x", SearchQuery: "title"})},
			lane: laneInteractiveMetadata, lease: generatedAssetLeaseDuration, runner: "runMetadataProvider"},
		{name: "background generated asset", job: storage.Job{Type: storage.JobTypeGeneratedAsset,
			RequestJSON: asset("background-preview", false)},
			lane: laneGeneratedAsset, lease: generatedAssetLeaseDuration,
			admission: admitWhenResourcesAllow, work: processing.Generation, runner: "runGeneratedAsset"},
		{name: "background provider cover", job: storage.Job{Type: storage.JobTypeGeneratedAsset, RequestJSON: asset("provider-cover", false)},
			lane: laneProviderArtwork, lease: generatedAssetLeaseDuration, admission: admitWhenResourcesAllow, work: processing.Generation, runner: "runGeneratedAsset"},
		{name: "interactive provider cover", job: storage.Job{Type: storage.JobTypeGeneratedAsset, RequestJSON: asset("provider-cover", true)},
			lane: laneInteractiveProviderArtwork, lease: generatedAssetLeaseDuration, runner: "runGeneratedAsset"},
		{name: "recipe thumbnail", job: storage.Job{Type: storage.JobTypeGeneratedAsset,
			RequestJSON: asset("recipe-thumbnail", false)},
			lane: laneGeneratedAsset, lease: generatedAssetLeaseDuration,
			admission: admitWhenResourcesAllow, work: processing.Generation, runner: "runGeneratedAsset"},
		{name: "fingerprint asset", job: storage.Job{Type: storage.JobTypeGeneratedAsset,
			RequestJSON: asset("fingerprint", false)},
			lane: laneFingerprint, lease: generatedAssetLeaseDuration,
			admission: admitWhenResourcesAllow, work: processing.Fingerprinting, runner: "runGeneratedAsset"},
		{name: "background sprite", job: storage.Job{Type: storage.JobTypeGeneratedAsset,
			RequestJSON: asset("sprite", false)},
			lane: laneSprite, lease: generatedAssetLeaseDuration,
			admission: admitWhenResourcesAllow, work: processing.Generation, runner: "runGeneratedAsset"},
		{name: "interactive generated asset", job: storage.Job{Type: storage.JobTypeGeneratedAsset,
			RequestJSON: asset("fingerprint", true)},
			lane: laneInteractiveAsset, lease: generatedAssetLeaseDuration, runner: "runGeneratedAsset"},
		{name: "legacy thumbnail without recipe", job: storage.Job{Type: storage.JobTypeGeneratedAsset,
			RequestJSON: asset("legacy-thumbnail", false)},
			lane: laneInteractiveAsset, lease: generatedAssetLeaseDuration, runner: "runGeneratedAsset"},
		{name: "generated asset without a readable asset", job: storage.Job{Type: storage.JobTypeGeneratedAsset,
			RequestJSON: asset("missing", false)},
			lane: laneGeneratedAsset, lease: generatedAssetLeaseDuration,
			admission: admitWhenResourcesAllow, work: processing.Generation, runner: "runGeneratedAsset"},
		{name: "vr reclassification", job: storage.Job{Type: storage.JobTypeVRReclassification},
			lane: laneGeneral, lease: generatedAssetLeaseDuration, admission: admitWhenResourcesAllow,
			runner: "runVRReclassification"},
		{name: "performer identity backfill", job: storage.Job{Type: storage.JobTypePerformerIdentityBackfill},
			lane: laneGeneral, lease: generatedAssetLeaseDuration, admission: admitWhenResourcesAllow,
			runner: "runPerformerIdentityBackfill"},
		{name: "undeclared type falls back to synthetic", job: storage.Job{Type: storage.JobTypeLibraryScan},
			lane: laneGeneral, lease: leaseDuration, runner: "runSynthetic"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			plan := service.planRun(context.Background(), test.job)
			if plan.lane != test.lane || plan.lease != test.lease ||
				plan.admission != test.admission || plan.work != test.work || runnerName(plan.run) != test.runner {
				t.Fatalf("plan = lane %d lease %s admission %d work %s runner %s",
					plan.lane, plan.lease, plan.admission, plan.work, runnerName(plan.run))
			}
		})
	}
}

func TestJobPolicyDeclaresRecoveryAndLaunchRulesPerType(t *testing.T) {
	recovered := make([]storage.JobType, 0)
	for _, policy := range jobPolicies {
		if policy.recoverByType {
			recovered = append(recovered, policy.jobType)
		}
	}
	want := []storage.JobType{storage.JobTypeSyntheticMedia, storage.JobTypePathScan, storage.JobTypeAssistedApply,
		storage.JobTypeMetadataProvider, storage.JobTypeExtensionTask, storage.JobTypeFingerprintBackfill,
		storage.JobTypeFingerprintRetry, storage.JobTypeVRReclassification}
	if !reflect.DeepEqual(recovered, want) {
		t.Fatalf("recovered by type = %v, want %v (generated assets recover per lane)", recovered, want)
	}
	for _, policy := range jobPolicies {
		if policy.relaunchQueued != (policy.jobType == storage.JobTypeGeneratedAsset) {
			t.Fatalf("%s relaunchQueued = %t", policy.jobType, policy.relaunchQueued)
		}
	}
}

func TestWorkerLanesMapToTheirPools(t *testing.T) {
	service, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	for lane, pool := range map[workerLane]chan struct{}{
		laneGeneral: service.workers, laneMetadata: service.metadataWorkers,
		laneInteractiveMetadata: service.interactiveMetadataWorkers, laneGeneratedAsset: service.generatedAssetWorkers,
		laneFingerprint: service.fingerprintWorkers, laneInteractiveAsset: service.interactiveAssetWorkers,
		laneProviderArtwork: service.artworkWorkers, laneInteractiveProviderArtwork: service.interactiveArtworkWorkers,
		laneSprite: service.spriteWorkers, lanePeople: service.peopleMetadataWorkers,
		laneStereoPreview: service.stereoPreviewWorkers,
	} {
		if service.workerPool(lane) != pool {
			t.Fatalf("lane %d does not use its pool", lane)
		}
	}
}

func TestAdmitLaunchesOnlyWhatThePolicyAllows(t *testing.T) {
	newService := func(t *testing.T) *Service {
		t.Helper()
		service, err := New(policyRepository{})
		if err != nil {
			t.Fatal(err)
		}
		// Hold every slot so a launched job waits in its pool and runs no work.
		for _, pool := range []chan struct{}{service.workers, service.generatedAssetWorkers} {
			for len(pool) < cap(pool) {
				pool <- struct{}{}
			}
		}
		t.Cleanup(func() {
			if err := service.Close(); err != nil {
				t.Errorf("close: %v", err)
			}
		})
		return service
	}
	launched := func(service *Service, jobID string) bool {
		service.mutex.Lock()
		defer service.mutex.Unlock()
		_, ok := service.active[jobID]
		return ok
	}
	tests := []struct {
		name    string
		job     storage.Job
		created bool
		err     error
		launch  bool
	}{
		{name: "new job", job: storage.Job{ID: "new", Type: storage.JobTypeSyntheticMedia, Status: storage.JobQueued},
			created: true, launch: true},
		{name: "repeated queued job", job: storage.Job{ID: "repeat", Type: storage.JobTypeMetadataProvider,
			Status: storage.JobQueued}},
		{name: "repeated queued generated asset", job: storage.Job{ID: "asset", Type: storage.JobTypeGeneratedAsset,
			Status: storage.JobQueued}, launch: true},
		{name: "repeated running generated asset", job: storage.Job{ID: "running", Type: storage.JobTypeGeneratedAsset,
			Status: storage.JobRunning}},
		{name: "request error", job: storage.Job{ID: "failed", Type: storage.JobTypeSyntheticMedia, Status: storage.JobQueued},
			created: true, err: storage.ErrInvalidJob},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			service := newService(t)
			job, created, err := service.admit(func() (storage.Job, bool, error) { return test.job, test.created, test.err })
			if !errors.Is(err, test.err) || job.ID != test.job.ID || created != test.created {
				t.Fatalf("admit = %#v, %t, %v", job, created, err)
			}
			if got := launched(service, test.job.ID); got != test.launch {
				t.Fatalf("launched = %t, want %t", got, test.launch)
			}
		})
	}
	t.Run("closed service", func(t *testing.T) {
		service := newService(t)
		service.admission.Lock()
		service.closed = true
		service.admission.Unlock()
		called := false
		_, _, err := service.admit(func() (storage.Job, bool, error) { called = true; return storage.Job{}, true, nil })
		if !errors.Is(err, ErrServiceClosed) || called {
			t.Fatalf("closed admission = %v, request called %t", err, called)
		}
	})
}

type fingerprintHardwareRunner struct {
	GeneratedAssetRunner
	ready bool
}

func (runner fingerprintHardwareRunner) FingerprintHardwareReady(context.Context) bool {
	return runner.ready
}

func (fingerprintHardwareRunner) SensedPlaybackEncoder(context.Context) (generatedassets.Capability, bool, error) {
	return generatedassets.Capability{}, false, nil
}

func (fingerprintHardwareRunner) RecordCapabilityResult(string, bool) {}

func TestFingerprintLaneAddsAWorkerOnlyWhileHardwareDecodes(t *testing.T) {
	service, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	if cap(service.fingerprintWorkers) != 2 || cap(service.softwareFingerprintWorkers) != 1 {
		t.Fatalf("fingerprint pools = %d/%d, want 2 with hardware and 1 software",
			cap(service.fingerprintWorkers), cap(service.softwareFingerprintWorkers))
	}
	ctx := context.Background()
	if gate := service.fingerprintSoftwareGate(ctx, laneFingerprint); gate != service.softwareFingerprintWorkers {
		t.Fatal("software fingerprinting without a runner is not limited to one worker")
	}
	service.SetGeneratedAssetRunner(fingerprintHardwareRunner{ready: false})
	if gate := service.fingerprintSoftwareGate(ctx, laneFingerprint); gate != service.softwareFingerprintWorkers {
		t.Fatal("software fingerprinting is not limited to one worker")
	}
	service.SetGeneratedAssetRunner(fingerprintHardwareRunner{ready: true})
	if gate := service.fingerprintSoftwareGate(ctx, laneFingerprint); gate != nil {
		t.Fatal("hardware fingerprinting is still limited to one worker")
	}
	if gate := service.fingerprintSoftwareGate(ctx, laneGeneratedAsset); gate != nil {
		t.Fatal("a non-fingerprint lane waits on the software fingerprint gate")
	}
}
