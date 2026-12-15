// Command home-rails-fake is a test-only user-data provider for the
// home-rails.v6 contract (clear generations). It echoes what Core sent so
// tests can verify the pseudonymous actor and contract, and simulates hangs,
// rejections, contract drift and a refused write. Every answer carries the
// account's clear generations; a checked write made against generation 7 is
// refused as made before a clear.
package main

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"strconv"
	"strings"
	"time"
)

type request struct {
	Version   string `json:"version"`
	RequestID string `json:"requestId"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Method    string `json:"method"`
	Actor     *struct {
		ID   string `json:"id"`
		Role string `json:"role"`
	} `json:"actor"`
	Payload struct {
		Contract   string   `json:"contract"`
		Operation  string   `json:"operation"`
		LibraryID  string   `json:"libraryId"`
		SceneID    string   `json:"sceneId"`
		LibraryIDs []string `json:"libraryIds"`
		Limit      int      `json:"limit"`
		Kind       string   `json:"kind"`
		Document   string   `json:"document"`
		PlaylistID string   `json:"playlistId"`
		Playlist   *struct {
			Name string `json:"name"`
		} `json:"playlist"`
		ClearGeneration *int64   `json:"clearGeneration"`
		Categories      []string `json:"categories"`
	} `json:"payload"`
}

// contract is the only home-rails contract the fake serves.
const contract = "home-rails.v6"

// staleGeneration is the generation a write the fake refuses was made against.
const staleGeneration = 7

// generations is the calling account's clear-generation map: history was
// cleared once, so its generation is 1. With /data/stored-generations the
// fake keeps real counters instead (see storedGenerations).
func generations() map[string]any {
	if stored, ok := storedGenerations(); ok {
		return stored
	}
	return map[string]any{"resume": 0, "scene_favorites": 0, "entity_favorites.performers": 0,
		"entity_favorites.studios": 0, "entity_favorites.tags": 0, "playlists": 0, "history": 1, "settings": 0,
		"recommendation_feedback": 0, "release_following": 0}
}

// categories are the clear categories in canonical order.
var categories = []string{"resume", "scene_favorites", "entity_favorites.performers", "entity_favorites.studios",
	"entity_favorites.tags", "playlists", "history", "settings", "recommendation_feedback", "release_following"}

// actorID is the calling account's pseudonym.
var actorID string

// storedGenerations reads the calling account's counters, in the plugin's
// file layout (/data/clear-generations/<actor>.json), when a test has left
// /data/stored-generations: clear_categories then moves the cleared
// categories past the account's high-water mark, and the restore advance
// moves every category of every account past it, as the plugin does.
func storedGenerations() (map[string]any, bool) {
	if _, err := os.Stat("/data/stored-generations"); err != nil || actorID == "" {
		return nil, false
	}
	counters := readCounters(actorID)
	result := map[string]any{}
	for _, category := range categories {
		result[category] = counters[category]
	}
	return result, true
}

func readCounters(actor string) map[string]int64 {
	var stored struct {
		Generations map[string]int64 `json:"generations"`
	}
	encoded, _ := os.ReadFile("/data/clear-generations/" + actor + ".json")
	_ = json.Unmarshal(encoded, &stored)
	if stored.Generations == nil {
		stored.Generations = map[string]int64{}
	}
	return stored.Generations
}

func highWater(actor string, counters map[string]int64) int64 {
	var tombstone struct {
		HighWater int64 `json:"highWater"`
	}
	encoded, _ := os.ReadFile("/data/clear-generations-established/" + actor + ".json")
	_ = json.Unmarshal(encoded, &tombstone)
	mark := tombstone.HighWater
	for _, generation := range counters {
		mark = max(mark, generation)
	}
	return mark
}

// advanceStored moves the listed categories (every category when none are
// listed) of actor past its high-water mark and records the new mark.
func advanceStored(actor string, listed []string, advancedFor string) {
	counters := readCounters(actor)
	next := highWater(actor, counters) + 1
	if len(listed) == 0 {
		listed = categories
	}
	for _, category := range listed {
		counters[category] = next
	}
	_ = os.MkdirAll("/data/clear-generations-established", 0o700)
	encoded, _ := json.Marshal(map[string]any{"generations": counters})
	_ = os.WriteFile("/data/clear-generations/"+actor+".json", encoded, 0o600)
	tombstone := map[string]any{"highWater": next}
	if advancedFor != "" {
		tombstone["advancedFor"] = advancedFor
	}
	encoded, _ = json.Marshal(tombstone)
	_ = os.WriteFile("/data/clear-generations-established/"+actor+".json", encoded, 0o600)
}

// refusedCategory names the category of the checked writes the fake refuses.
var refusedCategory = map[string]string{"put_history": "history", "put_favorite": "scene_favorites",
	"delete_playlist": "playlists", "put_setting": "settings"}

func main() {
	raw, _ := io.ReadAll(bufio.NewReader(os.Stdin))
	var input request
	_ = json.Unmarshal(raw, &input)
	reply := func(ok bool, payload any) {
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
			"version": input.Version, "requestId": input.RequestID, "ok": ok, "payload": payload, "error": "rejected",
		})
	}
	if input.Kind == "migration" {
		// With /data/record-migrations the fake leaves a file per migration
		// it ran, as a migration that reshapes data would.
		var migration struct {
			Payload struct {
				MigrationID string `json:"migrationId"`
			} `json:"payload"`
		}
		if _, err := os.Stat("/data/record-migrations"); err == nil && json.Unmarshal(raw, &migration) == nil &&
			migration.Payload.MigrationID != "" {
			_ = os.MkdirAll("/data/migrations-done", 0o700)
			_ = os.WriteFile("/data/migrations-done/"+migration.Payload.MigrationID, []byte("migrated"), 0o600)
		}
		reply(true, map[string]any{})
		return
	}
	if releaseScript(input, raw) {
		return
	}
	if input.Kind == "task" && input.Name == "clear-generations" {
		advanceClearGenerations(input, raw, reply)
		return
	}
	if input.Kind != "resource" || input.Name != "home-rails" || input.Actor == nil {
		reply(false, nil)
		return
	}
	actorID = input.Actor.ID
	if _, stored := storedGenerations(); stored && input.Payload.Operation == "clear_categories" &&
		input.Payload.Contract == contract && len(input.Payload.Categories) > 0 {
		advanceStored(actorID, input.Payload.Categories, "")
	}
	// An admin actor asks for the exact request bytes back: the fake refuses
	// and carries stdin verbatim as the error detail, which Core reports in the
	// rejection. Wire characterization tests compare those bytes.
	if input.Actor.Role == "admin" {
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
			"version": input.Version, "requestId": input.RequestID, "ok": false, "error": string(raw),
		})
		return
	}
	if category, checked := refusedCategory[input.Payload.Operation]; checked && input.Payload.ClearGeneration != nil &&
		*input.Payload.ClearGeneration == staleGeneration {
		reply(true, map[string]any{"contract": input.Payload.Contract, "status": "erased", "category": category,
			"clearGenerations": generations()})
		return
	}
	if input.Payload.Operation == "get_resume" {
		getResume(input, reply)
		return
	}
	if collections(input, reply) {
		return
	}
	library := input.Payload.LibraryID
	if len(input.Payload.LibraryIDs) > 0 {
		library = input.Payload.LibraryIDs[0]
	}
	switch library {
	case "hang":
		for {
		}
	case "reject":
		reply(false, nil)
		return
	case "drift":
		reply(true, map[string]any{"contract": "home-rails.v5", "items": []any{}, "clearGenerations": generations()})
		return
	}
	// The scene ID echoes the actor pseudonym; hasMore reports whether a raw
	// subject marker crossed the boundary anywhere in the request.
	items := []map[string]any{{
		"libraryId": library, "sceneId": input.Actor.ID, "positionMs": input.Payload.Limit,
		"durationMs": 60000, "updatedAt": "2026-10-06T12:00:00Z", "createdAt": "2026-10-06T12:00:00Z",
	}}
	reply(true, map[string]any{
		"contract": input.Payload.Contract, "items": items, "clearGenerations": generations(),
		"hasMore": strings.Contains(string(raw), "private-subject") || input.Actor.Role != "user" || input.Method == "" ||
			input.Payload.Contract != contract,
	})
}

// getResume serves the resume read. Scene IDs select the simulated answer:
// "absent" has no row, "drift" echoes the wrong contract, "foreign" answers
// for another scene, and "reject" refuses.
func getResume(input request, reply func(bool, any)) {
	if input.Payload.Contract != contract || input.Method != "GET" {
		reply(false, nil)
		return
	}
	item := map[string]any{"libraryId": input.Payload.LibraryID, "sceneId": input.Payload.SceneID,
		"positionMs": 4242, "durationMs": 60000, "updatedAt": "2026-10-06T12:00:00Z"}
	answered := input.Payload.Contract
	switch input.Payload.SceneID {
	case "absent":
		reply(true, map[string]any{"contract": answered, "item": nil, "clearGenerations": generations()})
		return
	case "drift":
		answered = "home-rails.v1"
	case "foreign":
		item["sceneId"] = "other-scene"
	case "reject":
		reply(false, nil)
		return
	}
	reply(true, map[string]any{"contract": answered, "item": item, "clearGenerations": generations()})
}

// collections serves the account collections and the clear-generation
// operations with fixed rows. The kind "studios" answers an invalid row,
// playlist "absent" has no row, and playlist "foreign" answers for another
// playlist.
func collections(input request, reply func(bool, any)) bool {
	const at = "2026-10-06T12:00:00Z"
	payload := input.Payload
	result := map[string]any{"contract": payload.Contract, "clearGenerations": generations()}
	switch payload.Operation {
	case "get_recommendation_feedback":
		result["items"] = []any{}
	case "list_entity_favorites":
		name := "Entity"
		if payload.Kind == "studios" {
			name = ""
		}
		result["items"] = []map[string]any{{"id": payload.Kind + "-1", "name": name, "createdAt": at}}
	case "get_setting":
		result["item"] = nil
		if payload.Document == "visual" {
			result["item"] = map[string]any{"value": map[string]any{"thumbnailSize": "small"}, "updatedAt": at}
		}
	case "list_playlists":
		result["items"] = []map[string]any{{"id": "list-1", "name": "List", "description": nil, "itemCount": 1,
			"firstSceneId": "scene-a", "createdAt": at, "updatedAt": at}}
	case "get_playlist", "put_playlist":
		id, name := payload.PlaylistID, "List"
		if payload.Playlist != nil {
			name = payload.Playlist.Name
		}
		if id == "foreign" {
			id = "other-list"
		}
		result["item"] = map[string]any{"id": id, "name": name, "description": nil, "createdAt": at, "updatedAt": at,
			"items": []map[string]any{{"id": "item-1", "sceneId": "scene-a", "addedAt": at}}}
		if payload.PlaylistID == "absent" {
			result["item"] = nil
		}
	case "list_history":
		result["items"] = []map[string]any{{"sceneId": "scene-a", "viewedAt": at, "watchedSeconds": 10, "playCount": 1}}
	case "put_entity_favorite", "delete_entity_favorite", "clear_entity_favorites", "put_setting", "delete_setting",
		"delete_playlist", "put_history", "clear_history", "erase_user_data", "clear_categories", "get_clear_generations",
		"put_resume", "delete_resume", "put_favorite", "delete_favorite":
	default:
		return false
	}
	if payload.Contract != contract {
		reply(false, nil)
		return true
	}
	reply(true, result)
	return true
}

// releaseScript serves release-following, release-schedule and
// performer-releases calls when a test has left /data/release-script.json in
// the workspace; without it every release call is refused. The fake records
// the exact request bytes in /data/release-wire.json, which the host publishes
// after an accepted call, and answers with the scripted reply. The
// performer-releases source has no durable workspace, so with echoTitles it
// carries the request bytes back as item titles instead.
func releaseScript(input request, raw []byte) bool {
	release := input.Kind == "resource" && (input.Name == "release-following" || input.Name == "performer-releases") ||
		input.Kind == "task" && input.Name == "release-schedule"
	if !release {
		return false
	}
	encoded, err := os.ReadFile("/data/release-script.json")
	if err != nil {
		return false
	}
	var script struct {
		OK         bool                       `json:"ok"`
		Answer     json.RawMessage            `json:"answer"`
		Answers    map[string]json.RawMessage `json:"answers"`
		EchoTitles bool                       `json:"echoTitles"`
	}
	if json.Unmarshal(encoded, &script) != nil {
		return false
	}
	_ = os.WriteFile("/data/release-wire.json", raw, 0o600)
	answer := script.Answer
	// answers, when given, holds one answer per surface name.
	if named, ok := script.Answers[input.Name]; ok {
		answer = named
	}
	if script.EchoTitles {
		wire := strings.TrimSpace(string(raw))
		items := []map[string]any{}
		for index := 0; wire != ""; index++ {
			size := min(400, len(wire))
			items = append(items, map[string]any{"externalId": "Wire" + strconv.Itoa(index), "code": "WIRE",
				"title": wire[:size], "date": "2026-01-01"})
			wire = wire[size:]
		}
		answer, _ = json.Marshal(map[string]any{"contract": "performer-releases.v1", "outcome": "ok", "items": items})
	}
	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
		"version": input.Version, "requestId": input.RequestID, "ok": script.OK, "payload": answer, "error": "rejected",
	})
	return true
}

// advanceClearGenerations serves the system-only clear-generations task the
// way the plugin does after a restore: two batches per restore ID (remaining
// 1, then 0), idempotent once done. Every call appends the request bytes to
// /data/clear-generations-calls.log. A /data/clear-generations/corrupt file
// makes it refuse (ok:false), like a malformed counter file.
func advanceClearGenerations(input request, raw []byte, reply func(bool, any)) {
	var command struct {
		Contract  string `json:"contract"`
		Operation string `json:"operation"`
		RestoreID string `json:"restoreId"`
	}
	if input.Actor == nil || input.Actor.Role != "system" {
		reply(false, nil)
		return
	}
	var envelope struct {
		Payload json.RawMessage `json:"payload"`
	}
	_ = json.Unmarshal(raw, &envelope)
	if json.Unmarshal(envelope.Payload, &command) != nil || command.Contract != contract ||
		command.Operation != "advance_all_clear_generations" || command.RestoreID == "" {
		reply(false, nil)
		return
	}
	log, _ := os.OpenFile("/data/clear-generations-calls.log", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	_, _ = log.Write(append(envelope.Payload, '\n'))
	_ = log.Close()
	if _, err := os.Stat("/data/clear-generations/corrupt"); err == nil {
		reply(false, nil)
		return
	}
	// /data/slow-advance makes every batch take a moment.
	if _, err := os.Stat("/data/slow-advance"); err == nil {
		time.Sleep(300 * time.Millisecond)
	}
	statePath := "/data/clear-generations-advance-" + command.RestoreID
	stored, _ := os.ReadFile(statePath)
	calls, _ := strconv.Atoi(string(stored))
	calls++
	if _, err := os.Stat("/data/stored-generations"); err == nil && calls == 1 {
		entries, _ := os.ReadDir("/data/clear-generations")
		for _, entry := range entries {
			if actor, ok := strings.CutSuffix(entry.Name(), ".json"); ok && !entry.IsDir() {
				advanceStored(actor, nil, command.RestoreID)
			}
		}
	}
	_ = os.WriteFile(statePath, []byte(strconv.Itoa(calls)), 0o600)
	reply(true, map[string]any{"contract": contract, "actors": 2, "advanced": min(calls, 2), "established": 0,
		"remaining": max(0, 2-calls)})
}
