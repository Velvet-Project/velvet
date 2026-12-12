package httpapi

import (
	"net/http/httptest"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestReleaseYearFilter(t *testing.T) {
	for _, year := range []string{"1997", "97", "0000", "2000-12-01", "10000", "-123"} {
		req := httptest.NewRequest("GET", "/?releaseYear="+year, nil)
		response := httptest.NewRecorder()
		var params storage.ListScenesPageParams
		ok := new(Handler).parseSceneBrowseFilters(response, req, req.URL.Query(), &params)
		if year == "1997" {
			if !ok || params.ReleaseYear != 1997 || params.CreatedAfter != nil {
				t.Fatalf("release year parsed as %+v", params)
			}
		} else if ok || response.Code != 400 {
			t.Errorf("accepted year %s", year)
		}
	}
}
