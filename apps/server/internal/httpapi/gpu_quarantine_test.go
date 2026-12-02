package httpapi_test

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/gpuid"
	"github.com/Velvet-Project/velvet-server/internal/gpuid/gpuidtest"
	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	jobservice "github.com/Velvet-Project/velvet-server/internal/jobs"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// TestGPUQuarantineListAndDecisionsAreAdministrative covers the API
// acceptance: one file's stall leaves the GPU running and is counted on the
// processing status; the administrator's list names the scene and file; a
// decision changes the running process at once and is audited; and only
// administrators see or decide any of it.
func TestGPUQuarantineListAndDecisionsAreAdministrative(t *testing.T) {
	db, library, scene := createHTTPCatalogFixture(t)
	ctx := context.Background()
	service, err := jobservice.New(db)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	locations, err := db.ListFileLocations(ctx, library.ID)
	if err != nil || len(locations) == 0 {
		t.Fatalf("locations = %v, %v", locations, err)
	}
	blob := locations[0].BlobID
	quarantine := hardwarestall.NewQuarantine(db)
	if err := quarantine.Load(ctx); err != nil {
		t.Fatal(err)
	}
	clock := time.Now()
	breaker := hardwarestall.New(30 * time.Minute)
	breaker.SetClock(func() time.Time { return clock })
	breaker.SetQuarantine(quarantine)
	admin := httpapi.NewTestHandler(t, httpapi.Dependencies{Identity: identityResolverStub{principal: httpapi.Principal{
		Kind: httpapi.PrincipalOIDCUser, Subject: "quarantine-admin", Roles: []string{"admin"}}},
		Audit: db, Jobs: service, JobRecords: db, HardwareStall: breaker, GPUQuarantine: db})
	viewer := httpapi.NewTestHandler(t, httpapi.Dependencies{Identity: identityResolverStub{principal: httpapi.Principal{
		Kind: httpapi.PrincipalOIDCUser, Subject: "quarantine-viewer", Roles: []string{"viewer"}}},
		Audit: db, Jobs: service, JobRecords: db, HardwareStall: breaker, GPUQuarantine: db})

	if breaker.Trip(hardwarestall.Stall{Source: hardwarestall.SourceGeneratedAssets, Device: "cuda:0",
		Trigger: hardwarestall.TriggerHardwareDecodeError, Operation: hardwarestall.OperationStereoPreview,
		Media: hardwarestall.Media{Codec: "hevc", Width: 8192, Height: 4096, BitDepth: 8, VR: true},
		File:  hardwarestall.File{BlobID: blob}}) {
		t.Fatal("one file's stall paused the device")
	}
	quarantine.Wait()
	status := performJSONRequest(t, admin.Routes(), http.MethodGet, "/api/v1/processing", nil, http.StatusOK)
	stall := status["hardwareStall"].(map[string]any)
	if len(stall["pausedDevices"].([]any)) != 0 || stall["quarantinedFiles"] != float64(1) ||
		stall["quarantineAwaitingReview"] != float64(1) {
		t.Fatalf("hardware stall = %#v", stall)
	}

	list := performJSONRequest(t, admin.Routes(), http.MethodGet, "/api/v1/admin/gpu-quarantine", nil, http.StatusOK)
	items := list["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("list = %#v", list)
	}
	item := items[0].(map[string]any)
	if item["blobId"] != blob || item["sceneId"] != scene.ID || item["sceneTitle"] != "HTTP scene" ||
		item["fileName"] != "scene.mp4" || item["sourceClass"] != "hevc-8bit-beyond_uhd-vr" ||
		item["operation"] != "stereo_preview" || item["device"] != "cuda:0" || item["stalls"] != float64(1) ||
		item["decision"] != "pending" {
		t.Fatalf("item = %#v", item)
	}
	performJSONRequest(t, viewer.Routes(), http.MethodGet, "/api/v1/admin/gpu-quarantine", nil, http.StatusForbidden)
	performJSONRequest(t, viewer.Routes(), http.MethodPost, "/api/v1/admin/gpu-quarantine/decisions",
		map[string]any{"blobIds": []string{blob}, "decision": "allow_gpu"}, http.StatusForbidden)
	for _, invalid := range []map[string]any{
		{"blobIds": []string{blob}, "decision": "pending"},
		{"blobIds": []string{}, "decision": "keep_cpu"},
	} {
		performJSONRequest(t, admin.Routes(), http.MethodPost, "/api/v1/admin/gpu-quarantine/decisions", invalid,
			http.StatusBadRequest)
	}
	if !breaker.FileExcluded(blob) {
		t.Fatal("a refused decision released the file")
	}

	decided := performJSONRequest(t, admin.Routes(), http.MethodPost, "/api/v1/admin/gpu-quarantine/decisions",
		map[string]any{"blobIds": []string{blob}, "decision": "allow_gpu"}, http.StatusOK)
	if changed := decided["changed"].([]any); len(changed) != 1 || changed[0] != blob ||
		decided["quarantinedFiles"] != float64(0) {
		t.Fatalf("decision = %#v", decided)
	}
	if breaker.FileExcluded(blob) {
		t.Fatal("allow GPU did not reach the running process")
	}
	events, err := db.ListAuthorizationAuditEvents(ctx, 20)
	if err != nil {
		t.Fatal(err)
	}
	audited := false
	for _, event := range events {
		if event.Action == "processing.gpu_quarantine.allow_gpu" && event.Target == "gpu_file:"+blob+":allow_gpu" {
			audited = true
		}
	}
	if !audited {
		t.Fatalf("the decision was not audited: %+v", events)
	}

	// Three different files stalling on one device: the GPU was failing,
	// and the status says how many files wait for it to recover. They are
	// real catalog files: the store drops a stall of a file it does not hold,
	// and the mirror with it.
	sources, err := db.ListLibrarySourcesByLibrary(ctx, library.ID)
	if err != nil || len(sources) == 0 {
		t.Fatalf("sources = %v, %v", sources, err)
	}
	now := time.Now().UTC()
	if err := db.CommitObservedFiles(ctx, []storage.ObservedFile{
		{LibraryID: library.ID, SourceID: sources[0].ID, RelativePath: "two.mp4", SHA256: strings.Repeat("2", 64),
			Size: 42, ModifiedAt: now, ObservedAt: now},
		{LibraryID: library.ID, SourceID: sources[0].ID, RelativePath: "three.mp4", SHA256: strings.Repeat("3", 64),
			Size: 42, ModifiedAt: now, ObservedAt: now}}); err != nil {
		t.Fatal(err)
	}
	others, err := db.ListFileLocations(ctx, library.ID)
	if err != nil || len(others) != 3 {
		t.Fatalf("locations = %v, %v", others, err)
	}
	files := []string{blob}
	for _, location := range others {
		if location.BlobID != blob {
			files = append(files, location.BlobID)
		}
	}
	for _, file := range files {
		breaker.Trip(hardwarestall.Stall{Source: hardwarestall.SourceGeneratedAssets, Device: "cuda:0",
			Trigger: hardwarestall.TriggerHardwareDecodeError, Operation: hardwarestall.OperationPreview,
			File: hardwarestall.File{BlobID: file}})
	}
	quarantine.Wait()
	status = performJSONRequest(t, admin.Routes(), http.MethodGet, "/api/v1/processing", nil, http.StatusOK)
	stall = status["hardwareStall"].(map[string]any)
	if len(stall["pausedDevices"].([]any)) != 1 || stall["quarantineGpuFailing"] != float64(3) ||
		stall["quarantineAwaitingReview"] != float64(0) {
		t.Fatalf("hardware stall after the device failed = %#v", stall)
	}
	list = performJSONRequest(t, admin.Routes(), http.MethodGet, "/api/v1/admin/gpu-quarantine", nil, http.StatusOK)
	items = list["items"].([]any)
	if len(items) != 3 {
		t.Fatalf("list after the device failed = %#v", list)
	}
	for _, item := range items {
		if entry := item.(map[string]any); entry["decision"] != "gpu_failing" || entry["gpuRecovered"] != nil {
			t.Fatalf("list after the device failed = %#v", list)
		}
	}
	// The cooldown ends and the device's probes pass: the files stay listed,
	// and the list says their GPU has recovered since.
	clock = clock.Add(31 * time.Minute)
	if breaker.Open("cuda:0") || !breaker.DeviceProbesPassed("cuda:0", breaker.Generation("cuda:0")) {
		t.Fatal("the device did not recover after its cooldown")
	}
	list = performJSONRequest(t, admin.Routes(), http.MethodGet, "/api/v1/admin/gpu-quarantine", nil, http.StatusOK)
	items = list["items"].([]any)
	if len(items) != 3 {
		t.Fatalf("list after the device recovered = %#v", list)
	}
	for _, item := range items {
		if entry := item.(map[string]any); entry["decision"] != "gpu_failing" || entry["gpuRecovered"] != true {
			t.Fatalf("list after the device recovered = %#v", list)
		}
	}
}

// TestGPUQuarantineListPagesAndFilters: the list is reached a page at a
// time with an opaque cursor and narrowed by decision, and
// a limit, decision or cursor it does not know is refused.
func TestGPUQuarantineListPagesAndFilters(t *testing.T) {
	db, library, _ := createHTTPCatalogFixture(t)
	ctx := context.Background()
	sources, err := db.ListLibrarySourcesByLibrary(ctx, library.ID)
	if err != nil || len(sources) == 0 {
		t.Fatalf("sources = %v, %v", sources, err)
	}
	now := time.Now().UTC()
	if err := db.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID, SourceID: sources[0].ID,
		RelativePath: "second.mp4", SHA256: strings.Repeat("e", 64), Size: 42, ModifiedAt: now, ObservedAt: now}}); err != nil {
		t.Fatal(err)
	}
	locations, err := db.ListFileLocations(ctx, library.ID)
	if err != nil || len(locations) != 2 {
		t.Fatalf("locations = %v, %v", locations, err)
	}
	quarantine := hardwarestall.NewQuarantine(db)
	if err := quarantine.Load(ctx); err != nil {
		t.Fatal(err)
	}
	breaker := hardwarestall.New(0)
	breaker.SetQuarantine(quarantine)
	for _, location := range locations {
		breaker.Trip(hardwarestall.Stall{Source: hardwarestall.SourceGeneratedAssets, Device: "cuda:0",
			Trigger: hardwarestall.TriggerHardwareDecodeError, Operation: hardwarestall.OperationPreview,
			File: hardwarestall.File{BlobID: location.BlobID}})
	}
	quarantine.Wait()
	admin := httpapi.NewTestHandler(t, httpapi.Dependencies{Identity: identityResolverStub{principal: httpapi.Principal{
		Kind: httpapi.PrincipalOIDCUser, Subject: "quarantine-admin", Roles: []string{"admin"}}},
		Audit: db, JobRecords: db, HardwareStall: breaker, GPUQuarantine: db})
	first := performJSONRequest(t, admin.Routes(), http.MethodGet, "/api/v1/admin/gpu-quarantine?limit=1", nil,
		http.StatusOK)
	cursor, _ := first["nextCursor"].(string)
	if len(first["items"].([]any)) != 1 || cursor == "" || first["quarantinedFiles"] != float64(2) ||
		first["gpuFailing"] != float64(0) || first["keptOnCpu"] != float64(0) {
		t.Fatalf("first page = %#v", first)
	}
	second := performJSONRequest(t, admin.Routes(), http.MethodGet,
		"/api/v1/admin/gpu-quarantine?limit=1&cursor="+url.QueryEscape(cursor), nil, http.StatusOK)
	if items := second["items"].([]any); len(items) != 1 || second["nextCursor"] != nil ||
		items[0].(map[string]any)["blobId"] == first["items"].([]any)[0].(map[string]any)["blobId"] {
		t.Fatalf("second page = %#v", second)
	}
	if kept := performJSONRequest(t, admin.Routes(), http.MethodGet, "/api/v1/admin/gpu-quarantine?decision=keep_cpu",
		nil, http.StatusOK); len(kept["items"].([]any)) != 0 {
		t.Fatalf("kept filter = %#v", kept)
	}
	if pending := performJSONRequest(t, admin.Routes(), http.MethodGet, "/api/v1/admin/gpu-quarantine?decision=pending",
		nil, http.StatusOK); len(pending["items"].([]any)) != 2 {
		t.Fatalf("pending filter = %#v", pending)
	}
	for _, query := range []string{"limit=0", "limit=501", "decision=allow_gpu", "cursor=not-a-cursor"} {
		performJSONRequest(t, admin.Routes(), http.MethodGet, "/api/v1/admin/gpu-quarantine?"+query, nil,
			http.StatusBadRequest)
	}
}

// TestAStoredRenderNodeRowMatchesItsRecoveredGPU: a gpu_failing row written
// before stable keys names its render node; once that GPU recovers under its
// stable key, the list shows the stable key and says it recovered.
func TestAStoredRenderNodeRowMatchesItsRecoveredGPU(t *testing.T) {
	db, library, _ := createHTTPCatalogFixture(t)
	ctx := context.Background()
	sources, err := db.ListLibrarySourcesByLibrary(ctx, library.ID)
	if err != nil || len(sources) == 0 {
		t.Fatalf("sources = %v, %v", sources, err)
	}
	now := time.Now().UTC()
	if err := db.CommitObservedFiles(ctx, []storage.ObservedFile{
		{LibraryID: library.ID, SourceID: sources[0].ID, RelativePath: "two.mp4", SHA256: strings.Repeat("2", 64),
			Size: 42, ModifiedAt: now, ObservedAt: now},
		{LibraryID: library.ID, SourceID: sources[0].ID, RelativePath: "three.mp4", SHA256: strings.Repeat("3", 64),
			Size: 42, ModifiedAt: now, ObservedAt: now}}); err != nil {
		t.Fatal(err)
	}
	locations, err := db.ListFileLocations(ctx, library.ID)
	if err != nil || len(locations) != 3 {
		t.Fatalf("locations = %v, %v", locations, err)
	}
	// An older binary, with no stable keys, marks the files under the node.
	const node = "/dev/dri/renderD128"
	legacyQuarantine := hardwarestall.NewQuarantine(db)
	if err := legacyQuarantine.Load(ctx); err != nil {
		t.Fatal(err)
	}
	legacy := hardwarestall.New(30 * time.Minute)
	legacy.SetQuarantine(legacyQuarantine)
	for _, location := range locations {
		legacy.Trip(hardwarestall.Stall{Source: hardwarestall.SourceGeneratedAssets, Device: node,
			Trigger: hardwarestall.TriggerHardwareDecodeError, Operation: hardwarestall.OperationPreview,
			File: hardwarestall.File{BlobID: location.BlobID}})
	}
	legacyQuarantine.Wait()

	// This binary reads the same GPU's stable key, and the GPU recovers.
	root := t.TempDir()
	gpuidtest.DRM(t, root, "renderD128", "0000:00:02.0", "0x8086", "0xa780")
	t.Cleanup(gpuid.Use(gpuid.NewResolver(root)))
	stable := hardwarestall.DeviceKey("vaapi", node)
	if stable == node {
		t.Fatal("the fake GPU has no stable key")
	}
	quarantine := hardwarestall.NewQuarantine(db)
	if err := quarantine.Load(ctx); err != nil {
		t.Fatal(err)
	}
	clock := time.Now()
	breaker := hardwarestall.New(30 * time.Minute)
	breaker.SetClock(func() time.Time { return clock })
	breaker.SetQuarantine(quarantine)
	breaker.Trip(hardwarestall.Stall{Source: hardwarestall.SourceGeneratedAssets, Device: stable,
		Trigger: hardwarestall.TriggerProbeTimeout})
	clock = clock.Add(31 * time.Minute)
	if breaker.Open(stable) || !breaker.DeviceProbesPassed(stable, breaker.Generation(stable)) {
		t.Fatal("the device did not recover after its cooldown")
	}
	admin := httpapi.NewTestHandler(t, httpapi.Dependencies{Identity: identityResolverStub{principal: httpapi.Principal{
		Kind: httpapi.PrincipalOIDCUser, Subject: "quarantine-admin", Roles: []string{"admin"}}},
		Audit: db, JobRecords: db, HardwareStall: breaker, GPUQuarantine: db})
	list := performJSONRequest(t, admin.Routes(), http.MethodGet, "/api/v1/admin/gpu-quarantine", nil, http.StatusOK)
	items := list["items"].([]any)
	if len(items) != 3 {
		t.Fatalf("list = %#v", list)
	}
	for _, item := range items {
		if entry := item.(map[string]any); entry["decision"] != "gpu_failing" || entry["device"] != stable ||
			entry["gpuRecovered"] != true {
			t.Fatalf("list = %#v", list)
		}
	}
}

// unreadableQuarantineStore is a quarantine store whose list cannot be read.
type unreadableQuarantineStore struct{}

func (unreadableQuarantineStore) RecordGPUFileStall(context.Context, hardwarestall.FileStall) (hardwarestall.QuarantineEntry, error) {
	return hardwarestall.QuarantineEntry{}, errors.New("database unavailable")
}

func (unreadableQuarantineStore) GPUQuarantineState(context.Context) (map[string]hardwarestall.QuarantineEntry, int64, error) {
	return nil, 0, errors.New("database unavailable")
}

func (unreadableQuarantineStore) MarkGPUFailing(context.Context, []string, string, int64) (map[string]hardwarestall.QuarantineEntry, error) {
	return nil, errors.New("database unavailable")
}

// TestTheProcessingStatusSaysTheQuarantineListHasNotLoaded: while the list
// could not be loaded (fail closed) the processing status says
// so, so the activity panel can explain why every file runs in software.
func TestTheProcessingStatusSaysTheQuarantineListHasNotLoaded(t *testing.T) {
	db, _, _ := createHTTPCatalogFixture(t)
	service, err := jobservice.New(db)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	quarantine := hardwarestall.NewQuarantine(unreadableQuarantineStore{})
	_ = quarantine.Start(context.Background())
	defer quarantine.Shutdown()
	breaker := hardwarestall.New(0)
	breaker.SetQuarantine(quarantine)
	admin := httpapi.NewTestHandler(t, httpapi.Dependencies{Identity: identityResolverStub{principal: httpapi.Principal{
		Kind: httpapi.PrincipalOIDCUser, Subject: "quarantine-admin", Roles: []string{"admin"}}},
		Audit: db, Jobs: service, JobRecords: db, HardwareStall: breaker, GPUQuarantine: db})
	status := performJSONRequest(t, admin.Routes(), http.MethodGet, "/api/v1/processing", nil, http.StatusOK)
	if stall := status["hardwareStall"].(map[string]any); stall["quarantineListNotLoaded"] != true {
		t.Fatalf("hardware stall while the list has not loaded = %#v", stall)
	}
}
