package problemreports

import (
	"regexp"
	"sort"
	"strings"
)

// The part schema: every value a report part may hold is typed.
// A string is one of an enum or in a named format, a number is bounded and
// only where the schema has a number, and nothing is free text: the recent
// logs are event codes from a closed, versioned list with typed fields, never
// a message. The user's description is the only free text a report carries.
//
// The schema is published as api/fixtures/problem-report-schema.json (a test
// holds the file to this declaration), which Web and the native clients
// validate against before they send.

// SchemaVersion is the event list's version. A client sends it as
// logs.eventsVersion; adding an event or a field type is a new version.
// Version 2 types each event's fields by name, closes every code to a
// published list and adds api.network_failed.
const SchemaVersion = 2

// Node is one place in the schema.
//
//   - "object": Fields are the only fields it keeps; Required ones must
//     survive or the object is dropped; Check names a cross-field rule.
//   - "array": Items, at most MaxItems (a longer array fails the part).
//   - "string": in Format (see Formats), one of Enum, or one of the published
//     List (see Lists); a string that is not, where the node has a Fallback,
//     becomes the Fallback ("other").
//   - "integer", "number": between Minimum and Maximum.
//   - "boolean".
//   - "anyOf": the first of AnyOf that keeps the value.
//   - "eventFields": a log entry's fields, as its event defines them.
//   - "errorCode": an error entry's code, as its source defines it.
type Node struct {
	Type     string           `json:"type"`
	Format   string           `json:"format,omitempty"`
	Enum     []string         `json:"enum,omitempty"`
	List     string           `json:"list,omitempty"`
	Fallback string           `json:"fallback,omitempty"`
	Minimum  *float64         `json:"minimum,omitempty"`
	Maximum  *float64         `json:"maximum,omitempty"`
	Fields   map[string]*Node `json:"fields,omitempty"`
	Required []string         `json:"required,omitempty"`
	Check    string           `json:"check,omitempty"`
	Items    *Node            `json:"items,omitempty"`
	MaxItems int              `json:"maxItems,omitempty"`
	AnyOf    []*Node          `json:"anyOf,omitempty"`
}

// Event is one event code: the module it comes from, its level, and the
// only fields it may carry, each with its type (a FieldTypes name).
type Event struct {
	Source string            `json:"source"`
	Level  string            `json:"level"`
	Fields map[string]string `json:"fields"`
}

// Formats are the string formats, as regular expressions both Go and
// JavaScript read the same way. A value in a format is also kept only when
// no redaction rule, the server's own names included, would change it.
var Formats = map[string]string{
	"time":      `^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?(Z|[+-][0-9]{2}:[0-9]{2})$`,
	"uuid":      `^[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}$`,
	"requestId": `^[A-Za-z0-9-]{8,64}$`,
	"code":      `^[a-z][a-z0-9_]{0,63}$`,
	// A numeric dotted version: never a suffix that could spell a word.
	"version": `^[0-9]{1,6}(\.[0-9]{1,6}){0,5}$`,
	// A BCP 47 tag of language, optional script and optional region only.
	"locale": `^[a-z]{2,3}(-[A-Z][a-z]{3})?(-([A-Z]{2}|[0-9]{3}))?$`,
	// A route pattern, never a concrete path: the method and the operation's
	// path template, literal segments and {parameters}.
	"routePattern": `^(GET|HEAD|POST|PUT|PATCH|DELETE) /api/v1(/([a-z0-9][a-z0-9._-]{0,63}|\{[A-Za-z][A-Za-z0-9_]{0,63}\}))*/?$`,
}

var formatPatterns = func() map[string]*regexp.Regexp {
	compiled := make(map[string]*regexp.Regexp, len(Formats))
	for name, pattern := range Formats {
		compiled[name] = regexp.MustCompile(pattern)
	}
	return compiled
}()

// ValidFormat reports whether value is in format (the pattern alone; the
// part sanitizer also runs the fail-closed redaction check).
func ValidFormat(format, value string) bool {
	pattern, ok := formatPatterns[format]
	return ok && pattern.MatchString(value)
}

func bound(value float64) *float64 { return &value }

func integer(minimum, maximum float64) *Node {
	return &Node{Type: "integer", Minimum: bound(minimum), Maximum: bound(maximum)}
}

func number(minimum, maximum float64) *Node {
	return &Node{Type: "number", Minimum: bound(minimum), Maximum: bound(maximum)}
}

func formatted(format string) *Node { return &Node{Type: "string", Format: format} }

func oneOf(values ...string) *Node { return &Node{Type: "string", Enum: values} }

// listed is a code from the published list, else "other".
func listed(list string) *Node { return &Node{Type: "string", List: list, Fallback: "other"} }

func object(fields map[string]*Node, required ...string) *Node {
	return &Node{Type: "object", Fields: fields, Required: required}
}

func array(items *Node, maxItems int) *Node {
	return &Node{Type: "array", Items: items, MaxItems: maxItems}
}

var booleanNode = &Node{Type: "boolean"}

// Closed value sets the schema shares.
var (
	LogLevels  = []string{"debug", "info", "warn", "error"}
	LogSources = []string{"api", "app", "console", "network", "playback", "player"}
	// PlaybackFailureReasons are why a playback session could not start.
	PlaybackFailureReasons = []string{"conversion_failed", "no_response", "server_busy", "session_failed", "timed_out", "unavailable"}
	// ErrorClasses are the error class names an unhandled error keeps; any
	// other class is "other". Never a message or a stack.
	ErrorClasses = []string{"AbortError", "AggregateError", "DataError", "EvalError", "InvalidStateError",
		"NetworkError", "NotAllowedError", "NotFoundError", "NotSupportedError", "QuotaExceededError",
		"RangeError", "ReferenceError", "SecurityError", "SyntaxError", "TimeoutError", "TypeError", "URIError",
		"other"}
	PlayerStates  = []string{"buffering", "ended", "failed", "idle", "loading", "paused", "playing"}
	Intents       = []string{"direct", "remux", "transcode"}
	Platforms     = []string{"android", "androidtv", "androidxr", "ios", "ipados", "macos", "quest", "tvos", "visionos", "web"}
	OSFamilies    = []string{"Android", "ChromeOS", "iOS", "iPadOS", "Linux", "macOS", "tvOS", "unknown", "visionOS", "Windows"}
	Browsers      = []string{"Chrome", "Edge", "Firefox", "none", "Quest Browser", "Safari", "unknown"}
	DeviceClasses = []string{"android", "ios", "protocol", "tv", "unknown", "web", "xr"}
	Presentations = []string{"not_collected", "spatial_vr", "stereo_viewport", "theater_only"}
	// MediaSupport is what a media capability probe answers.
	MediaSupport = []string{"maybe", "no", "not_collected", "probably"}
	// NetworkFailureReasons are why a request never got an HTTP answer.
	NetworkFailureReasons = []string{"aborted", "dns", "offline", "other", "refused", "timeout", "tls"}
	// SessionFailureCodes are the codes Core fails a playback session with.
	SessionFailureCodes = []string{"playback_restart_required"}
)

// Operational bounds: no number a report holds is larger than what really
// happens, and none can spell an IPv4 address (every value is below 2^24).
const (
	// MaxConsoleCount bounds one console entry's count (a minute's calls).
	MaxConsoleCount = 1000
	// MaxPositionMS bounds a playback position: about 4 h 39 min. Core keeps
	// a position only within the owned session's own duration.
	MaxPositionMS = 1<<24 - 1
	// numberCeiling is the backstop: an integer of 2^24 or more is an
	// address's shape (2130706433 is 127.0.0.1) and is dropped wherever it is.
	numberCeiling = 1 << 24
)

// Lists are the closed code lists the schema names, published with it: an
// API error code Core answers, a playback failure reason, a job failure code
// Core's packages write, a playback session failure code, and Core's own API
// routes.
func Lists() map[string][]string {
	return map[string][]string{
		"apiErrorCodes":          APIErrorCodes,
		"playbackFailureReasons": PlaybackFailureReasons,
		"jobFailureCodes":        JobFailureCodes,
		"sessionFailureCodes":    SessionFailureCodes,
		"routes":                 APIRoutes,
	}
}

var listSets = func() map[string]map[string]bool {
	sets := map[string]map[string]bool{}
	for name, values := range Lists() {
		sets[name] = toSet(values)
	}
	return sets
}()

// InList reports whether value is in the published list named list.
func InList(list, value string) bool { return listSets[list][value] }

// listedOr is value when it is in list, else fallback ("" stays "").
func listedOr(list, value, fallback string) string {
	if value == "" || InList(list, value) {
		return value
	}
	return fallback
}

// FieldTypes are the types an event's fields have, by type name.
var FieldTypes = map[string]*Node{
	"httpStatus":            integer(100, 599),
	"apiErrorCode":          listed("apiErrorCodes"),
	"routePattern":          formatted("routePattern"),
	"requestId":             formatted("requestId"),
	"count":                 integer(1, MaxConsoleCount),
	"intent":                oneOf(Intents...),
	"playbackFailureReason": listed("playbackFailureReasons"),
	"networkFailureReason":  oneOf(NetworkFailureReasons...),
	"mediaError":            oneOf("aborted", "decode", "network", "src_not_supported", "unknown"),
	"mediaProvider":         oneOf("hls", "native"),
	"errorClass":            oneOf(ErrorClasses...),
}

// Events are the closed event list, version SchemaVersion. Console output
// is only counted, never copied.
var Events = map[string]Event{
	"api.request_failed": {Source: "api", Level: "error", Fields: map[string]string{"code": "apiErrorCode",
		"requestId": "requestId", "route": "routePattern", "status": "httpStatus"}},
	"api.network_failed": {Source: "api", Level: "error", Fields: map[string]string{"reason": "networkFailureReason",
		"route": "routePattern"}},
	"playback.session_started": {Source: "playback", Level: "info", Fields: map[string]string{"intent": "intent"}},
	"playback.start_failed": {Source: "playback", Level: "error",
		Fields: map[string]string{"reason": "playbackFailureReason"}},
	"player.media_error": {Source: "player", Level: "error", Fields: map[string]string{"mediaError": "mediaError",
		"provider": "mediaProvider"}},
	"player.recovery_started": {Source: "player", Level: "warn", Fields: map[string]string{}},
	"player.recovery_failed":  {Source: "player", Level: "error", Fields: map[string]string{}},
	"app.uncaught_error":      {Source: "app", Level: "error", Fields: map[string]string{"errorClass": "errorClass"}},
	"app.unhandled_rejection": {Source: "app", Level: "error", Fields: map[string]string{"errorClass": "errorClass"}},
	"console.warning":         {Source: "console", Level: "warn", Fields: map[string]string{"count": "count"}},
	"console.error":           {Source: "console", Level: "error", Fields: map[string]string{"count": "count"}},
	"network.offline":         {Source: "network", Level: "warn", Fields: map[string]string{}},
	"network.online":          {Source: "network", Level: "info", Fields: map[string]string{}},
}

// ErrorCodes are, per error source, what an error entry's code may be: an
// API error code Core answers or a playback failure reason (else "other"),
// or an unhandled error.
var ErrorCodes = map[string]*Node{
	"server": listed("apiErrorCodes"),
	"player": listed("playbackFailureReasons"),
	"app":    oneOf("uncaught_error", "unhandled_rejection"),
}

func mediaSupport() *Node {
	return &Node{Type: "anyOf", AnyOf: []*Node{booleanNode, oneOf(MediaSupport...)}}
}

// PartSchemas are the four JSON parts.
var PartSchemas = map[string]*Node{
	PartDevice: object(map[string]*Node{
		"platform":          oneOf(Platforms...),
		"os":                oneOf(OSFamilies...),
		"osVersion":         formatted("version"),
		"appVersion":        {Type: "anyOf", AnyOf: []*Node{formatted("version"), oneOf("dev", "unknown")}},
		"browser":           oneOf(Browsers...),
		"browserVersion":    formatted("version"),
		"deviceClass":       oneOf(DeviceClasses...),
		"presentationClass": oneOf(Presentations...),
		"capabilities": object(map[string]*Node{
			"mediaSource": booleanNode, "webxr": booleanNode,
			"nativeHls": mediaSupport(), "h264": mediaSupport(), "hevc": mediaSupport(), "av1": mediaSupport(),
			"vp9": mediaSupport(), "hdr10": mediaSupport(), "dolbyVision": mediaSupport(), "aac": mediaSupport(),
			"ac3": mediaSupport(), "eac3": mediaSupport(), "opus": mediaSupport(), "flac": mediaSupport(),
			"maxWidth": integer(0, 16384), "maxHeight": integer(0, 16384),
		}),
		"screen": object(map[string]*Node{
			"width": integer(0, 16384), "height": integer(0, 16384), "pixelRatio": number(0.25, 10),
			"viewportWidth": integer(0, 16384), "viewportHeight": integer(0, 16384),
		}),
		"locale":       formatted("locale"),
		"discreetMode": booleanNode,
	}),
	PartLogs: object(map[string]*Node{
		"eventsVersion":  integer(SchemaVersion, SchemaVersion),
		"windowMinutes":  integer(1, 60),
		"droppedEntries": integer(0, MaxLogEntries),
		"entries": array(&Node{Type: "object", Check: "event", Required: []string{"time", "level", "source", "event"},
			Fields: map[string]*Node{
				"time":   formatted("time"),
				"level":  oneOf(LogLevels...),
				"source": oneOf(LogSources...),
				"event":  oneOf(eventNames()...),
				"fields": {Type: "eventFields"},
			}}, MaxLogEntries),
	}),
	PartErrors: object(map[string]*Node{
		"droppedEntries": integer(0, MaxErrorEntries),
		"entries": array(object(map[string]*Node{
			"time":       formatted("time"),
			"source":     oneOf("app", "player", "server"),
			"code":       {Type: "errorCode"},
			"status":     integer(100, 599),
			"route":      formatted("routePattern"),
			"requestId":  formatted("requestId"),
			"errorClass": oneOf(ErrorClasses...),
		}, "time", "source", "code"), MaxErrorEntries),
	}),
	PartPlayback: object(map[string]*Node{
		"current": object(map[string]*Node{
			"sessionId":   formatted("uuid"),
			"sceneId":     formatted("uuid"),
			"renditionId": formatted("uuid"),
			"positionMs":  integer(0, MaxPositionMS),
			"playerState": oneOf(PlayerStates...),
			"lastError":   listed("playbackFailureReasons"),
		}),
		"recentSessions": array(object(map[string]*Node{
			"sessionId":   formatted("uuid"),
			"sceneId":     formatted("uuid"),
			"renditionId": formatted("uuid"),
			"intent":      oneOf(Intents...),
			"startedAt":   formatted("time"),
		}, "sessionId"), MaxRecentSessions),
	}),
}

func eventNames() []string {
	names := make([]string, 0, len(Events))
	for name := range Events {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// SchemaDocument is the published schema: the shared fixture's schema keys.
type SchemaDocument struct {
	Version    int               `json:"version"`
	Formats    map[string]string `json:"formats"`
	FieldTypes map[string]*Node  `json:"fieldTypes"`
	Events     map[string]Event  `json:"events"`
	ErrorCodes map[string]*Node  `json:"errorCodes"`
	Parts      map[string]*Node  `json:"parts"`
	// The closed lists, each its own key so a client loads only the ones it
	// checks against.
	APIErrorCodes          []string `json:"apiErrorCodes"`
	PlaybackFailureReasons []string `json:"playbackFailureReasons"`
	JobFailureCodes        []string `json:"jobFailureCodes"`
	SessionFailureCodes    []string `json:"sessionFailureCodes"`
	Routes                 []string `json:"routes"`
}

// Schema is the published schema document.
func Schema() SchemaDocument {
	return SchemaDocument{Version: SchemaVersion, Formats: Formats, FieldTypes: FieldTypes, Events: Events,
		ErrorCodes: ErrorCodes, Parts: PartSchemas, APIErrorCodes: APIErrorCodes,
		PlaybackFailureReasons: PlaybackFailureReasons, JobFailureCodes: JobFailureCodes,
		SessionFailureCodes: SessionFailureCodes, Routes: APIRoutes}
}

// DefaultRoutes are Core's own API routes as published (APIRoutes).
var DefaultRoutes = NewRouteSet(APIRoutes)

// RouteSet is the server's own route patterns. A route a client names is
// kept only as one of them, written as the server writes it; parameter
// names may differ ({id} and {sceneId} are the same parameter).
type RouteSet struct{ canonical map[string]string }

var routeParameter = regexp.MustCompile(`\{[^{}/]*\}`)

func routeKey(pattern string) string { return routeParameter.ReplaceAllString(pattern, "{}") }

// NewRouteSet holds patterns ("GET /api/v1/scenes/{sceneId}").
func NewRouteSet(patterns []string) *RouteSet {
	set := &RouteSet{canonical: make(map[string]string, len(patterns))}
	for _, pattern := range patterns {
		if ValidFormat("routePattern", pattern) {
			set.canonical[routeKey(pattern)] = pattern
		}
	}
	return set
}

// Canonical is route as the server writes it, or false when the server has
// no such route. A nil set is DefaultRoutes.
func (set *RouteSet) Canonical(route string) (string, bool) {
	if !ValidFormat("routePattern", route) {
		return "", false
	}
	if set == nil {
		set = DefaultRoutes
	}
	canonical, ok := set.canonical[routeKey(strings.TrimSpace(route))]
	return canonical, ok
}
