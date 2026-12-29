package storage

import (
	"context"
	"testing"
	"time"
)

// Scene lists, details and search cards pick the same current claim and asset, whatever older, empty, expired or
// unfinished ones lie around it.
func TestScenePagesPickCurrentClaimsAndAssets(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newDiscoveryCardsFixture(t, testDSN(t), 16, 1)
	database := fixture.database
	database.claimClock = func() time.Time { return time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC) }
	exec := func(query string, arguments ...any) {
		t.Helper()
		if _, err := database.sql.Exec(query, arguments...); err != nil {
			t.Fatal(err)
		}
	}
	scene := func(index int) string { return fixture.scenes[index].ID }
	exec(`INSERT INTO metadata_providers (id,library_id,provider_key,name,provider_version,endpoint,secret_reference,
		allowed_fields_json,enabled,outbound_enabled,include_drafts,include_fingerprints,timeout_ms,max_retries,
		max_result_bytes,created_at,updated_at,adapter_kind,plugin_id)
		SELECT k,$1,k,k,'1','https://example.invalid','','[]',true,true,false,false,1000,0,1000,
		'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z',CASE k WHEN 'tmdb' THEN 'tmdb' ELSE 'plugin' END,'rules.'||k FROM unnest(ARRAY['tmdb','other','more']) k`, fixture.library.ID)
	// The first scene of the fixture has an override of its release date.
	exec(`UPDATE scenes SET content_type_override='film' WHERE id IN ($1,$2)`, scene(8), scene(9))
	type claim struct {
		scene               int
		id, provider, field string
		value, observed     string
		authority           int
	}
	for _, item := range []claim{
		{0, "a", "other", "release_date", `"2020-01-01"`, "2026-02-01T00:00:00Z", 50},
		// Empty, blank and invalid descriptions keep the older text; a new text replaces it.
		{1, "a", "other", "details", `"Text"`, "2026-02-01T00:00:00Z", 50},
		{1, "b", "other", "details", `""`, "2026-03-01T00:00:00Z", 50},
		{2, "a", "other", "details", `"Text"`, "2026-02-01T00:00:00Z", 50},
		{2, "b", "other", "details", `" \t\n "`, "2026-03-01T00:00:00Z", 50},
		{3, "a", "other", "description", `"Text"`, "2026-02-01T00:00:00Z", 50},
		{3, "b", "other", "description", `{"broken`, "2026-03-01T00:00:00Z", 50},
		{4, "a", "other", "details", `"Text"`, "2026-02-01T00:00:00Z", 50},
		{4, "b", "other", "details", `"New text"`, "2026-03-01T00:00:00Z", 50},
		// An empty value withdraws the provider's older one, and another provider supplies the field.
		{5, "a", "other", "release_date", `"2021-01-01"`, "2026-02-01T00:00:00Z", 90},
		{5, "b", "other", "release_date", `""`, "2026-03-01T00:00:00Z", 90},
		{5, "c", "more", "release_date", `"2022-02-02"`, "2026-01-01T00:00:00Z", 50},
		{5, "d", "other", "code", `"OLD"`, "2026-02-01T00:00:00Z", 90},
		{5, "e", "other", "code", `""`, "2026-03-01T00:00:00Z", 90},
		// Equal times: the higher id. Within one second: the later fraction, whose text sorts first.
		{6, "a", "other", "release_date", `"2021-01-01"`, "2026-02-01T00:00:00Z", 50},
		{6, "b", "other", "release_date", `"2022-02-02"`, "2026-02-01T00:00:00Z", 50},
		{7, "b", "other", "release_date", `"2021-01-01"`, "2026-02-01T00:00:00Z", 50},
		{7, "a", "other", "release_date", `"2022-02-02"`, "2026-02-01T00:00:00.1Z", 50},
		// A film: TMDB's date while it is valid. An expired one hides its provider's older claims, not another's.
		{8, "a", "tmdb", "release_date", `"2023-03-03"`, "2026-05-01T00:00:00Z", 90},
		{8, "b", "other", "release_date", `"2021-01-01"`, "2026-02-01T00:00:00Z", 50},
		{9, "a", "other", "release_date", `"2021-01-01"`, "2025-01-01T00:00:00Z", 50},
		{9, "b", "tmdb", "release_date", `"2023-03-03"`, "2025-10-01T00:00:00Z", 90},
		// Not a film: TMDB's date never shows.
		{10, "a", "tmdb", "release_date", `"2023-03-03"`, "2026-05-01T00:00:00Z", 90},
		{10, "b", "other", "release_date", `"2021-01-01"`, "2026-02-01T00:00:00Z", 50},
	} {
		exec(`INSERT INTO scene_provider_metadata_claims (id,scene_id,provider_id,field_name,value_json,evidence_json,
			evidence_digest,confidence,authority,observed_at,created_at) VALUES ($1,$2,$3,$4,$5,'{}',$1,1,$6,$7,$7)`,
			scene(item.scene)[:20]+item.field+item.id, scene(item.scene), item.provider, item.field, item.value, item.authority, item.observed)
	}
	exec(`INSERT INTO media_blobs (id,sha256,size_bytes,created_at) VALUES ('earlier',repeat('e',64),1,'2026-01-01T00:00:00Z')`)
	type asset struct {
		scene                     int
		id, kind, version, status string
		parameters, created       string
		earlierFile               bool
	}
	montage := `{"segmentStarts":[1]}`
	for _, item := range []asset{
		// A ready preview stays while newer ones wait, run or failed.
		{1, "ready", "preview", "preview-video-v3", "ready", montage, "2026-01-01T00:00:00Z", false},
		{1, "pending", "preview", "preview-video-v3", "pending", montage, "2026-01-02T00:00:00Z", false},
		{1, "running", "preview", "preview-video-v3", "running", montage, "2026-01-03T00:00:00Z", false},
		{1, "failed", "preview", "preview-video-v3", "failed", montage, "2026-01-04T00:00:00Z", false},
		// Without a ready one, the newest.
		{2, "failed", "preview", "preview-video-v3", "failed", montage, "2026-01-01T00:00:00Z", false},
		{2, "pending", "preview", "preview-video-v3", "pending", montage, "2026-01-02T00:00:00Z", false},
		// Any ready montage before a clip someone asked for; that before an unfinished montage; clips by age.
		{3, "clip", "preview", explicitPreviewGeneratorVersion, "ready", `{}`, "2026-01-02T00:00:00Z", false},
		{3, "montage", "preview", "preview-video-v3", "ready", montage, "2026-01-01T00:00:00Z", false},
		{4, "clip", "preview", explicitPreviewGeneratorVersion, "ready", `{}`, "2026-01-01T00:00:00Z", false},
		{4, "montage", "preview", "preview-video-v3", "pending", montage, "2026-01-02T00:00:00Z", false},
		{5, "old", "preview", explicitPreviewGeneratorVersion, "ready", `{}`, "2026-01-01T00:00:00Z", false},
		{5, "new", "preview", explicitPreviewGeneratorVersion, "pending", `{}`, "2026-01-02T00:00:00Z", false},
		// Equal times: the higher id. A preview of an earlier file does not count.
		{6, "a", "preview", "preview-video-v3", "ready", montage, "2026-01-01T00:00:00Z", false},
		{6, "b", "preview", "preview-video-v3", "ready", montage, "2026-01-01T00:00:00Z", false},
		{7, "current", "preview", "preview-video-v3", "ready", montage, "2026-01-01T00:00:00Z", false},
		{7, "earlier", "preview", "preview-video-v3", "ready", montage, "2026-01-02T00:00:00Z", true},
		// A newer manifest of an earlier file hides the current one; an older one does not.
		{8, "current", "vtt", "seek-vtt-v1", "ready", `{}`, "2026-01-01T00:00:00Z", false},
		{8, "earlier", "vtt", "seek-vtt-v1", "ready", `{}`, "2026-01-02T00:00:00Z", true},
		{9, "current", "vtt", "seek-vtt-v1", "pending", `{}`, "2026-01-02T00:00:00Z", false},
		{9, "earlier", "vtt", "seek-vtt-v1", "ready", `{}`, "2026-01-01T00:00:00Z", true},
		// A stereo preview beside the flat one, ready before waiting too.
		{10, "flat", "preview", "preview-video-v3", "ready", montage, "2026-01-01T00:00:00Z", false},
		{10, "stereo", "preview_stereo", "stereo", "ready", `{"stereo":{"packing":"side_by_side"}}`, "2026-01-01T00:00:00Z", false},
		{10, "waiting", "preview_stereo", "stereo", "pending", `{"stereo":{"packing":"side_by_side"}}`, "2026-01-02T00:00:00Z", false},
	} {
		id := scene(item.scene)[:20] + item.kind[:3] + item.kind[len(item.kind)-3:] + item.id
		exec(`INSERT INTO generated_assets (id,library_id,blob_id,asset_type,generator_version,parameters_json,identity_digest,
			status,attempt_count,created_at,updated_at) SELECT $1::text,$2,CASE WHEN $3 THEN 'earlier' ELSE r.blob_id END,$4,$5,$6,$1::text,$7,1,$8,$8
			FROM renditions r JOIN presentations p ON p.id=r.presentation_id JOIN editions e ON e.id=p.edition_id WHERE e.scene_id=$9`,
			id, fixture.library.ID, item.earlierFile, item.kind, item.version, item.parameters, item.status, item.created, scene(item.scene))
		exec(`INSERT INTO generated_asset_renditions (asset_id,rendition_id) SELECT $1,r.id
			FROM renditions r JOIN presentations p ON p.id=r.presentation_id JOIN editions e ON e.id=p.edition_id WHERE e.scene_id=$2`,
			id, scene(item.scene))
	}
	assetID := func(index int, name string) string { return scene(index)[:20] + name }
	type answer struct{ date, code, description, preview, previewState, scrubber, stereo string }
	want := map[int]answer{
		0:  {date: "2024-05-06", previewState: "missing", scrubber: "missing"},
		1:  {description: "Text", preview: assetID(1, "preiewready"), previewState: "ready", scrubber: "missing"},
		2:  {description: "Text", preview: assetID(2, "preiewpending"), previewState: "pending", scrubber: "missing"},
		3:  {description: "Text", preview: assetID(3, "preiewmontage"), previewState: "ready", scrubber: "missing"},
		4:  {description: "New text", preview: assetID(4, "preiewclip"), previewState: "ready", scrubber: "missing"},
		5:  {date: "2022-02-02", preview: assetID(5, "preiewnew"), previewState: "pending", scrubber: "missing"},
		6:  {date: "2022-02-02", preview: assetID(6, "preiewb"), previewState: "ready", scrubber: "missing"},
		7:  {date: "2022-02-02", preview: assetID(7, "preiewcurrent"), previewState: "ready", scrubber: "missing"},
		8:  {date: "2023-03-03", previewState: "missing", scrubber: "missing"},
		9:  {date: "2021-01-01", previewState: "missing", scrubber: "pending"},
		10: {date: "2021-01-01", preview: assetID(10, "preiewflat"), previewState: "ready", scrubber: "missing", stereo: assetID(10, "prereostereo")},
		11: {previewState: "missing", scrubber: "missing"},
	}
	ids, results := []string{}, []DiscoveryResult{}
	for index := range want {
		ids = append(ids, scene(index))
		results = append(results, DiscoveryResult{Kind: DiscoveryScene, ID: scene(index)})
	}
	listed, err := database.ListScenesPage(ctx, ListScenesPageParams{LibraryID: fixture.library.ID, Limit: 50, SceneIDs: ids})
	if err != nil {
		t.Fatal(err)
	}
	cards, _, err := database.DiscoveryCards(ctx, unhurried, fixture.library.ID, results)
	if err != nil {
		t.Fatal(err)
	}
	inList, inCards := map[string]Scene{}, map[string]*Scene{}
	for _, item := range listed.Items {
		inList[item.ID] = item
	}
	for _, card := range cards {
		inCards[card.Scene.ID] = card.Scene
	}
	for index, expected := range want {
		item := inList[scene(index)]
		if got := (answer{item.ReleaseDate, item.StudioCode, item.Description, item.PreviewAssetID, item.PreviewState,
			item.ScrubberState, item.StereoPreviewAssetID}); got != expected {
			t.Errorf("scene %d in the list = %+v, want %+v", index, got, expected)
		}
		if card := inCards[scene(index)]; card.ReleaseDate != expected.date || card.PreviewAssetID != expected.preview ||
			card.PreviewState != expected.previewState {
			t.Errorf("scene %d as a card = %q %q %q, want %+v", index, card.ReleaseDate, card.PreviewAssetID, card.PreviewState, expected)
		}
		detail, err := database.GetCanonicalSceneGraph(ctx, scene(index))
		if err != nil {
			t.Fatal(err)
		}
		if detail.Scene.ReleaseDate != expected.date || detail.Scene.StudioCode != expected.code || detail.Scene.Description != expected.description {
			t.Errorf("scene %d in detail = %q %q %q, want %+v", index, detail.Scene.ReleaseDate, detail.Scene.StudioCode, detail.Scene.Description, expected)
		}
	}
}
