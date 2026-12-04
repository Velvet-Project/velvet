package storage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/Velvet-Project/velvet-server/internal/extensionbroker"
)

var (
	extensionAuditIDPattern    = regexp.MustCompile(`^app\.velvet(?:project)?\.[a-z0-9.-]{1,108}$`)
	extensionAuditHostPattern  = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9.-]{0,118}[a-z0-9])$`)
	extensionCapabilityPattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9:.-]{0,118}[a-z0-9])$`)
	extensionOperationPattern  = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9._-]{0,78}[a-z0-9])$`)
)

func (database *Database) RecordExtensionBrokerAudit(ctx context.Context, event extensionbroker.AuditEvent) error {
	extensionID := strings.TrimSpace(event.ExtensionID)
	host := strings.ToLower(strings.TrimSpace(event.Host))
	method := strings.ToUpper(strings.TrimSpace(event.Method))
	httpOperation := method == http.MethodGet || method == http.MethodPost
	capabilityOperation := event.StatusCode == 0 && extensionCapabilityPattern.MatchString(host) &&
		extensionOperationPattern.MatchString(strings.ToLower(strings.TrimSpace(event.Method)))
	if event.ContractVersion != extensionbroker.ContractVersion || !extensionAuditIDPattern.MatchString(extensionID) ||
		strings.Contains(host, "..") || (!httpOperation && !capabilityOperation) ||
		(httpOperation && !extensionAuditHostPattern.MatchString(host)) || !validAuditValue(event.RequestID, 64) ||
		!validBrokerAuditOutcome(event.Outcome) || event.StatusCode < 0 || event.StatusCode > 599 {
		return ErrInvalidAuditEvent
	}
	digest := sha256.Sum256([]byte(extensionID))
	action := fmt.Sprintf("extension.http.%s.%s.status-%d", strings.ToLower(method), host, event.StatusCode)
	if capabilityOperation {
		action = fmt.Sprintf("extension.capability.%s.%s", host, strings.ToLower(strings.TrimSpace(event.Method)))
	}
	_, err := database.RecordAuthorizationAuditEvent(ctx, RecordAuthorizationAuditEventParams{
		ActorKind: "extension", ActorSubjectDigest: hex.EncodeToString(digest[:]), ActorRole: "extension",
		Action: action, Outcome: event.Outcome, RequestID: event.RequestID,
	})
	if err != nil {
		return fmt.Errorf("record extension broker audit: %w", err)
	}
	return nil
}

func validBrokerAuditOutcome(outcome string) bool {
	switch outcome {
	case "attempted", "completed", "denied", "rejected", "failed", "cancelled", "deadline_exceeded", "response_too_large":
		return true
	default:
		return false
	}
}
