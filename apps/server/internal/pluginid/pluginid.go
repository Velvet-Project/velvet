// Package pluginid holds the official plugin namespaces and the move from
// the legacy namespace to the current one.
package pluginid

import "strings"

const (
	// Prefix is the namespace of official plugin IDs.
	Prefix = "app.velvetproject."
	// LegacyPrefix is the namespace official plugins used before Prefix.
	LegacyPrefix = "app.velvet."
	// maxIDLength is the longest plugin ID Core accepts.
	maxIDLength = 160
)

// Canonical is the current ID of a legacy official ID, and true; any other
// ID comes back unchanged with false. A legacy ID whose current form would
// be too long is not moved.
func Canonical(id string) (string, bool) {
	if !Legacy(id) {
		return id, false
	}
	moved := Prefix + id[len(LegacyPrefix):]
	if len(moved) > maxIDLength {
		return id, false
	}
	return moved, true
}

// Legacy reports whether id is in the legacy official namespace.
func Legacy(id string) bool {
	return strings.HasPrefix(id, LegacyPrefix) && len(id) > len(LegacyPrefix)
}

// SystemSubject is the actor subject Core uses for a plugin's own work.
func SystemSubject(id string) string { return "system:extension:" + id }

// CanonicalSubject moves the plugin ID inside a legacy system subject.
func CanonicalSubject(subject string) string {
	id, found := strings.CutPrefix(subject, SystemSubject(""))
	if !found {
		return subject
	}
	if moved, ok := Canonical(id); ok {
		return SystemSubject(moved)
	}
	return subject
}
