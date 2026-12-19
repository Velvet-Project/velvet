package playback

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// sourceUnchanged fails once the source file being packaged was replaced or
// modified.
func (p *packagePublisher) sourceUnchanged() error {
	if p.input == "" {
		return nil
	}
	current, err := os.Stat(p.input)
	if err != nil || !os.SameFile(p.sourceInfo, current) || p.sourceInfo.Size() != current.Size() ||
		!p.sourceInfo.ModTime().Equal(current.ModTime()) {
		return errors.New("playback source changed while streaming")
	}
	return nil
}

// checkFirstSnapshot validates the first finite snapshot (root holds text's
// files) before anything is published. held reports a first segment that
// waits for the next one to decide.
func (p *packagePublisher) checkFirstSnapshot(ctx context.Context, root, text string, totalDuration float64) (bool, error) {
	if err := os.WriteFile(filepath.Join(root, "media.m3u8"), []byte(text+"#EXT-X-ENDLIST\n"), 0o640); err != nil {
		return false, err
	}
	// The encode's output is checked on the producer's context; a
	// failure is the attempt's, unless this viewer or the encode ended.
	encodeCtx := ctx
	if p.encodeCtx != nil {
		encodeCtx = p.encodeCtx
	}
	probeCtx, cancel := context.WithTimeout(encodeCtx, 15*time.Second)
	err := p.service.validateHLSPackage(probeCtx, root, p.session, time.Duration(totalDuration*float64(time.Second)))
	cancel()
	if err == nil {
		return false, nil
	}
	if ctx.Err() != nil || encodeCtx.Err() != nil {
		return false, errors.Join(err, context.Cause(ctx), encodeCtx.Err())
	}
	// One heavy first segment: publish nothing yet; the next segment
	// decides.
	if errors.Is(err, errEarlyBitrateUndecided) {
		p.held = text
		return true, nil
	}
	var early *earlyOvershootError
	if errors.As(err, &early) {
		p.service.rememberEarlyOvershoot(encodeCtx, p.raw, p.session, err)
	}
	return false, outputInvalid(err)
}

// named is the opaque resource for a stage name, stable for this viewer.
func (p *packagePublisher) named(kind string, sequence int, name string) (namedPlaybackResource, error) {
	if known, ok := p.names[name]; ok {
		return known, nil
	}
	resource, err := playbackNamedResource(kind, sequence, name)
	if err == nil {
		p.names[name] = resource
	}
	return resource, err
}

// publishVOD publishes this viewer's on-demand package: the complete static
// playlist with the first segments, then each segment once it is collected.
func (p *packagePublisher) publishVOD(ctx context.Context, final bool) error {
	opening := time.Now()
	vod := p.vod
	if err := p.sourceUnchanged(); err != nil {
		return err
	}
	if !p.started && !final && !p.joining {
		if ready, err := p.checkFirstRun(ctx); err != nil || !ready {
			return err
		}
	}
	if p.vodLines == nil {
		initResource, err := p.named("init", 0, "init.mp4")
		if err != nil {
			return err
		}
		ids := make([]string, len(vod.layout))
		for index := range vod.layout {
			resource, err := p.named("segment", index+1, vodSegmentName(index))
			if err != nil {
				return err
			}
			ids[index] = resource.id
		}
		p.vodLines = vodPlaylist(p.session.ID, vod.layout, p.session.StartPositionMS, initResource.id, ids)
	}
	vod.viewer(p.session.ID, p.names)
	p.service.vodSessions.Store(p.session.ID, vod)
	indexes, complete := vod.pending(p.session.ID, false)
	if final && !complete {
		return outputInvalid(errors.New("on-demand package is incomplete"))
	}
	if len(indexes) == 0 && !final {
		return nil
	}
	if err := os.MkdirAll(p.destination, 0o750); err != nil {
		return err
	}
	snapshot, err := os.MkdirTemp(p.destination, ".snapshot-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(snapshot)
	fresh := map[string]namedPlaybackResource{}
	initResource := p.names["init.mp4"]
	if _, published := p.published[initResource.id]; !published {
		if err := linkOrCopy(ctx, filepath.Join(p.raw, "init.mp4"), filepath.Join(snapshot, "init.mp4")); err != nil {
			return err
		}
		fresh["init.mp4"] = initResource
	}
	for _, index := range indexes {
		name := vodSegmentName(index)
		if err := linkOrCopy(ctx, filepath.Join(p.raw, name), filepath.Join(snapshot, name)); err != nil {
			return err
		}
		fresh[name] = p.names[name]
	}
	if info, err := os.Stat(filepath.Join(p.raw, "captions.vtt")); err == nil && info.Mode().IsRegular() {
		if err := linkOrCopy(ctx, filepath.Join(p.raw, "captions.vtt"), filepath.Join(snapshot, "captions.vtt")); err != nil {
			return err
		}
	}
	if !p.chaptersRead {
		p.chapters, p.chaptersRead = p.service.sessionChapters(ctx, p.session), true
	}
	stageChapters(snapshot, p.chapters)
	// The I-frame playlist is listed only once every segment exists (see
	// vodIFrameLines). Built from the stage; a failure only omits it.
	iframe, iframeErr := iframeVariant{}, errVODIFramesIncomplete
	if complete {
		prefix := "/api/v1/playback-sessions/" + p.session.ID + "/resources/"
		lines, inits, segments := vodIFrameLines(vod.layout, prefix+initResource.id,
			func(index int) string { return prefix + p.names[vodSegmentName(index)].id })
		iframe, iframeErr = buildIFramePlaylist(p.raw, lines, inits, segments, p.iframes)
	}
	// The stage's init is the one every listed segment uses (each run's
	// init must match it), and it exists before the first publication.
	attrs := streamAttributes(p.raw, map[int]string{0: "init.mp4"}, p.iframes)
	durationMS := playbackStreamPlan(p.session).ExpectedDurationMS
	rate := masterBandwidth(expectedBandwidth(p.session), vod.producedSegments(p.raw), complete)
	resources, err := finishPlaybackSnapshot(ctx, p.session.ID, snapshot, rate, p.named, p.vodLines,
		fresh, iframe, iframeErr, attrs, p.checksums, float64(durationMS)/1000, durationMS)
	if err != nil {
		return err
	}
	// VOD numbering covers the entire title, including unencoded segments.
	// Keep the viewer's opening sequence even after a seek fills earlier gaps.
	for i := range resources {
		if resources[i].Kind == "master" {
			sequence := vodStartIndex(vod.starts, p.session.StartPositionMS) + 1
			resources[i].MetadataJSON = fmt.Sprintf(`{"openingSequence":%d}`, sequence)
		}
	}
	if !p.started {
		p.service.config.Startup.detail(p.session.ID, "snapshot_ms", time.Since(opening).Milliseconds())
	}
	if err := p.install(ctx, snapshot, resources, final); err != nil {
		return err
	}
	vod.markPublished(p.session.ID, indexes)
	return nil
}

// checkFirstRun validates the current run's first segments, as publish
// does for a growing playlist, before this viewer's first publication.
func (p *packagePublisher) checkFirstRun(ctx context.Context) (bool, error) {
	dir := p.vod.runDir()
	if dir == "" {
		return false, nil
	}
	body, err := os.ReadFile(filepath.Join(dir, "media.m3u8"))
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	text := strings.ReplaceAll(string(body), "#EXT-X-ENDLIST\n", "")
	if !strings.Contains(text, "#EXTINF:") || text == p.held {
		return false, nil
	}
	if !strings.HasPrefix(text, "#EXTM3U") || len(body) > 8<<20 {
		return false, outputInvalid(errors.New("invalid on-demand run playlist"))
	}
	if err := os.MkdirAll(p.destination, 0o750); err != nil {
		return false, err
	}
	check, err := os.MkdirTemp(p.destination, ".check-")
	if err != nil {
		return false, err
	}
	defer os.RemoveAll(check)
	totalDuration := 0.0
	for _, line := range strings.Split(text, "\n") {
		name := ""
		switch {
		case strings.HasPrefix(line, "#EXTINF:"):
			duration, err := hlsSegmentDuration(line)
			if err != nil {
				return false, outputInvalid(err)
			}
			totalDuration += duration
		case strings.HasPrefix(line, "#EXT-X-MAP:"):
			match := hlsMapURI.FindStringSubmatch(line)
			if len(match) != 2 {
				return false, outputInvalid(errors.New("invalid on-demand init"))
			}
			name = match[1]
		case line != "" && !strings.HasPrefix(line, "#"):
			name = line
		}
		if name == "" {
			continue
		}
		if name != filepath.Base(name) || strings.ContainsAny(name, "\\?#:") || strings.HasSuffix(name, ".tmp") {
			return false, outputInvalid(errors.New("unsafe on-demand segment"))
		}
		if err := readableStageFile(filepath.Join(dir, name)); err != nil {
			return false, outputInvalid(err)
		}
		if err := linkOrCopy(ctx, filepath.Join(dir, name), filepath.Join(check, name)); err != nil {
			return false, err
		}
	}
	if totalDuration <= 0 {
		return false, outputInvalid(errors.New("on-demand run has no complete segments"))
	}
	beforeCheck := time.Now()
	held, err := p.checkFirstSnapshot(ctx, check, text, totalDuration)
	p.service.config.Startup.detail(p.session.ID, "opening_validation_ms", time.Since(beforeCheck).Milliseconds())
	slog.Info("playback opening snapshot", "session_id", p.session.ID, "validation_ms", time.Since(beforeCheck).Milliseconds(), "media_seconds", totalDuration, "held", held, "valid", err == nil && !held)
	return err == nil && !held, err
}
