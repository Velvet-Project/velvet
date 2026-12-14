package httpapi

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type disconnectAudit struct {
	AuditStore
	recorded bool
}

func (a *disconnectAudit) RecordAuthorizationAuditEvent(ctx context.Context, _ storage.RecordAuthorizationAuditEventParams) (storage.AuthorizationAuditEvent, error) {
	deadline, ok := ctx.Deadline()
	a.recorded = ok && time.Until(deadline) <= 2*time.Second && ctx.Err() == nil
	return storage.AuthorizationAuditEvent{}, ctx.Err()
}
func TestDisconnectPreservesAuditAndSeparatesAbandonedReads(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	req := httptest.NewRequestWithContext(ctx, "GET", "/api/v1/processing", nil)
	audit := &disconnectAudit{}
	h := Handler{audit: audit}
	if !h.recordAuthorizationAudit(req, Principal{}, "read", "allowed") || !audit.recorded {
		t.Fatal("audit canceled or unbounded")
	}
	expired, stop := context.WithTimeout(t.Context(), -time.Second)
	defer stop()
	for _, tc := range []struct {
		ctx          context.Context
		method       string
		status, want int
	}{
		{ctx, "GET", 500, 499}, {ctx, "GET", 503, 499}, {ctx, "GET", 403, 403}, {ctx, "POST", 500, 500}, {expired, "GET", 503, 503}, {t.Context(), "GET", 500, 500},
	} {
		rec := httptest.NewRecorder()
		r := req.WithContext(tc.ctx)
		r.Method = tc.method
		writeAPIError(rec, r, tc.status, "internal_error", "test")
		if rec.Code != tc.want {
			t.Errorf("%s %d got %d, want %d", tc.method, tc.status, rec.Code, tc.want)
		}
	}
}
