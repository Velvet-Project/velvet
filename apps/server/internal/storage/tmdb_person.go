package storage

import (
	"net/url"
	"strconv"
	"strings"
)

const tmdbPersonNamespace = "plugin-tmdb:person"

// TMDB uses separate numeric ID spaces for people, titles and companies.
func TMDBPersonURL(namespace, id string) string {
	if namespace != tmdbPersonNamespace || !ValidTMDBPersonID(id) {
		return ""
	}
	return "https://www.themoviedb.org/person/" + id
}

func ValidTMDBPersonID(id string) bool {
	n, err := strconv.ParseInt(id, 10, 64)
	return err == nil && n > 0 && strconv.FormatInt(n, 10) == id
}

// Only the current StashDB profile may corroborate a TMDB credit. Ignore
// conflicting links, old claims, query parameters and titles with the same ID.
func stashTMDBPerson(links []string) string {
	var found string
	for _, link := range links {
		u, err := url.Parse(strings.TrimSpace(link))
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil {
			continue
		}
		host := strings.ToLower(u.Host)
		if host != "www.themoviedb.org" && host != "themoviedb.org" {
			continue
		}
		segment, ok := strings.CutPrefix(strings.TrimSuffix(u.EscapedPath(), "/"), "/person/")
		if !ok || strings.Contains(segment, "/") {
			continue
		}
		id, slug, hasSlug := strings.Cut(segment, "-")
		if (hasSlug && slug == "") || TMDBPersonURL(tmdbPersonNamespace, id) == "" {
			continue
		}
		if found != "" && found != id {
			return ""
		}
		found = id
	}
	return found
}

func (profile performerProfile) linksTMDBPerson(other performerProfile) bool {
	ids := other.namespaces[tmdbPersonNamespace]
	return profile.stashTMDBID != "" && profile.holdsStashDBID() && len(ids) == 1 && ids[0] == profile.stashTMDBID && len(profile.namespaces[tmdbPersonNamespace]) == 0
}
