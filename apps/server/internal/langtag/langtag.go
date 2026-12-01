// Package langtag reads BCP 47 language tags: a language with an optional
// script and region, the form clients and plugins send.
package langtag

import "strings"

// Normalize returns tag in canonical case ("pt-BR", "zh-Hant"). Empty and
// "und" are undetermined and return "". ok is false for anything else.
func Normalize(tag string) (string, bool) {
	tag = strings.TrimSpace(tag)
	if tag == "" {
		return "", true
	}
	if len(tag) > 16 {
		return "", false
	}
	parts := strings.Split(tag, "-")
	if len(parts) > 3 || !letters(parts[0]) || len(parts[0]) < 2 || len(parts[0]) > 3 {
		return "", false
	}
	language := strings.ToLower(parts[0])
	if language == "und" {
		if len(parts) > 1 {
			return "", false
		}
		return "", true
	}
	out := []string{language}
	rest := parts[1:]
	if len(rest) > 0 && len(rest[0]) == 4 && letters(rest[0]) {
		out = append(out, strings.ToUpper(rest[0][:1])+strings.ToLower(rest[0][1:]))
		rest = rest[1:]
	}
	if len(rest) > 0 {
		region := rest[0]
		switch {
		case len(region) == 2 && letters(region):
			out = append(out, strings.ToUpper(region))
		case len(region) == 3 && digits(region):
			out = append(out, region)
		default:
			return "", false
		}
		rest = rest[1:]
	}
	if len(rest) > 0 {
		return "", false
	}
	return strings.Join(out, "-"), true
}

func letters(value string) bool {
	return value != "" && strings.IndexFunc(value, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z')
	}) < 0
}

func digits(value string) bool {
	return value != "" && strings.IndexFunc(value, func(r rune) bool { return r < '0' || r > '9' }) < 0
}
