package playback

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"sync"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// Encoding belongs to the package, not its first viewer. Every subscriber keeps
// its own authorization, opaque resource IDs and cancellation boundary.
type packageFlight struct {
	packageKey string
	start      hardwareStart
	mu         sync.Mutex
	clients    map[string]*packageClient
	closed     bool
	cancel     context.CancelFunc
	// software is set once the encode left its GPU for software, so
	// viewers that join later are switched to its software plan too.
	software bool
	// toneMapped is set once a failed Main10 HDR encode tone-maps instead; later viewers are switched too.
	toneMapped bool
	// started is closed once the encode holds its encoder slot, or serves a
	// cached package: a viewer that joined waits on its output from then on.
	started   chan struct{}
	startOnce sync.Once
	// promoted is closed once a streaming viewer joins: a download's encode
	// then stops waiting behind other downloads and takes an encoder slot as
	// a play does.
	promoted    chan struct{}
	promoteOnce sync.Once
	// joins is signalled when a viewer joins, so a paused producer
	// publishes to it at once (it has no playlist to ask from yet).
	joins chan struct{}
	// idle cancels the encode as idle (errVODIdle); its viewers then end
	// their sessions as restarts.
	idle func()
}

// endIdle ends the encode as idle; false when it cannot (no flight).
func (f *packageFlight) endIdle() bool {
	if f == nil || f.idle == nil {
		return false
	}
	f.idle()
	return true
}

// joinSignal fires after a viewer joins. A nil flight has none.
func (f *packageFlight) joinSignal() <-chan struct{} {
	if f == nil {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.joins == nil {
		f.joins = make(chan struct{}, 1)
	}
	return f.joins
}

// promotedSignal is closed once a streaming viewer follows the encode.
func (f *packageFlight) promotedSignal() chan struct{} {
	if f == nil {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.promoted == nil {
		f.promoted = make(chan struct{})
	}
	return f.promoted
}

// promote lets a download's encode skip the download queue for a viewer.
func (f *packageFlight) promote() {
	signal := f.promotedSignal()
	f.promoteOnce.Do(func() { close(signal) })
}

// startedSignal is closed once the encode holds its slot (or needs none).
func (f *packageFlight) startedSignal() chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.started == nil {
		f.started = make(chan struct{})
	}
	return f.started
}

// markStarted records that the encode holds its slot (or needs none).
func (f *packageFlight) markStarted() {
	signal := f.startedSignal()
	f.startOnce.Do(func() { close(signal) })
}

type packageClient struct {
	ctx       context.Context
	publisher *packagePublisher
	done      chan error
}

// add joins client to the encode; software reports that the encode already
// runs in software instead of the GPU its sessions chose. A viewer joining a
// software encode validates and publishes against its software plan
// (softwareFallbackSession), as the viewers before it do.
func (f *packageFlight) add(client *packageClient) (joined, software bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return false, false
	}
	if f.toneMapped {
		client.publisher.session = toneMapSession(client.publisher.session)
	}
	if f.software {
		client.publisher.session = softwareFallbackSession(client.publisher.session)
	}
	f.clients[client.publisher.session.ID] = client
	if f.joins == nil {
		f.joins = make(chan struct{}, 1)
	}
	select {
	case f.joins <- struct{}{}:
	default:
	}
	return true, f.software
}

// markSoftware records that the encode runs in software and switches every
// viewer following it to the software plan the producer now packages
// (softwareFallbackSession), so each validates the
// software output against the plan it was encoded to. It returns their
// sessions as they were, for their rows; later viewers are switched by add.
// Only the producer's goroutine publishes, and it is the one switching, so
// no publication reads a session while it changes.
func (f *packageFlight) markSoftware() []storage.PlaybackSession {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.software = true
	sessions := make([]storage.PlaybackSession, 0, len(f.clients))
	for _, client := range f.clients {
		sessions = append(sessions, client.publisher.session)
		client.publisher.session = softwareFallbackSession(client.publisher.session)
	}
	return sessions
}

// markToneMapped is markSoftware for a tone map in place of Main10; it returns the viewers' new sessions.
func (f *packageFlight) markToneMapped() []storage.PlaybackSession {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.toneMapped = true
	sessions := make([]storage.PlaybackSession, 0, len(f.clients))
	for _, client := range f.clients {
		client.publisher.session = toneMapSession(client.publisher.session)
		sessions = append(sessions, client.publisher.session)
	}
	return sessions
}

// tonesMapped reports whether the encode tone-maps in place of a failed Main10 HDR encode.
func (f *packageFlight) tonesMapped() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.toneMapped
}

func (f *packageFlight) remove(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.clients, id)
	if len(f.clients) == 0 {
		f.closed = true
		f.cancel()
	}
}

func (f *packageFlight) finish(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	for id, client := range f.clients {
		client.done <- err
		delete(f.clients, id)
	}
}

// sessionIDs are the sessions following the encode now.
func (f *packageFlight) sessionIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	ids := make([]string, 0, len(f.clients))
	for id := range f.clients {
		ids = append(ids, id)
	}
	return ids
}

// limitOpening ends the flight and returns both slots of its copy when it still
// holds its start slot after copyOpeningLimit. It does not wait for the
// producer, which may be blocked in a call on the source.
func (f *packageFlight) limitOpening(opening, slot *encoderSlot) (stop func() bool) {
	return time.AfterFunc(copyOpeningLimit, func() {
		if !opening.release() {
			return
		}
		slog.Warn("stream copy published nothing in time", "session", opening.session, "limit", copyOpeningLimit.String())
		f.finish(fmt.Errorf("stream copy published nothing within %s: %w", copyOpeningLimit, context.DeadlineExceeded))
		// Canceled first, so a late producer takes no slot again.
		f.cancel()
		slot.release()
	}).Stop
}

func (f *packageFlight) resetUnpublished() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, client := range f.clients {
		client.publisher.resetUnpublished()
	}
}

func (f *packageFlight) publish(ctx context.Context, producer *packagePublisher, final bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// Publish to a snapshot of the subscribers without holding the lock:
	// an output check can take seconds, and a viewer joining or leaving must
	// not wait for it. Only the producer's goroutine publishes, so no
	// subscriber's publisher is ever published concurrently.
	f.mu.Lock()
	clients := maps.Clone(f.clients)
	if final {
		// The final snapshot is the last: a viewer joining from here on is
		// refused and starts a new flight (the cached package), never woken
		// with success and no resources.
		f.closed = true
	}
	f.mu.Unlock()
	// A viewer's outcome is its own: it does not wait for the others.
	finish := func(id string, client *packageClient, err error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		// A viewer that left meanwhile was already removed.
		if current, ok := f.clients[id]; ok && current == client {
			client.done <- err
			delete(f.clients, id)
		}
	}
	for id, client := range clients {
		p := client.publisher
		p.raw, p.input, p.sourceInfo = producer.raw, producer.input, producer.sourceInfo
		p.cached = producer.cached
		p.encodeCtx = ctx // output checks run on the producer's context
		// Once any viewer received the encode, later ones join a
		// validated playlist: no first-fragment rules, no encoder memory.
		p.joining = producer.started
		// This callback serializes subscribers; immutable checksums can be shared.
		p.checksums = producer.checksums
		p.iframes = producer.iframes
		// A download follows the encode to its end as a plain package.
		p.vod = nil
		if p.session.Purpose != storage.PlaybackPurposeDownload {
			p.vod = producer.vod
		}
		err := client.ctx.Err()
		if err == nil {
			err = p.publish(client.ctx, final)
			// Before anything is published, a failed check of the
			// encode's own output (playlist and segment shape, level,
			// bitrate, stream graph) fails the attempt, not the viewers: the
			// producer retries in software once and they keep waiting for
			// it. Any other error, or any error once this viewer has gone, is
			// this viewer's alone and only drops it below.
			var output *outputValidationError
			if err != nil && !final && !producer.started && !p.started && errors.As(err, &output) &&
				client.ctx.Err() == nil {
				return err
			}
		}
		producer.started = producer.started || p.started
		if producer.started {
			// A viewer can play: the next copy may open, and limitOpening
			// no longer applies.
			producer.opening.release()
		}
		if err != nil || final {
			finish(id, client, err)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if final || len(f.clients) == 0 {
		f.closed = true
	}
	if !final && len(f.clients) == 0 {
		f.cancel()
		return context.Canceled
	}
	return nil
}

// followPackage starts or joins a compatible encode without rerouting its
// existing viewers. A download whose shared encode found every encoder slot
// busy, or ended idle, starts or joins one again: no viewer waits on it.
func (service *DeliveryService) followPackage(ctx context.Context, work storage.PlaybackSessionWork) error {
	for {
		err := service.followPackageOnce(ctx, work)
		// A download that shared a viewer's encode which found no slot, or
		// which ended idle, follows a new one: it needs the whole package.
		retry := errors.Is(err, ErrEncoderSlotsBusy) || errors.Is(err, errVODIdle)
		if !retry || work.Session.Purpose != storage.PlaybackPurposeDownload || ctx.Err() != nil {
			return err
		}
	}
}

func (service *DeliveryService) followPackageOnce(ctx context.Context, work storage.PlaybackSessionWork) error {
	var start hardwareStart
	if hardwareTranscode(work.Session) {
		start = service.hardwareStart(work.Session)
		if start.site == decodeInSoftware {
			slog.Info("playback transcodes in software", "executor", work.Session.Executor, "cause", start.cause.String())
			work.Session = service.beginSoftwareFallback(work.Session, nil)
		}
	}
	packageKey := progressivePackageKey(work, start)
	key := packageKey
	if key == "" {
		key = work.Session.ID
	}
	client := &packageClient{ctx: ctx, publisher: newPackagePublisher(service, work, ""), done: make(chan error, 1)}
	var flight *packageFlight
	joined := false
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		service.mu.Lock()
		if service.closed {
			service.mu.Unlock()
			return context.Canceled
		}
		flight = service.flights[key]
		if flight == nil {
			causeCtx, cancelCause := context.WithCancelCause(service.ctx)
			jobCtx, cancel := context.WithTimeout(causeCtx, service.packagingTimeout(work.Session))
			// Register the first subscriber before exposing the new flight.
			flight = &packageFlight{packageKey: packageKey, start: start,
				clients: map[string]*packageClient{work.Session.ID: client}, cancel: cancel,
				idle: func() { cancelCause(errVODIdle) }}
			service.flights[key] = flight
			service.waiters.Add(1)
			go func(flight *packageFlight) {
				defer service.waiters.Done()
				defer cancelCause(nil)
				defer cancel()
				err := service.packageWork(jobCtx, work, flight)
				if errors.Is(context.Cause(causeCtx), errVODIdle) {
					err = fmt.Errorf("%w: %w", ErrRestartRequired, errVODIdle)
				}
				flight.finish(err)
				service.mu.Lock()
				if service.flights[key] == flight {
					delete(service.flights, key)
				}
				service.mu.Unlock()
			}(flight)
			service.mu.Unlock()
			break
		}
		service.mu.Unlock()
		// Publication may be probing or doing storage I/O under the flight lock.
		// Never hold the global admission/cancellation lock while waiting for it.
		if added, software := flight.add(client); added {
			joined = true
			// Joining viewers follow an encoder that is already running.
			service.config.Startup.PipelineStarted(work.Session.ID, "shared")
			if software {
				service.recordSoftwareSessions(work.Session)
			} else if flight.tonesMapped() {
				service.recordStreamPlans(toneMapSession(work.Session))
			}
			break
		}
		service.mu.Lock()
		if service.flights[key] == flight {
			delete(service.flights, key)
		}
		service.mu.Unlock()
	}
	defer flight.remove(work.Session.ID)
	defer func() {
		if value, ok := service.vodSessions.LoadAndDelete(work.Session.ID); ok {
			value.(*vodRunner).drop(work.Session.ID)
		}
	}()
	// A viewer that joined an encode still waiting for its slot (one a
	// download started, which waits as long as it must) waits no longer than
	// a viewer starting its own.
	var unstarted <-chan time.Time
	if joined && work.Session.Purpose != storage.PlaybackPurposeDownload {
		flight.promote()
		timer := time.NewTimer(encoderSlotWait)
		defer timer.Stop()
		unstarted = timer.C
	}
	began := time.Now()
	started := flight.startedSignal()
	for {
		select {
		case err := <-client.done:
			return err
		case <-ctx.Done():
			return ctx.Err()
		case <-started:
			unstarted, started = nil, nil
		case <-unstarted:
			slog.Warn("playback found no free encoder slot for the encode it joined", "session", work.Session.ID,
				"waited_ms", time.Since(began).Milliseconds())
			return ErrEncoderSlotsBusy
		}
	}
}
