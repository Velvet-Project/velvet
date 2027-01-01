package jobs

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	metadataservice "github.com/Velvet-Project/velvet-server/internal/metadata"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type refreshScheduleRepository struct {
	Repository
	targets      []storage.MetadataProviderRefreshTarget
	created      []string
	scheduled    []string
	deferred     []string
	queued       int
	queuedPeople int
	asked        []int
}

func (repository *refreshScheduleRepository) ListDueMetadataProviderRefreshTargetsFor(_ context.Context, _ time.Time,
	limit int, people bool) ([]storage.MetadataProviderRefreshTarget, error) {
	repository.asked = append(repository.asked, limit)
	result := make([]storage.MetadataProviderRefreshTarget, 0, limit)
	for _, target := range repository.targets {
		if (target.EntityKind == "performer" || target.EntityKind == "studio") == people && len(result) < limit {
			result = append(result, target)
		}
	}
	return result, nil
}

func (repository *refreshScheduleRepository) CountQueuedBackgroundMetadataJobs(_ context.Context, people bool) (int, error) {
	if people {
		return repository.queuedPeople, nil
	}
	return repository.queued, nil
}

func (repository *refreshScheduleRepository) MarkMetadataProviderRefreshScheduled(_ context.Context,
	target storage.MetadataProviderRefreshTarget, _ time.Time) error {
	repository.scheduled = append(repository.scheduled, target.EntityID)
	return nil
}

func (repository *refreshScheduleRepository) CreateJob(_ context.Context, params storage.CreateJobParams) (storage.Job, bool, error) {
	repository.created = append(repository.created, params.IdempotencyKey)
	// Reporting an existing job keeps the scheduler from launching a worker.
	return storage.Job{ID: params.IdempotencyKey}, false, nil
}

// DeferHeldMetadataProviderRefresh reports every provider unheld; the
// holding repository below holds some.
func (repository *refreshScheduleRepository) DeferHeldMetadataProviderRefresh(context.Context,
	storage.MetadataProviderRefreshTarget, time.Time) (time.Time, bool, error) {
	return time.Time{}, false, nil
}

type pluginReadinessRunner struct {
	ready      map[string]bool
	moviesOnly bool
	statusErr  error
	checks     int
}

func (runner *pluginReadinessRunner) RunWithIDOptions(context.Context, string, string, string, string,
	metadataservice.RunOptions) (metadataservice.RunResult, error) {
	return metadataservice.RunResult{}, nil
}

func (runner *pluginReadinessRunner) ProviderPluginReady(_ context.Context, providerID, kind string) (bool, error) {
	runner.checks++
	if runner.moviesOnly && kind == "performer" {
		return false, nil
	}
	return runner.ready[providerID], runner.statusErr
}

func (repository *refreshScheduleRepository) DeferMetadataRefreshScheduling(_ context.Context,
	target storage.MetadataProviderRefreshTarget, _ time.Time) error {
	repository.deferred = append(repository.deferred, target.EntityID)
	return nil
}

func TestScheduledTMDBMovieDoesNotConsumePersonSearch(t *testing.T) {
	now := time.Now().UTC()
	repo := &kindRecordingRepository{refreshScheduleRepository: refreshScheduleRepository{targets: []storage.MetadataProviderRefreshTarget{
		{ProviderID: "movies", LibraryID: "library", EntityID: "film", EntityKind: "scene", Purpose: "recurring", DueAt: now},
		{ProviderID: "movies", LibraryID: "library", EntityID: "actor", EntityKind: "performer", Purpose: "person_search", DueAt: now},
	}}}
	runner := &pluginReadinessRunner{ready: map[string]bool{"movies": true}, moviesOnly: true}
	service := &Service{repository: repo, metadataProvider: runner}
	if err := service.scheduleDueMetadataRefreshes(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(repo.scheduled) != 1 || repo.scheduled[0] != "film" || len(repo.deferred) != 1 || repo.deferred[0] != "actor" {
		t.Fatalf("movie-only plugin: scheduled %v deferred %v", repo.scheduled, repo.deferred)
	}
	runner.moviesOnly = false
	repo.targets = repo.targets[1:]
	if err := service.scheduleDueMetadataRefreshes(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(repo.scheduled) != 2 || repo.scheduled[1] != "actor" || len(repo.requests) != 2 || repo.requests[1].Purpose != "person_search" {
		t.Fatalf("after upgrade: scheduled %v requests %+v", repo.scheduled, repo.requests)
	}
}

func TestScheduledTMDBSearchWaitsForPluginAndKeepsItsPurpose(t *testing.T) {
	target := storage.MetadataProviderRefreshTarget{ProviderID: "movies", LibraryID: "library", EntityID: "person",
		Purpose: "person_search", EntityKind: "performer", DueAt: time.Now().UTC()}
	repository := &kindRecordingRepository{refreshScheduleRepository: refreshScheduleRepository{targets: []storage.MetadataProviderRefreshTarget{target}}}
	runner := &pluginReadinessRunner{ready: map[string]bool{}}
	service := &Service{repository: repository, metadataProvider: runner}
	if err := service.scheduleDueMetadataRefreshes(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(repository.deferred) != 1 || len(repository.scheduled) != 0 || len(repository.requests) != 0 {
		t.Fatal("missing plugin consumed a one-shot search")
	}
	runner.ready[target.ProviderID] = true
	runner.statusErr = context.DeadlineExceeded
	if err := service.scheduleDueMetadataRefreshes(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(repository.deferred) != 2 || len(repository.scheduled) != 0 || len(repository.requests) != 0 {
		t.Fatal("plugin status error consumed a one-shot search")
	}
	runner.statusErr = nil
	if err := service.scheduleDueMetadataRefreshes(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(repository.requests) != 1 || repository.requests[0].Purpose != target.Purpose ||
		repository.requests[0].Actor != metadataservice.RefreshPersonSearch.Actor() || len(repository.scheduled) != 1 {
		t.Fatalf("unexpected search jobs: %+v", repository.requests)
	}
}

func TestScheduledRefreshSkipsAProviderWithoutItsPlugin(t *testing.T) {
	due := time.Now().UTC()
	repository := &kindRecordingRepository{refreshScheduleRepository: refreshScheduleRepository{
		targets: []storage.MetadataProviderRefreshTarget{
			{ProviderID: "missing", LibraryID: "library", EntityID: "scene-a", Purpose: "recurring", DueAt: due},
			{ProviderID: "ready", LibraryID: "library", EntityID: "scene-b", Purpose: "recurring", DueAt: due},
			{ProviderID: "missing", LibraryID: "library", EntityID: "scene-c", Purpose: "recurring", DueAt: due},
		}}}
	runner := &pluginReadinessRunner{ready: map[string]bool{"ready": true}}
	service := &Service{repository: repository, metadataProvider: runner}

	if err := service.scheduleDueMetadataRefreshes(context.Background()); err != nil {
		t.Fatalf("schedule refreshes: %v", err)
	}
	if len(repository.requests) != 1 || repository.requests[0].ProviderID != "ready" ||
		repository.requests[0].EntityID != "scene-b" {
		t.Fatalf("only the ready provider gets a job: %+v", repository.requests)
	}
	if len(repository.scheduled) != 3 {
		t.Fatalf("every target advances so it is not listed again: %v", repository.scheduled)
	}
	if runner.checks != 2 {
		t.Fatalf("readiness is checked once per provider per pass, got %d checks", runner.checks)
	}
}

func TestScheduledRefreshFillsOnlyTheShortQueue(t *testing.T) {
	due := time.Now().UTC()
	targets := make([]storage.MetadataProviderRefreshTarget, 0, 5)
	for _, entity := range []string{"a", "b", "c", "d", "e"} {
		targets = append(targets, storage.MetadataProviderRefreshTarget{ProviderID: "ready", LibraryID: "library",
			EntityID: entity, Purpose: "discovery", DueAt: due})
	}
	runner := &pluginReadinessRunner{ready: map[string]bool{"ready": true}}
	repository := &refreshScheduleRepository{targets: targets, queued: 22, queuedPeople: 8}
	service := &Service{repository: repository, metadataProvider: runner, metadataWorkers: make(chan struct{}, 6),
		peopleMetadataWorkers: make(chan struct{}, 2)}
	if scenes, people := service.metadataQueueDepths(); scenes != 24 || people != 8 {
		t.Fatalf("queue depths = %d, %d", scenes, people)
	}
	if err := service.scheduleDueMetadataRefreshes(context.Background()); err != nil {
		t.Fatalf("schedule refreshes: %v", err)
	}
	if len(repository.created) != 2 || len(repository.asked) != 1 || repository.asked[0] != 2 {
		t.Fatalf("only the room left in the queue is filled: created=%v asked=%v", repository.created, repository.asked)
	}
	repository.created, repository.asked, repository.queued = nil, nil, 24
	if err := service.scheduleDueMetadataRefreshes(context.Background()); err != nil {
		t.Fatalf("schedule full queue: %v", err)
	}
	if len(repository.created) != 0 || len(repository.asked) != 0 {
		t.Fatalf("a full queue lists nothing: created=%v asked=%v", repository.created, repository.asked)
	}
}

func TestScheduledRefreshNamesTheEntityKind(t *testing.T) {
	due := time.Now().UTC()
	repository := &kindRecordingRepository{refreshScheduleRepository: refreshScheduleRepository{
		targets: []storage.MetadataProviderRefreshTarget{{ProviderID: "ready", LibraryID: "library",
			EntityID: "performer-a", Purpose: "recurring", EntityKind: "performer", DueAt: due}}}}
	runner := &pluginReadinessRunner{ready: map[string]bool{"ready": true}}
	service := &Service{repository: repository, metadataProvider: runner}
	if err := service.scheduleDueMetadataRefreshes(context.Background()); err != nil {
		t.Fatalf("schedule refreshes: %v", err)
	}
	if len(repository.requests) != 1 || repository.requests[0].Kind != "performer" ||
		metadataLane(service, context.Background(), storage.Job{RequestJSON: repository.raw[0]}) != lanePeople {
		t.Fatalf("scheduled performer refresh must name its kind: %#v", repository.requests)
	}
}

type kindRecordingRepository struct {
	refreshScheduleRepository
	requests []metadataProviderRequest
	raw      [][]byte
}

func (repository *kindRecordingRepository) CreateJob(ctx context.Context, params storage.CreateJobParams) (storage.Job, bool, error) {
	var request metadataProviderRequest
	if err := json.Unmarshal(params.RequestJSON, &request); err != nil {
		return storage.Job{}, false, err
	}
	repository.requests = append(repository.requests, request)
	repository.raw = append(repository.raw, params.RequestJSON)
	return repository.refreshScheduleRepository.CreateJob(ctx, params)
}

func TestScheduledRefreshGivesPeopleTheirOwnQueueRoom(t *testing.T) {
	due := time.Now().UTC()
	repository := &refreshScheduleRepository{queued: 24, targets: []storage.MetadataProviderRefreshTarget{
		{ProviderID: "ready", LibraryID: "library", EntityID: "scene-a", Purpose: "discovery", EntityKind: "scene", DueAt: due},
		{ProviderID: "ready", LibraryID: "library", EntityID: "performer-a", Purpose: "recurring", EntityKind: "performer", DueAt: due},
		{ProviderID: "ready", LibraryID: "library", EntityID: "studio-a", Purpose: "recurring", EntityKind: "studio", DueAt: due},
	}}
	runner := &pluginReadinessRunner{ready: map[string]bool{"ready": true}}
	service := &Service{repository: repository, metadataProvider: runner, metadataWorkers: make(chan struct{}, 6),
		peopleMetadataWorkers: make(chan struct{}, 2)}
	if err := service.scheduleDueMetadataRefreshes(context.Background()); err != nil {
		t.Fatalf("schedule refreshes: %v", err)
	}
	if len(repository.created) != 2 || repository.scheduled[0] != "performer-a" || repository.scheduled[1] != "studio-a" {
		t.Fatalf("people must be scheduled while scene matching fills its queue: created=%v scheduled=%v",
			repository.created, repository.scheduled)
	}
}

// holdingScheduleRepository holds the providers in held until the hold ends.
type holdingScheduleRepository struct {
	refreshScheduleRepository
	held    map[string]time.Time
	moved   []string
	checked int
}

func (repository *holdingScheduleRepository) DeferHeldMetadataProviderRefresh(_ context.Context,
	target storage.MetadataProviderRefreshTarget, now time.Time) (time.Time, bool, error) {
	repository.checked++
	until, held := repository.held[target.ProviderID]
	if !held || !until.After(now) {
		return time.Time{}, false, nil
	}
	repository.moved = append(repository.moved, target.EntityID)
	return until, true, nil
}

func TestScheduledRefreshSkipsAHeldProviderAndKeepsItsTarget(t *testing.T) {
	due := time.Now().UTC()
	repository := &holdingScheduleRepository{refreshScheduleRepository: refreshScheduleRepository{
		targets: []storage.MetadataProviderRefreshTarget{
			{ProviderID: "held", LibraryID: "library", EntityID: "scene-a", Purpose: "recurring", DueAt: due},
			{ProviderID: "ready", LibraryID: "library", EntityID: "scene-b", Purpose: "recurring", DueAt: due},
			{ProviderID: "held", LibraryID: "library", EntityID: "scene-c", Purpose: "discovery", DueAt: due},
			{ProviderID: "ready", LibraryID: "library", EntityID: "scene-d", Purpose: "recurring", DueAt: due},
		}}, held: map[string]time.Time{"held": due.Add(time.Hour)}}
	runner := &pluginReadinessRunner{ready: map[string]bool{"ready": true, "held": true}}
	service := &Service{repository: repository, metadataProvider: runner}
	if err := service.scheduleDueMetadataRefreshes(context.Background()); err != nil {
		t.Fatalf("schedule refreshes: %v", err)
	}
	if len(repository.created) != 2 {
		t.Fatalf("a held provider gets no job: %v", repository.created)
	}
	if len(repository.moved) != 2 || repository.moved[0] != "scene-a" || repository.moved[1] != "scene-c" {
		t.Fatalf("held targets move to the hold's end: %v", repository.moved)
	}
	if len(repository.scheduled) != 2 || repository.scheduled[0] != "scene-b" || repository.scheduled[1] != "scene-d" {
		t.Fatalf("held targets are not advanced as if they ran: %v", repository.scheduled)
	}
	if repository.checked != 3 {
		t.Fatalf("an unheld provider is checked once per pass, a held one per target: %d checks", repository.checked)
	}
}

type busyRefreshRepository struct {
	refreshScheduleRepository
	busy bool
}

func (repo *busyRefreshRepository) MetadataPoolBusy() bool { return repo.busy }

func TestMetadataRefillYieldsAndResumesBothLanes(t *testing.T) {
	repo := &busyRefreshRepository{busy: true}
	service := &Service{repository: repo}
	for _, want := range []int{0, 2} {
		if err := service.scheduleDueMetadataRefreshes(context.Background()); err != nil || len(repo.asked) != want {
			t.Fatalf("busy=%t listings=%v err=%v", repo.busy, repo.asked, err)
		}
		repo.busy = false
	}
}
