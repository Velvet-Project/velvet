package storage

import "testing"

func TestTMDBPersonEvidence(t *testing.T) {
	for _, tc := range []struct {
		link string
		want string
	}{
		{"https://www.themoviedb.org/person/123-example-name?language=en", "123"},
		{"http://themoviedb.org/person/123/", "123"},
		{"https://themoviedb.org/movie/123", ""},
		{"https://themoviedb.org/person/123/credits", ""},
		{"https://themoviedb.org/person/1234?id=123", "1234"},
		{"https://themoviedb.org.example/person/123", ""},
		{"https://themoviedb.org/person/123foo", ""},
		{"https://themoviedb.org/person/0", ""},
	} {
		if got := stashTMDBPerson([]string{tc.link}); got != tc.want {
			t.Errorf("%s: got %q want %q", tc.link, got, tc.want)
		}
	}
	if stashTMDBPerson([]string{"https://themoviedb.org/person/123", "https://themoviedb.org/person/456"}) != "" {
		t.Fatal("ambiguous person links")
	}
	if TMDBPersonURL("plugin-tmdb:person", "123") != "https://www.themoviedb.org/person/123" || TMDBPersonURL("plugin-tmdb:company", "123") != "" {
		t.Fatal("unexpected profile URL")
	}
}
