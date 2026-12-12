// Command protocol-perf-guest is a test-only guest for the protocol host's
// performance gate: a trivial JSON route with one broker round. The first
// round asks one broker call; the second answers a small JSON body built from
// the broker's answer, as a protocol plugin's JSON route does.
package main

import (
	"encoding/json"
	"net/url"
	"os"
	"strings"
)

type request struct {
	Version      string          `json:"version"`
	RequestID    string          `json:"requestId"`
	Payload      json.RawMessage `json:"payload"`
	Kind         string          `json:"kind"`
	BrokerResult *brokerResult   `json:"brokerResult"`
	// BrokerResults answers a protocol round's batch.
	BrokerResults []brokerResult `json:"brokerResults"`
}

type brokerResult struct {
	Payload json.RawMessage `json:"payload"`
	Error   string          `json:"error"`
}

func main() {
	var input request
	_ = json.NewDecoder(os.Stdin).Decode(&input)
	reply := map[string]any{"version": input.Version, "requestId": input.RequestID}
	protocol := input.Kind == "protocol"
	if (!protocol && input.BrokerResult == nil) || (protocol && len(input.BrokerResults) == 0) {
		reply["ok"] = false
		call := map[string]any{"requestId": "perf-1", "capability": "metadata-evidence:read",
			"operation": "probe", "payload": map[string]any{"id": "0123456789abcdef0123456789abcdef"}}
		if protocol {
			call["capability"] = "catalog:query"
			reply["brokerRequests"] = []any{call}
		} else {
			reply["brokerRequest"] = call
		}
	} else {
		result := input.BrokerResult
		if protocol {
			result = &input.BrokerResults[0]
		}
		var answer map[string]any
		_ = json.Unmarshal(result.Payload, &answer)
		query, _ := url.ParseQuery("fields=Overview")
		reply["ok"] = true
		reply["payload"] = map[string]any{"status": 200, "body": map[string]any{
			"Id": strings.ToLower("0123456789ABCDEF0123456789ABCDEF"), "Name": answer["name"], "Fields": query.Get("fields")}}
	}
	_ = json.NewEncoder(os.Stdout).Encode(reply)
}
