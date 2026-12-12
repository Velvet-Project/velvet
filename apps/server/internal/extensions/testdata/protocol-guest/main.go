// Command protocol-guest is a test-only protocol plugin. It asks a batch of
// broker calls named by its payload, answers their results in order, and
// reports whether /data is writable.
package main

import (
	"encoding/json"
	"os"
)

type request struct {
	Version   string `json:"version"`
	RequestID string `json:"requestId"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Payload   struct {
		Calls int    `json:"calls"`
		Mode  string `json:"mode"`
	} `json:"payload"`
	BrokerResults []struct {
		RequestID string          `json:"requestId"`
		Payload   json.RawMessage `json:"payload"`
		Error     string          `json:"error"`
	} `json:"brokerResults"`
}

func main() {
	var input request
	_ = json.NewDecoder(os.Stdin).Decode(&input)
	reply := map[string]any{"version": input.Version, "requestId": input.RequestID}
	if input.Payload.Mode == "write" {
		err := os.WriteFile("/data/written", []byte("x"), 0o600)
		reply["ok"], reply["payload"] = true, map[string]any{"writable": err == nil}
	} else if input.Payload.Calls > 0 && len(input.BrokerResults) == 0 {
		calls := []any{}
		for index := range input.Payload.Calls {
			calls = append(calls, map[string]any{"requestId": string(rune('a'+index%26)) + string(rune('a'+index/26)),
				"capability": "catalog:query", "operation": "echo", "payload": map[string]any{"index": index}})
		}
		reply["ok"], reply["brokerRequests"] = false, calls
	} else {
		results := []any{}
		for _, result := range input.BrokerResults {
			results = append(results, map[string]any{"id": result.RequestID, "payload": result.Payload, "error": result.Error})
		}
		reply["ok"], reply["payload"] = true, map[string]any{"kind": input.Kind, "name": input.Name, "results": results}
	}
	_ = json.NewEncoder(os.Stdout).Encode(reply)
}
