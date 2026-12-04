package application

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"

	"github.com/Velvet-Project/velvet-server/internal/pluginsources"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type bundledUpgradeAuditStore interface {
	RecordAuthorizationAuditEvent(context.Context, storage.RecordAuthorizationAuditEventParams) (storage.AuthorizationAuditEvent, error)
}

// bundledUpgradeAudit records what the start-up bundled plugin upgrade did
// with each plugin, as the server.
func bundledUpgradeAudit(store bundledUpgradeAuditStore) pluginsources.BundledUpgradeAudit {
	serverDigest := sha256.Sum256([]byte("velvet-server"))
	return func(ctx context.Context, result pluginsources.BundledUpgradeResult) {
		target := result.ExtensionID + "@" + result.ToVersion
		if len(target) > 255 {
			target = target[:255]
		}
		if _, err := store.RecordAuthorizationAuditEvent(ctx, storage.RecordAuthorizationAuditEventParams{
			ActorKind: "system", ActorSubjectDigest: hex.EncodeToString(serverDigest[:]), ActorRole: "system",
			Action: "plugin.bundled_upgrade", Outcome: string(result.Outcome), RequestID: "startup", Target: target,
		}); err != nil {
			slog.Error("record bundled plugin upgrade audit", "extension_id", result.ExtensionID, "error", err)
		}
	}
}

// officialUpdateAudit records what the scheduled official plugin update did
// with each plugin, as the server.
func officialUpdateAudit(store bundledUpgradeAuditStore) pluginsources.OfficialUpdateAudit {
	serverDigest := sha256.Sum256([]byte("velvet-server"))
	return func(ctx context.Context, result pluginsources.OfficialUpdateResult) {
		target := result.ExtensionID + "@" + result.ToVersion
		if len(target) > 255 {
			target = target[:255]
		}
		if _, err := store.RecordAuthorizationAuditEvent(ctx, storage.RecordAuthorizationAuditEventParams{
			ActorKind: "system", ActorSubjectDigest: hex.EncodeToString(serverDigest[:]), ActorRole: "system",
			Action: "plugin.official_update", Outcome: string(result.Outcome), RequestID: "scheduled", Target: target,
		}); err != nil {
			slog.Error("record official plugin update audit", "extension_id", result.ExtensionID, "error", err)
		}
	}
}
