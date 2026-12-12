package jobs

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func numberedJobs(prefix string, count int) []storage.Job {
	jobs := make([]storage.Job, count)
	for index := range jobs {
		jobs[index] = storage.Job{ID: fmt.Sprintf("%s-%03d", prefix, index)}
	}
	return jobs
}

// laneSimulation is a lane of slots jobs that finishes its oldest running job
// and is offered its queue again, as refillLanes does after each finish.
type laneSimulation struct {
	service *Service
	slots   int
	running []string
	started []string
	marked  map[string]bool
}

func (lane *laneSimulation) offer(marked, backlog []storage.Job) {
	running := map[string]bool{}
	for _, id := range lane.running {
		running[id] = true
	}
	queued := func(jobs []storage.Job) []storage.Job {
		var left []storage.Job
		for _, job := range jobs {
			if !running[job.ID] && !lane.marked[job.ID+":done"] {
				left = append(left, job)
			}
		}
		return left
	}
	offerWithViewPriority(queued(marked), nil, queued(backlog), func() bool { return lane.service.backlogTurn(laneSprite) },
		func(job storage.Job, origin launchOrigin) bool {
			if len(lane.running) >= lane.slots {
				return true
			}
			lane.service.mutex.Lock()
			lane.service.countViewPriorityLaunchLocked(laneSprite, origin)
			lane.service.mutex.Unlock()
			lane.running = append(lane.running, job.ID)
			lane.started = append(lane.started, job.ID)
			lane.marked[job.ID+":done"] = true
			return false
		})
}

func (lane *laneSimulation) finishOne() {
	lane.running = lane.running[1:]
}

func TestScrubberPriorityKeepsTheBacklogsShareUnderAFlood(t *testing.T) {
	lane := &laneSimulation{service: &Service{}, slots: 4, marked: map[string]bool{}}
	marked, backlog := numberedJobs("marked", 500), numberedJobs("backlog", 500)
	lane.offer(marked, backlog)
	for len(lane.started) < 400 {
		lane.finishOne()
		lane.offer(marked, backlog)
	}
	backlogStarts, streak := 0, 0
	for _, id := range lane.started {
		if strings.HasPrefix(id, "backlog") {
			backlogStarts++
			streak = 0
			continue
		}
		if streak++; streak >= viewPriorityShare {
			t.Fatalf("%d marked jobs started in a row: %v", streak, lane.started)
		}
	}
	if backlogStarts != len(lane.started)/viewPriorityShare {
		t.Fatalf("backlog started %d of %d jobs; want one in %d", backlogStarts, len(lane.started), viewPriorityShare)
	}
	// The backlog that does run is its oldest work, in order.
	next := 0
	for _, id := range lane.started {
		if strings.HasPrefix(id, "backlog") {
			if id != backlog[next].ID {
				t.Fatalf("backlog started %s, want %s", id, backlog[next].ID)
			}
			next++
		}
	}
	// The marked jobs start most recently asked first: in the order listed.
	if lane.started[0] != marked[0].ID || lane.started[1] != marked[1].ID {
		t.Fatalf("marked jobs did not start first: %v", lane.started[:4])
	}
}

func TestScrubberPriorityLeavesALaneWithoutMarksInItsOwnOrder(t *testing.T) {
	lane := &laneSimulation{service: &Service{}, slots: 3, marked: map[string]bool{}}
	backlog := numberedJobs("backlog", 6)
	lane.offer(nil, backlog)
	if strings.Join(lane.started, ",") != "backlog-000,backlog-001,backlog-002" {
		t.Fatalf("started %v", lane.started)
	}
	// Once the marks run out the backlog fills the lane, and a marked job the backlog
	// also lists starts once, as marked.
	lane = &laneSimulation{service: &Service{}, slots: 4, marked: map[string]bool{}}
	lane.offer([]storage.Job{backlog[4]}, backlog)
	if strings.Join(lane.started, ",") != "backlog-004,backlog-000,backlog-001,backlog-002" {
		t.Fatalf("started %v", lane.started)
	}
	if lane.service.viewPriorityStreak[laneSprite] != 0 {
		t.Fatalf("streak after backlog starts = %d", lane.service.viewPriorityStreak[laneSprite])
	}
}

// TestScrubberPriorityLaunchesMarkedSpritesWithinTheLanesLimit runs recovery's
// lane launch over a real queue: the marked sprite is launched ahead of the
// older backlog, and the lane launches no more jobs than it would have.
func TestScrubberPriorityLaunchesMarkedSpritesWithinTheLanesLimit(t *testing.T) {
	fixture := newSceneOpenAssetFixture(t, false, true)
	fixture.service.SetSpriteWorkers(1)
	ctx := context.Background()
	var spriteJobs []storage.Job
	var scenes []SceneOpenAssetRequest
	for index := range 4 {
		request := fixture.watched(t, fmt.Sprintf("sprite-%d.mp4", index), byte('a'+index))
		scenes = append(scenes, request)
		target := storage.PresentationAssetRepairTarget{LibraryID: request.LibraryID, RenditionID: request.RenditionID,
			BlobID: request.BlobID, DurationMS: 60_000}
		for _, seek := range sceneOpenSeekRequests(target) {
			if seek.parameters.Kind != storage.SeekAssetSprite {
				continue
			}
			seek.parameters.SceneOpen = false
			_, job, created, err := fixture.database.RequestSeekAsset(ctx, request.LibraryID, request.BlobID,
				seek.key, seek.parameters)
			if err != nil || !created {
				t.Fatalf("queue sprite: %+v %t %v", job, created, err)
			}
			spriteJobs = append(spriteJobs, job)
		}
		time.Sleep(2 * time.Millisecond) // distinct creation times, oldest first
	}
	newest := scenes[len(scenes)-1]
	if marked, err := fixture.database.PrioritizeSceneScrubbers(ctx, newest.LibraryID, []string{newest.SceneID},
		time.Now()); err != nil || marked != 1 {
		t.Fatalf("marked = %d, %v", marked, err)
	}
	if err := fixture.service.launchRunnable(ctx, map[workerLane]bool{laneSprite: true}); err != nil {
		t.Fatal(err)
	}
	fixture.service.mutex.Lock()
	launched := map[string]bool{}
	for id, lane := range fixture.service.launchLanes {
		if lane == laneSprite {
			launched[id] = true
		}
	}
	fixture.service.mutex.Unlock()
	limit := 2 * fixture.service.laneWaitingLimit(laneSprite)
	if len(launched) != limit || !launched[spriteJobs[3].ID] || !launched[spriteJobs[0].ID] {
		t.Fatalf("launched %v of %d; want the marked newest sprite and the oldest backlog sprite", launched, limit)
	}
}

func TestRecentSpritesKeepTheOldestShareAcrossSingleSlotRefills(t *testing.T) {
	service := &Service{}
	backlog := numberedJobs("sprite", 40)
	for i := range 24 {
		var recent []storage.Job
		for j := len(backlog) - 1; j >= 0; j-- {
			recent = append(recent, backlog[j])
		}
		want := len(backlog) - 1
		if (i+1)%viewPriorityShare == 0 {
			want = 0
		}
		offerWithViewPriority(nil, recent, backlog, func() bool { return service.backlogTurn(laneSprite) }, func(job storage.Job, origin launchOrigin) bool {
			if job.ID != backlog[want].ID {
				t.Fatalf("start %d: got %s want %s", i, job.ID, backlog[want].ID)
			}
			service.countViewPriorityLaunchLocked(laneSprite, origin)
			return true
		})
		backlog = append(backlog[:want], backlog[want+1:]...)
	}
}

func TestRecentSpritesFollowPolicyAndShareCapacity(t *testing.T) {
	f := newSceneOpenAssetFixture(t, false, true)
	f.service.SetSpriteWorkers(2)
	ctx := t.Context()
	var ids []string
	for i := range 6 {
		_, jobs := backlogPresentation(t, f, fmt.Sprintf("recent-%d.mp4", i), byte('a'+i))
		ids = append(ids, jobs[storage.SeekAssetSprite].ID)
	}
	launch := func(mode storage.PreviewGenerationMode) map[string]bool {
		t.Helper()
		setPreviewGeneration(t, f.database, storage.PreviewGenerationPolicy{Mode: mode})
		if err := f.service.launchRunnable(ctx, map[workerLane]bool{laneSprite: true}); err != nil {
			t.Fatal(err)
		}
		f.service.mutex.Lock()
		defer f.service.mutex.Unlock()
		got := map[string]bool{}
		for id, lane := range f.service.launchLanes {
			if lane == laneSprite {
				got[id] = true
			}
		}
		return got
	}
	if got := launch(storage.PreviewGenerationOnDemandOnly); len(got) != 0 {
		t.Fatalf("held sprites launched: %v", got)
	}
	if got := launch(storage.PreviewGenerationBackground); len(got) != 4 || !got[ids[0]] || !got[ids[3]] || !got[ids[4]] || !got[ids[5]] {
		t.Fatalf("expected three newest plus oldest of %v; got %v", ids, got)
	}
}
