// This guest exercises the real broker continuation protocol. Ancestry is
// deliberately absent: only the host can determine the cause of a mutation.
package main

import (
	"encoding/json"
	"os"
)

// nextEntity is configured only for subscriber B, which schedules a descendant.
var nextEntity string

func main() {
	var request struct {
		Version, RequestID, Kind string
		Payload                  json.RawMessage
		BrokerResult             *struct{ Error string }
	}
	if json.NewDecoder(os.Stdin).Decode(&request) != nil {
		os.Exit(1)
	}
	response := map[string]any{"version": request.Version, "requestId": request.RequestID, "ok": true, "payload": map[string]bool{"ack": true}}
	if request.BrokerResult != nil {
		if request.BrokerResult.Error != "" {
			response["ok"] = false
			response["error"] = request.BrokerResult.Error
			delete(response, "payload")
		}
	} else {
		var input struct {
			Mode, LibraryID string
			Proposals       json.RawMessage
		}
		payload := request.Payload
		if request.Kind == "event" {
			var event struct{ Payload json.RawMessage }
			_ = json.Unmarshal(payload, &event)
			payload = event.Payload
		}
		_ = json.Unmarshal(payload, &input)
		if input.Mode != "" {
			capability, operation := "relationship-proposal:write", "write-batch"
			brokerPayload := any(map[string]any{"proposals": input.Proposals})
			response["ok"] = false
			delete(response, "payload")
			response["brokerRequest"] = map[string]any{"requestId": "mutate", "capability": capability, "operation": operation, "payload": brokerPayload}
		} else {
			var change struct{ Operation, Decision, ExtensionID, LibraryID, ImageID string }
			_ = json.Unmarshal(payload, &change)
			if nextEntity != "" && change.ExtensionID == "app.velvetproject.ancestry-a" {
				response["ok"] = false
				delete(response, "payload")
				response["brokerRequest"] = map[string]any{"requestId": "schedule-descendant", "capability": "job:submit", "operation": "submit-task", "payload": map[string]any{
					"libraryId": change.LibraryID, "taskName": "mutate", "idempotencyKey": request.RequestID,
					"payload": map[string]any{"mode": "direct", "proposals": []map[string]any{{"libraryId": change.LibraryID, "targetKind": "image", "targetId": change.ImageID, "entityId": nextEntity, "detectionId": "face-two", "evidenceDigest": "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc", "confidence": .99, "separation": .4, "status": "auto_apply_requested"}}}}}
			} else if json.Unmarshal(payload, &change) != nil || change.Operation != "extension_proposal_auto_apply" || change.Decision != "confirmed" {
				response["ok"] = false
				response["error"] = "unexpected descendant"
				delete(response, "payload")
			}
		}
	}
	_ = json.NewEncoder(os.Stdout).Encode(response)
}
