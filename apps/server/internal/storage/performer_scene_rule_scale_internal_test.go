package storage

import (
	"cmp"
	"encoding/json"
	"os"
	"slices"
	"testing"
)

func TestTargetedPerformerSceneCastAtLibraryScale(t *testing.T) {
	t.Parallel()
	if os.Getenv("VELVET_IDENTITY_QUERY_SCALE") != "1" {
		t.Skip("set VELVET_IDENTITY_QUERY_SCALE=1 for the targeted cast query rehearsal")
	}
	f := newSplitFixture(t)
	at := f.now()
	f.sql(`INSERT INTO catalog_entities (id,library_id,kind,name,name_key,match_key,description,created_at,updated_at)
		SELECT 'p-'||i,?,'performer','Performer '||i,'performer '||i,'performer '||i,'',?,?
		FROM generate_series(1,6499) i`, defaultLibraryID, at, at)
	f.sql(`INSERT INTO scenes (id,library_id,title,created_at,updated_at)
		SELECT 's-'||i,?,'Scene '||i,?,? FROM generate_series(1,500000) i`, defaultLibraryID, at, at)
	f.sql(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position)
		SELECT 's-'||i,'p-'||(1+i%6499),0 FROM generate_series(1,500000) i
		UNION ALL SELECT 's-'||i,?,1 FROM generate_series(6499,500000,6499) i`, f.entity)
	f.sql(`INSERT INTO scene_provider_metadata_claims
		(id,scene_id,provider_id,field_name,value_json,evidence_json,evidence_digest,confidence,authority,observed_at,created_at)
		SELECT right(provider, 16) || '-' || i,'s-'||i,provider,'performers',
			json_build_array(json_build_object('performer',json_build_object('id','person-'||(1+i%6499))))::text,
			'{}','cast',1,100,?,?
		FROM generate_series(1,500000) i CROSS JOIN (VALUES (CAST(? AS text)), (CAST(? AS text))) providers(provider)`,
		at, at, f.providers["stashdb"], f.providers["theporndb"])
	f.sql(`ANALYZE`)

	tx, err := f.database.sql.BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(f.ctx, `SET LOCAL jit = off`); err != nil {
		t.Fatal(err)
	}
	query, args := performerSceneCastQuery(f.database.claimResolutionNow(), defaultLibraryID, f.entity)
	type result struct {
		Plan struct {
			Rows float64 `json:"Actual Rows"`
			Hit  int     `json:"Shared Hit Blocks"`
			Read int     `json:"Shared Read Blocks"`
		}
		ExecutionMS float64 `json:"Execution Time"`
		raw         string
	}
	// Warm the linked scenes, then report the median execution time and its full plan.
	var samples []result
	for i := range 6 {
		var raw string
		if err := tx.QueryRowContext(f.ctx, f.database.bind(`EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) `+query), args...).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var explain []result
		if err := json.Unmarshal([]byte(raw), &explain); err != nil {
			t.Fatal(err)
		}
		if i > 0 {
			explain[0].raw = raw
			samples = append(samples, explain[0])
		}
	}
	slices.SortFunc(samples, func(a, b result) int { return cmp.Compare(a.ExecutionMS, b.ExecutionMS) })
	median := samples[len(samples)/2]
	t.Log(median.raw)
	if p := median.Plan; p.Rows != 152 || p.Hit+p.Read > 1500 {
		t.Fatalf("targeted plan returned %.0f rows and visited %d shared blocks", p.Rows, p.Hit+p.Read)
	}
}
