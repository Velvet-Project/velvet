package extensions

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/releases"
)

// The performer-releases source is the one release surface the extension
// host still serves itself: an outbound public fetch through the optional
// JavDB package, behind releases.Backend. Release follow state and the
// release-schedule task are user-data operations in the userdata catalog.
const (
	releaseSourcePlugin   = "app.velvetproject.metadata.javdb"
	releaseSourceResource = "performer-releases"

	// releaseSourceTimeout bounds one source fetch, including waiting for the
	// source's concurrency slot. It is the only release call with more than
	// the user-data budget, because it is an outbound public HTTP fetch.
	releaseSourceTimeout = 30 * time.Second
)

// reportedReleaseSourceLimits remembers source and limit pairs already
// reported by reportReleaseSourceLimit.
var reportedReleaseSourceLimits sync.Map

// reportReleaseSourceLimit warns once per source and limit when the source's
// manifest timeoutSeconds, which the runner enforces for the module run, is
// below the fetch budget, so a shortened fetch is never silent. Core does not
// extend a limit the administrator approved; the first-party JavDB manifest
// declares 30 seconds.
func reportReleaseSourceLimit(item Installation) {
	limit := time.Duration(item.Manifest.Limits.TimeoutSeconds) * time.Second
	if limit >= releaseSourceTimeout {
		return
	}
	if _, reported := reportedReleaseSourceLimits.LoadOrStore(item.Manifest.ID+"\x00"+limit.String(), struct{}{}); !reported {
		slog.Warn("release source manifest timeout shortens the fetch budget", "extension", item.Manifest.ID,
			"budget", releaseSourceTimeout, "limit", limit)
	}
}

// invokeReleaseSource runs one performer-releases call for invocation, which
// it classifies by the runner's answer; failures before the runner leave it
// failed.
func (r *Registry) invokeReleaseSource(ctx context.Context, invocation *releaseInvocation, item Installation, actorID string) (Response, error) {
	credential, err := r.runtimeCredential(ctx, item.Manifest.ID)
	if err != nil {
		return Response{}, err
	}
	raw, err := json.Marshal(map[string]string{"actorId": actorID})
	if err != nil {
		return Response{}, err
	}
	var fields map[string]any
	if json.Unmarshal(raw, &fields) != nil {
		return Response{}, ErrInvalid
	}
	fields["contract"] = releases.SourceContract
	payload, _ := json.Marshal(fields)
	ctx, cancel := context.WithTimeout(ctx, releaseSourceTimeout)
	defer cancel()
	runner := NewRunner(r)
	for {
		out, err := runner.Invoke(ctx, item.Manifest.ID, credential, PermissionHTTPFetch, Request{Version: ContractVersion, RequestID: invocation.requestID, Kind: "resource", Name: releaseSourceResource, Method: "PUT", Payload: payload, options: &invocationOptions{maxRequests: 1, maxResponseBytes: 512 << 10}})
		if !errors.Is(err, ErrConflict) {
			invocation.ran(ctx, out, err)
			return out, err
		}
		select {
		case <-ctx.Done():
			invocation.ran(ctx, Response{}, ctx.Err())
			return Response{}, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}
func (r *Registry) releaseSource(ctx context.Context) (Installation, error) {
	items, err := r.List(ctx)
	if err != nil {
		return Installation{}, releases.ErrUnavailable
	}
	for _, v := range items {
		if v.Manifest.ID == releaseSourcePlugin && v.State == StateEnabled && containsString(v.Manifest.ResourceContracts[releaseSourceResource], releases.SourceContract) && permissionsSubset([]Permission{PermissionHTTPFetch}, v.GrantedPermissions) {
			return v, nil
		}
	}
	return Installation{}, releases.ErrUnavailable
}
func (r *Registry) PerformerReleaseSourceReady(ctx context.Context) bool {
	_, err := r.releaseSource(ctx)
	return err == nil
}
func (r *Registry) FetchPerformerReleases(ctx context.Context, actorID string) (releases.Result, error) {
	invocation := r.beginReleaseInvocation(releaseSourcePlugin, releaseAuditSource, "fetch")
	defer invocation.finish(ctx)
	if !releases.PageID.MatchString(actorID) {
		invocation.rejected()
		return releases.Result{}, ErrInvalid
	}
	item, err := r.releaseSource(ctx)
	if err != nil {
		invocation.denied()
		return releases.Result{}, err
	}
	reportReleaseSourceLimit(item)
	out, err := r.invokeReleaseSource(ctx, invocation, item, actorID)
	if err != nil || !out.OK {
		return releases.Result{}, releases.ErrUnavailable
	}
	var value struct {
		Contract string `json:"contract"`
		releases.Result
	}
	if json.Unmarshal(out.Payload, &value) != nil || value.Contract != releases.SourceContract || !releases.ValidResult(value.Result) {
		invocation.failed()
		return releases.Result{}, releases.ErrUnavailable
	}
	return value.Result, nil
}
