package storage

import (
	"slices"
	"strings"
)

// No kind contributes more than limit+1 entries. Seek and limit before the
// global merge, so name and date indexes can stop at each branch's page.
func discoveryBrowsePage(branches []discoveryBranch, p SearchCatalogParams, ready bool) (string, []any) {
	dir, op := " ASC", ">"
	if p.Direction == "desc" {
		dir, op = " DESC", "<"
	}
	column := map[string]string{"name": "sort_name", "created_at": "created_at", "updated_at": "updated_at"}[p.Sort]
	order := column + dir + ",kind" + dir + ",id" + dir
	var ctes, counts, pages []string
	var args, countArgs, pageArgs []any
	filter, _ := sceneFilterSQL(p, "scene")
	blocks := p.blocks()
	for _, b := range branches {
		// A viewer's blocks leave images, galleries and their folders out of the totals and the page.
		target, blocked := blockedGalleries, !blocks.Empty() && (b.kind == DiscoveryImage || b.kind == DiscoveryGallery || b.kind == DiscoveryFolder)
		if b.kind == DiscoveryImage {
			target = blockedImages
		}
		source := b.query
		if p.DescriptionState != "any" {
			source = "SELECT * FROM (" + source + ") described WHERE description_present"
			if p.DescriptionState == "missing" {
				source += " IS FALSE"
			}
		}
		if b.kind == DiscoveryImage && ready && (p.ResultMode != "counts" || p.DescriptionState != "any") {
			ctes = append(ctes, `visible_images AS NOT MATERIALIZED (SELECT ci.id,ci.title,ci.description,m.created_at,m.image_updated_at AS updated_at,m.image_name
     FROM browse_page_members m JOIN catalog_images ci ON ci.id=m.id AND ci.library_id=m.library_id
     WHERE m.kind='image' AND m.library_id=?)`)
			args = append(args, p.LibraryID)
		}
		if p.ResultMode != "items" {
			from, values := "("+source+") c", b.args
			if p.DescriptionState == "any" {
				switch b.kind {
				case DiscoveryImage:
					if ready {
						from, values = "browse_page_members WHERE kind='image' AND library_id=?", []any{p.LibraryID}
					}
				case DiscoveryGallery:
					from, values = "discovery_gallery_names WHERE library_id=?", []any{p.LibraryID}
				case DiscoveryFile:
					from, values = "file_locations WHERE library_id=?", []any{p.LibraryID}
				}
			}
			// In the only library, every marker and merge belongs to that
			// library by FK. Each merged source occurs once. Materialize the
			// conditional scalar outside the parallel UNION so workers don't
			// eagerly initialize both count plans.
			if blocked {
				from, values = blocks.allowedCountSQL(target, "SELECT id FROM "+from, values)
				counts = append(counts, "SELECT ?::text AS kind,total FROM ("+from+") allowed(total)")
				countArgs = append(append(countArgs, b.kind), values...)
			} else if (b.kind == DiscoveryMarker || b.kind == DiscoveryScene) && filter == "" && p.DescriptionState == "any" {
				name := string(b.kind) + "_total"
				fast := "(SELECT count(*) FROM scene_markers)"
				if b.kind == DiscoveryScene {
					fast = "(SELECT count(*) FROM scenes) - (SELECT count(*) FROM scene_identity_merges)"
				}
				ctes = append(ctes, name+` AS MATERIALIZED (SELECT ?::text AS kind,CASE WHEN NOT EXISTS (SELECT 1 FROM libraries WHERE id<>?)
      THEN `+fast+` ELSE (SELECT count(*) FROM `+from+`) END AS total)`)
				args = append(args, b.kind, p.LibraryID)
				args = append(args, values...)
				counts = append(counts, "SELECT * FROM "+name)
			} else {
				counts = append(counts, "SELECT ?::text AS kind,count(*) AS total FROM "+from)
				countArgs = append(countArgs, b.kind)
				countArgs = append(countArgs, values...)
			}
		}
		if p.ResultMode == "counts" {
			continue
		}
		predicates := []string{"TRUE"}
		if b.kind == DiscoveryFile && p.Sort == "name" {
			predicates = []string{"octet_length(sort_name)<=2048", "octet_length(sort_name)>2048"}
		}
		for _, pred := range predicates {
			rowArgs := slices.Clone(b.args)
			if p.HasCursor {
				pred += " AND (" + column + ",kind,id) " + op + " (?,?,?)"
				rowArgs = append(rowArgs, p.AfterValue, p.AfterKind, p.AfterID)
			}
			rows, order := "SELECT * FROM ("+source+") candidate WHERE "+pred, column+dir+",id"+dir
			if blocked {
				rows, rowArgs = blocks.allowedPageSQL(target, rows, rowArgs, order, p.Limit+1)
			} else {
				rows += " ORDER BY " + order + " LIMIT ?"
				rowArgs = append(rowArgs, p.Limit+1)
			}
			pages, pageArgs = append(pages, "("+rows+")"), append(pageArgs, rowArgs...)
		}
	}
	totals := "SELECT '{}'::text AS value"
	if len(counts) > 0 {
		ctes = append(ctes, "counted AS ("+strings.Join(counts, " UNION ALL ")+")")
		args = append(args, countArgs...)
		totals = "SELECT COALESCE(json_object_agg(kind,total) FILTER (WHERE total>0),'{}')::text AS value FROM counted"
	}
	if p.ResultMode == "counts" {
		return "WITH " + strings.Join(ctes, ",") + " SELECT value,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL FROM (" + totals + ") counts", args
	}
	ctes = append(ctes, "page AS (SELECT * FROM ("+strings.Join(pages, " UNION ALL ")+") heads ORDER BY "+order+" LIMIT ?)")
	query := "WITH " + strings.Join(ctes, ",") + `
 SELECT counts.value,page.kind,page.id,page.title,page.subtitle,page.created_at,page.updated_at,page.` + column + `,page.score
 FROM (` + totals + `) counts LEFT JOIN page ON TRUE ORDER BY ` + order
	return query, append(append(args, pageArgs...), p.Limit+1)
}
