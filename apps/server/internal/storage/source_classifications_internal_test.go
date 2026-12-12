package storage

import "testing"

func TestSuggestSourceType(t *testing.T) {
	for _, test := range []struct {
		path, kind string
		vr         bool
	}{
		{"/media/vr", "scene", true},
		{"/media/vr/archive", "scene", true},
		{"/media/scenes", "scene", false},
		{"/media/movies", "film", false},
		{"/media/movies/scenes", "film", false},
		{"/media/scenes/movies", "scene", false},
		{"/media/vr-old/archive", "mixed", false},
		{"/media/vr/scenes", "scene", true},
		{"/media/scenes/v3hd", "scene", false},
		{"/media/scenes/new", "scene", false},
		{"/media/scenes/hd", "scene", false},
		{"/media/scenes/4k", "scene", false},
		{"/media/vr/scenes-v2", "scene", true},
		{"/media/movies/hd", "film", false},
		{"/media/movies/softcore", "film", false},
		{"/media/MOVIES/softcore", "film", false},
		{"/movies/scenes", "mixed", false},
		{"/media/movies-old", "mixed", false},
		{"/media/scenes-v2-backup", "mixed", false},
		{`D:\Galleries\photos`, "gallery", false},
	} {
		if kind, vr := suggestSourceType(test.path); kind != test.kind || vr != test.vr {
			t.Errorf("%s got %s VR=%t, want %s VR=%t", test.path, kind, vr, test.kind, test.vr)
		}
	}
}
