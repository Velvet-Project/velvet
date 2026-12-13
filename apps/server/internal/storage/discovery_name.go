package storage

import (
	"slices"
	"strings"
)

// No kind can contribute more than limit+1 entries to a global page. Apply
// the cursor and limit inside each ordered index scan, then merge the heads.
// Counts use the same scope but never the cursor or the page limit.
func discoveryNamePage(branches []discoveryBranch, p SearchCatalogParams) (string, []any) {
	dir, op := " ASC", ">"
	if p.Direction == "desc" {
		dir, op = " DESC", "<"
	}
	order := "sort_name" + dir + ",kind" + dir + ",id" + dir
	var counts, pages []string
	var countArgs, pageArgs []any
	for _, b := range branches {
		source, args := b.query, b.args
		countFrom := "(" + source + ") c"
		predicates := []string{"TRUE"}
		switch b.kind {
		case DiscoveryImage:
			countFrom = "browse_page_members WHERE kind='image' AND library_id=?"
			args = []any{p.LibraryID}
		case DiscoveryFile:
			// The non-null source FK guarantees one source for every location.
			countFrom = "file_locations WHERE library_id=?"
			args = []any{p.LibraryID}
			predicates = []string{"octet_length(sort_name)<=2048", "octet_length(sort_name)>2048"}
		}
		counts = append(counts, "SELECT ?::text AS kind,count(*) AS total FROM "+countFrom+" HAVING count(*)>0")
		countArgs = append(countArgs, b.kind)
		countArgs = append(countArgs, args...)
		for _, pred := range predicates {
			pageArgs = append(pageArgs, b.args...)
			if p.HasCursor {
				pred += " AND (sort_name,kind,id) " + op + " (?,?,?)"
				pageArgs = append(pageArgs, p.AfterValue, p.AfterKind, p.AfterID)
			}
			pages = append(pages, "(SELECT * FROM ("+source+") candidate WHERE "+pred+" ORDER BY sort_name"+dir+",id"+dir+" LIMIT ?)")
			pageArgs = append(pageArgs, p.Limit+1)
		}
	}
	prefix := ""
	if slices.Contains(p.Kinds, DiscoveryImage) {
		prefix = `visible_images AS NOT MATERIALIZED (SELECT ci.*,m.image_name FROM browse_page_members m
     JOIN catalog_images ci ON ci.id=m.id AND ci.library_id=m.library_id
     WHERE m.kind='image' AND m.library_id=?),`
		countArgs = append([]any{p.LibraryID}, countArgs...)
	}
	query := "WITH " + prefix + " counted AS (" + strings.Join(counts, " UNION ALL ") + `),
 page AS (SELECT * FROM (` + strings.Join(pages, " UNION ALL ") + ") heads ORDER BY " + order + ` LIMIT ?)
 SELECT counts.value,page.kind,page.id,page.title,page.subtitle,page.created_at,page.updated_at,page.sort_name,page.score
 FROM (SELECT COALESCE(json_object_agg(kind,total),'{}')::text AS value FROM counted) counts
 LEFT JOIN page ON TRUE ORDER BY ` + order
	return query, append(append(countArgs, pageArgs...), p.Limit+1)
}
