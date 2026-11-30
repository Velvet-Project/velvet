// Package problemreports owns opt-in problem reports: the part
// allowlist and limits, the redaction rule set every client also runs, part
// sanitizing, screenshot re-encoding, reference codes, the recent server
// error ring and the downloadable bundle. Storage and HTTP live elsewhere.
package problemreports

import (
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// Redaction placeholders. Clients use the same words.
const (
	placeholderToken    = "[token]"
	placeholderSecret   = "[secret]"
	placeholderEmail    = "[email]"
	placeholderHost     = "[host]"
	placeholderServer   = "[server]"
	placeholderResource = "[resource]"
	placeholderHome     = "~"
	// placeholderRedacted replaces a whole metadata value the rules would
	// change (a manifest's appVersion that is really an address).
	placeholderRedacted = "[redacted]"
)

// redactionRule replaces the second of exactly three groups (kept prefix,
// secret, kept suffix). A rule runs until it changes nothing, so neighbors
// that share a boundary character are both caught. The same table, in the
// same order, is Web's src/modules/diagnostics/redact.ts; the shared fixture
// corpus api/fixtures/problem-report-redaction-cases.json holds both to it.
//
// Text is normalized first (normalizeText), so every rule sees ASCII where
// the person's text had compatibility forms: case-insensitive matching is
// then the same in Go and in JavaScript.
type redactionRule struct {
	name        string
	pattern     *regexp.Regexp
	placeholder string
	// rewrite, when set, computes the replacement from the secret group
	// instead of the placeholder (URLs keep their scheme and path).
	rewrite func(secret string, names *ServerNames) string
	// accept, when set, decides whether a match is a secret at all; before
	// and after are the kept prefix and suffix groups around it.
	accept func(secret, before, after string, options redactOptions) bool
}

// redactOptions are what a caller knows about the text: the user's own
// server's host names (always [server], whatever their suffix), and whether
// it is a whole version field (where a reduced version, 131.0.0.0, is one).
type redactOptions struct {
	names       *ServerNames
	versionPath bool
}

// Fail closed: every dotted name that ends in a label of
// letters (any script) or punycode is a host, unless it has one of two code
// shapes only these lists define. Over-redaction is the accepted cost.

// FileExtensionLabels end file names: a dotted name whose last label is one
// of them is a file ("main.go", "index.html"), not a host. Labels that are
// also real top-level domains in use (.app, .mov, .zip, ...) are left out;
// the two-letter ones kept here are a documented trade-off for log text.
var FileExtensionLabels = []string{
	"ass", "avi", "bak", "bat", "bin", "cjs", "conf", "cpp", "cs", "css", "csv", "dat", "db", "dll", "dylib",
	"exe", "flac", "gif", "go", "gradle", "gz", "htm", "html", "ico", "ini", "java", "jpeg", "jpg", "js", "json",
	"jsx", "kts", "lock", "log", "map", "md", "mjs", "mkv", "otf", "pdf", "plist", "png", "proto", "py", "rb",
	"rs", "sh", "so", "srt", "svg", "swift", "tar", "tgz", "tmp", "toml", "ts", "tsx", "ttf", "txt", "vtt",
	"wasm", "wav", "webm", "webp", "woff", "xml", "xz", "yaml", "yml",
}

// GenericTopLevelDomains are suffixes that are hosts in every shape: a name on
// one of them is never a code property ("user.home", "this.local").
var GenericTopLevelDomains = []string{
	"aero", "africa", "agency", "amsterdam", "app", "arpa", "asia", "berlin", "biz", "blog", "cat", "cloud",
	"club", "com", "company", "coop", "corp", "dev", "digital", "edu", "email", "eus", "example", "family",
	"gal", "gov", "group", "home", "info", "int", "internal", "intranet", "invalid", "jobs", "lan", "local",
	"localdomain", "london", "media", "mil", "mobi", "museum", "net", "network", "news", "nyc", "onion",
	"online", "org", "paris", "photography", "post", "private", "pro", "scot", "services", "shop", "site",
	"solutions", "space", "studio", "systems", "tech", "tel", "tokyo", "top", "travel", "wales", "website",
	"world", "xyz",
}

// CodeReceiverLabels are first labels that make a two-label name a property
// in code ("user.name", "this.state", "regex.test"), when it has no port and
// its last label is not a generic top-level domain. A port, a further label or
// a generic suffix makes it a host ("user.name:8080", "app.alice.test",
// "user.home").
var CodeReceiverLabels = []string{
	"app", "args", "config", "context", "ctx", "data", "describe", "document", "el", "error", "event", "expect",
	"exports", "file", "it", "item", "module", "node", "obj", "options", "os", "params", "path", "pattern",
	"process", "props", "re", "regex", "req", "request", "res", "response", "row", "self", "state", "suite",
	"test", "this", "user", "window",
}

var (
	genericTLDs   = toSet(GenericTopLevelDomains)
	fileLabels    = toSet(FileExtensionLabels)
	codeReceivers = toSet(CodeReceiverLabels)
	ipv4Octet     = `(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])`
	ipv4Address   = ipv4Octet + `(?:\.` + ipv4Octet + `){3}`
	separatorKey  = `["']?[\t ]*[:=][\t ]*`
	quotedOrBare  = `("[^"]*"|'[^']*'|[^\t\n\f\r &;,"']+)`
	tokenKeyWords = `access_token|refresh_token|id_token|auth_token|session_token|token|sessionid|session_id|sid`
	secretWords   = `password|passwd|pwd|pass|secret|client_secret|api_key|apikey|api-key|private_key|key|passcode|credential|signature|sig`
)

func toSet(values []string) map[string]bool {
	result := make(map[string]bool, len(values))
	for _, value := range values {
		result[value] = true
	}
	return result
}

// Redact playback grants, device links, download links, and playback resource credentials.
var (
	grantSegment    = regexp.MustCompile(`(/playback-grants/|/timed-action-links/|/device-download-files/)([^/\t\n\f\r ?#"'\[\]]+)()`)
	resourceSegment = regexp.MustCompile(`(/playback-sessions/[^/\t\n\f\r ?#"']+/resources/)([^/\t\n\f\r ?#"'\[\]]+)()`)
)

var redactionRules = []redactionRule{
	// Cookies are dropped whole, to the end of the line and any header
	// continuation lines.
	{name: "cookie", pattern: regexp.MustCompile(`(?i)()(\b(?:set-)?cookie["']?[\t ]*[:=][^\r\n]*(?:\r?\n[\t ]+[^\r\n]*)*)()`)},
	// A header folded onto continuation lines goes whole, as cookies do: the
	// scheme alone on the first line must not leave the credential below it.
	{name: "authorization_folded", placeholder: placeholderToken,
		pattern: regexp.MustCompile(`(?i)(\b(?:proxy-)?authori[sz]ation["']?[\t ]*:[\t ]*)([^\r\n]*(?:\r?\n[\t ]+[^\r\n]*)+)()`)},
	{name: "authorization", placeholder: placeholderToken,
		pattern: regexp.MustCompile(`(?i)(\b(?:proxy-)?authori[sz]ation` + separatorKey + `["']?(?:(?:bearer|basic|token|digest)[\t ]+)?)([^\t\n\f\r ,;"']+)()`)},
	{name: "bearer", placeholder: placeholderToken,
		pattern: regexp.MustCompile(`(?i)(\bbearer[\t ]+)([A-Za-z0-9._~+/=-]{8,})()`)},
	{name: "jwt", placeholder: placeholderToken,
		pattern: regexp.MustCompile(`()(\beyJ[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]*)()`)},
	// Absolute URLs keep their scheme and path: user info, host, port, query
	// and fragment go.
	{name: "url", rewrite: rewriteURL,
		pattern: regexp.MustCompile(`()(\b[A-Za-z][A-Za-z0-9+.-]{1,15}://[^\t\n\f\r "'<>]+)()`)},
	// A relative path's query string goes; the path stays.
	{name: "query", pattern: regexp.MustCompile(`(/[A-Za-z0-9._~%/-]*)(\?[^\t\n\f\r "'<>]+)()`)},
	{name: "grant", placeholder: placeholderResource, pattern: grantSegment},
	{name: "resource", placeholder: placeholderResource, pattern: resourceSegment},
	// User info without a scheme (alice:hunter2@nas.lan) goes with its host:
	// [secret]@[host], or [secret]@[server] for the server's own name.
	{name: "userinfo", rewrite: rewriteUserinfo,
		pattern: regexp.MustCompile(`(^|[\t\n\f\r "'(<\[,;=])([^\t\n\f\r "'<>\[\]:@/]{1,64}:[^\t\n\f\r "'<>@/]{1,128}@(?:\[[0-9A-Fa-f:.]+\]|[\p{L}\p{N}][\p{L}\p{N}.-]*)(?::[0-9]{1,5})?)()`)},
	{name: "email", placeholder: placeholderEmail,
		pattern: regexp.MustCompile(`(?i)()([\p{L}\p{N}._%+-]+@[\p{L}\p{N}-]+(?:\.[\p{L}\p{N}-]+)*\.(?:xn--[a-z0-9-]{1,59}|\p{L}{2,63}))()`)},
	// A media player credential code (abcd-efgh-jkmn), never inside a longer
	// dashed id such as a UUID.
	{name: "device_code", placeholder: placeholderSecret,
		pattern: regexp.MustCompile(`(?i)(^|[^A-Za-z0-9-])([a-hjkmnp-z2-9]{4}-[a-hjkmnp-z2-9]{4}-[a-hjkmnp-z2-9]{4})($|[^A-Za-z0-9-])`)},
	{name: "token_value", placeholder: placeholderToken,
		pattern: regexp.MustCompile(`(?i)((?:^|[^A-Za-z0-9])(?:` + tokenKeyWords + `)` + separatorKey + `)` + quotedOrBare + `()`)},
	{name: "secret_value", placeholder: placeholderSecret,
		pattern: regexp.MustCompile(`(?i)((?:^|[^A-Za-z0-9])(?:` + secretWords + `)` + separatorKey + `)` + quotedOrBare + `()`)},
	{name: "pin", placeholder: placeholderSecret,
		pattern: regexp.MustCompile(`(?i)(\bpin(?:[\t ]*code)?(?:["']?[\t ]*(?:[=:]|is|was))?[\t ]*["']?)([0-9]{4,10})()`)},
	// Home directories in any case, a username with spaces included.
	{name: "home_path", placeholder: placeholderHome,
		pattern: regexp.MustCompile(`(?i)()(/(?:users|home)/+[^/"':\r\n]+)()`)},
	// A Windows home path, with or without its drive; never inside a longer
	// path (\\nas\Users\alice is a UNC path).
	{name: "windows_home_path", placeholder: placeholderHome,
		pattern: regexp.MustCompile(`(?i)(^|[^\\\p{L}\p{N}])((?:[a-z]:[\t ]*)?\\{1,2}(?:users|documents and settings)\\{1,2}[^\\"':\r\n]+)()`)},
	// A UNC path names its server and share, and often a person's folder: it
	// goes whole, to its last component. A component may hold spaces but
	// never ends in one; backslashes may be doubled (JSON-escaped); a path
	// never starts right after a drive's colon or another backslash.
	{name: "unc_path", placeholder: placeholderHost,
		pattern: regexp.MustCompile(`(^|[^:\\])(\\\\(?:\\\\)?[^\\\t\n\f\r "'](?:[^\\\t\n\f\r"']*[^\\\t\n\f\r "'])?(?:\\{1,2}(?:[^\\\t\n\f\r"']*[^\\\t\n\f\r "']))+)()`)},
	// A bracketed IPv6 literal goes with its port.
	{name: "bracketed_ipv6", placeholder: placeholderHost,
		pattern: regexp.MustCompile(`()(\[[0-9A-Fa-f.]*:[0-9A-Fa-f:.]*\](?::[0-9]{1,5})?)()`)},
	{name: "ipv4_mapped", placeholder: placeholderHost,
		pattern: regexp.MustCompile(`(?i)(^|[^0-9a-z:])(::ffff:(?:0{1,4}:)?` + ipv4Address + `)($|[^0-9.])`)},
	{name: "ipv4", placeholder: placeholderHost, accept: acceptIPv4,
		pattern: regexp.MustCompile(`(^|[^0-9.])(` + ipv4Address + `(?::[0-9]{1,5})?)($|[^0-9.])`)},
	// Every other way inet_aton reads an IPv4 address: hex or octal parts
	// (0x7f000001, 0177.0.0.1), a whole address as one number (2130706433)
	// and short forms (127.1); see acceptInetAton.
	{name: "ipv4_inet", placeholder: placeholderHost, accept: acceptInetAton,
		pattern: regexp.MustCompile(`(?i)(^|[^\p{L}\p{N}._-])((?:0x[0-9a-f]{1,8}|[0-9]{1,10})(?:\.(?:0x[0-9a-f]{1,8}|[0-9]{1,10})){0,3}(?::[0-9]{1,5})?)($|[^\p{L}\p{N}._-]|\.(?:$|[^\p{L}\p{N}]))`)},
	{name: "ipv6", placeholder: placeholderHost,
		pattern: regexp.MustCompile(`(?i)(^|[^0-9a-z:])((?:[0-9a-f]{1,4}:){4,7}[0-9a-f]{1,4}|(?:[0-9a-f]{1,4}:){1,6}:[0-9a-f]{0,4}(?::[0-9a-f]{1,4}){0,5}|::(?:[0-9a-f]{1,4}:){1,6}[0-9a-f]{1,4}|::1)($|[^0-9a-z:])`)},
	{name: "localhost", placeholder: placeholderHost,
		pattern: regexp.MustCompile(`(?i)(^|[^A-Za-z0-9.-])(localhost(?::[0-9]{1,5})?)($|[^A-Za-z0-9-])`)},
	// Any dotted name in any script ending in letters or punycode.
	{name: "hostname", placeholder: placeholderHost, accept: acceptHostname,
		pattern: regexp.MustCompile(`(?i)(^|[^\p{L}\p{N}.@-])((?:[\p{L}\p{N}](?:[\p{L}\p{N}-]{0,61}[\p{L}\p{N}])?\.)+(?:xn--[a-z0-9-]{1,59}|\p{L}{2,63})(?::[0-9]{1,5})?)($|[^\p{L}\p{N}-])`)},
	// Base64 that carries + / or = padding (a basic credential, a key).
	{name: "base64", placeholder: placeholderSecret, accept: acceptBase64,
		pattern: regexp.MustCompile(`(^|[^A-Za-z0-9+/=_-])([A-Za-z0-9+/]{16,}={0,2})($|[^A-Za-z0-9+/=_-])`)},
	// Anything long and opaque left over (an API key, a signed value).
	{name: "opaque", placeholder: placeholderSecret,
		pattern: regexp.MustCompile(`(^|[^A-Za-z0-9_-])([A-Za-z0-9_-]{40,})($|[^A-Za-z0-9_-])`)},
}

// acceptIPv4 takes every dotted quad as an address, except a version field's
// whole value that is a reduced browser version (131.0.0.0).
func acceptIPv4(secret, before, after string, options redactOptions) bool {
	if !reducedVersion.MatchString(secret) {
		return true
	}
	return !(options.versionPath && before == "" && after == "")
}

// acceptInetAton takes a run of numbers as an IPv4 address when inet_aton
// reads it as one and it looks like one: any hex or octal part in a dotted
// form, a single number of at least 2^24 (0x7f000001, 2130706433), four
// decimal parts, or a short decimal form (127.1, 10.0.1) that starts with
// 127, has a port, or follows "@" or "/". A version field is never one.
func acceptInetAton(secret, before, _ string, options redactOptions) bool {
	if options.versionPath {
		return false
	}
	port := false
	if index := strings.IndexByte(secret, ':'); index >= 0 {
		secret, port = secret[:index], true
	}
	parts := strings.Split(strings.ToLower(secret), ".")
	values := make([]uint64, len(parts))
	plain := true
	for index, part := range parts {
		base, digits := 10, part
		switch {
		case strings.HasPrefix(part, "0x"):
			base, digits, plain = 16, part[2:], false
		case len(part) > 1 && part[0] == '0':
			base, digits, plain = 8, part[1:], false
		}
		value, err := strconv.ParseUint(digits, base, 64)
		if err != nil {
			return false
		}
		values[index] = value
	}
	// The last part fills the bytes the others leave.
	last := len(values) - 1
	for _, value := range values[:last] {
		if value > 255 {
			return false
		}
	}
	if values[last] >= 1<<(8*(4-last)) {
		return false
	}
	switch {
	case len(values) == 1:
		return values[0] >= 1<<24
	case !plain, len(values) == 4:
		return true
	default:
		return values[0] == 127 || port || before == "@" || before == "/"
	}
}

// acceptHostname takes every dotted name as a host (fail closed) except the
// two code shapes: a file name (its last label a file extension), and a
// two-label code property with no port (a code receiver first, and a last
// label that is not a generic top-level domain).
func acceptHostname(secret, _, _ string, _ redactOptions) bool {
	name := strings.ToLower(secret)
	port := false
	if index := strings.LastIndex(name, ":"); index >= 0 {
		name, port = name[:index], true
	}
	labels := strings.Split(name, ".")
	last := labels[len(labels)-1]
	if fileLabels[last] {
		return false
	}
	return port || len(labels) != 2 || !codeReceivers[labels[0]] || genericTLDs[last]
}

// acceptBase64 takes a run as encoded data only when it shows it: = padding,
// a +, or a / inside a run that mixes digits and both cases and has no
// lower-case word of three letters or more between its slashes (a path
// starts or ends with /, or names a folder such as "src").
func acceptBase64(secret, _, _ string, _ redactOptions) bool {
	if strings.HasSuffix(secret, "=") || strings.Contains(secret, "+") {
		return true
	}
	if !strings.Contains(secret, "/") || strings.HasPrefix(secret, "/") || strings.HasSuffix(secret, "/") {
		return false
	}
	for _, segment := range strings.Split(secret, "/") {
		if len(segment) >= 3 && strings.Trim(segment, "abcdefghijklmnopqrstuvwxyz") == "" {
			return false
		}
	}
	var digit, upper, lower bool
	for _, character := range secret {
		switch {
		case character >= '0' && character <= '9':
			digit = true
		case character >= 'A' && character <= 'Z':
			upper = true
		case character >= 'a' && character <= 'z':
			lower = true
		}
	}
	return digit && upper && lower
}

// maxRulePasses bounds how often one rule reruns on its own output.
const maxRulePasses = 8

// maxDecodedToken bounds the encoded runs that are decoded and read again;
// a longer one is redacted whole.
const maxDecodedToken = 4096

var (
	tokenPattern   = regexp.MustCompile(`[^\t\n\f\r ]+`)
	percentPattern = regexp.MustCompile(`%[0-9A-Fa-f]{2}`)
	// A JSON-escaped run: a \uXXXX escape or an escaped slash.
	jsonEscapePattern = regexp.MustCompile(`\\(?:u[0-9A-Fa-f]{4}|/)`)
)

// normalizeText puts text in the one form every rule reads: NFKC (fullwidth
// digits and letters, compatibility spaces, the long s and Kelvin sign
// become ASCII), every remaining Unicode space a plain space, and every
// default-ignorable character gone (zero-width characters, bidi controls,
// the soft hyphen, the combining grapheme joiner, variation selectors), so
// none can split a word a rule reads.
func normalizeText(text string) string {
	text = norm.NFKC.String(text)
	return strings.Map(func(character rune) rune {
		switch {
		case character == 0x00a0 || character == 0x0085 || character == 0x1680 ||
			(character >= 0x2000 && character <= 0x200a) || character == 0x2028 || character == 0x2029 ||
			character == 0x202f || character == 0x205f || character == 0x3000:
			return ' '
		case defaultIgnorable(character):
			return -1
		}
		return character
	}, text)
}

// defaultIgnorable reports Unicode's Default_Ignorable_Code_Point property
// (DerivedCoreProperties), bidi controls among them.
func defaultIgnorable(character rune) bool {
	for _, span := range defaultIgnorableSpans {
		if character >= span[0] && character <= span[1] {
			return true
		}
	}
	return false
}

var defaultIgnorableSpans = [][2]rune{
	{0x00ad, 0x00ad}, {0x034f, 0x034f}, {0x061c, 0x061c}, {0x115f, 0x1160}, {0x17b4, 0x17b5},
	{0x180b, 0x180f}, {0x200b, 0x200f}, {0x202a, 0x202e}, {0x2060, 0x206f}, {0x3164, 0x3164},
	{0xfe00, 0xfe0f}, {0xfeff, 0xfeff}, {0xffa0, 0xffa0}, {0xfff0, 0xfff8}, {0x1bca0, 0x1bca3},
	{0x1d173, 0x1d17a}, {0xe0000, 0xe0fff},
}

// maxDecodePasses bounds how often an encoded run is decoded while %XX
// remains: a value encoded up to four times (%25253A) is read.
const maxDecodePasses = 4

// Redact applies the rule set to text and reports how many values it
// replaced. It is idempotent: redacting its own output replaces nothing, so
// a non-zero count on text a client already redacted is a client leak.
func Redact(text string) (string, int) {
	return redact(text, redactOptions{})
}

// RedactWithServerHosts also names the user's own server: its host names
// become [server], whatever their suffix, in a URL or anywhere else. It
// compiles the names for this one call; a report compiles them once
// (NewServerNames) and uses RedactWith.
func RedactWithServerHosts(text string, serverHosts []string) (string, int) {
	return redact(text, redactOptions{names: NewServerNames(serverHosts)})
}

// RedactWith redacts text naming the user's own server by names.
func RedactWith(text string, names *ServerNames) (string, int) {
	return redact(text, redactOptions{names: names})
}

func redact(text string, options redactOptions) (string, int) {
	if text == "" {
		return text, 0
	}
	// Encoded runs first (fail closed): each is decoded completely, and the
	// decoded text replaces it, so the rules then read the whole decoded
	// text, a secret that spans whitespace included. A run that cannot be
	// read completely (an invalid byte or escape, more than maxDecodePasses
	// layers, longer than maxDecodedToken) is redacted whole.
	failed := 0
	text = tokenPattern.ReplaceAllStringFunc(normalizeText(text), func(token string) string {
		if !percentPattern.MatchString(token) && !jsonEscapePattern.MatchString(token) {
			return token
		}
		decoded, ok := decodeToken(token)
		if !ok {
			failed++
			return placeholderRedacted
		}
		return normalizeText(decoded)
	})
	text, count := applyRules(text, options)
	return text, count + failed
}

// decodeToken decodes one encoded run completely: JSON escapes once, then
// percent-encoding while %XX remains, at most maxDecodePasses times. It
// reports false when the run cannot be read completely, or decodes to a
// control character.
func decodeToken(token string) (string, bool) {
	if len(token) > maxDecodedToken {
		return "", false
	}
	decoded := token
	if jsonEscapePattern.MatchString(decoded) {
		next, ok := jsonUnescape(decoded)
		if !ok {
			return "", false
		}
		decoded = next
	}
	for pass := 0; percentPattern.MatchString(decoded); pass++ {
		if pass == maxDecodePasses {
			return "", false
		}
		next, ok := percentDecode(decoded)
		if !ok {
			return "", false
		}
		decoded = next
	}
	// A control character decoded from an escape (\n, \f, %0A) means the
	// run was not what it seemed (a Windows path read as JSON escapes,
	// \\nas\share\u2a2f): redacted whole.
	if strings.ContainsFunc(decoded, func(character rune) bool { return character < 0x20 || character == 0x7f }) {
		return "", false
	}
	return decoded, true
}

// jsonUnescape reads every JSON string escape in token, left to right; an
// invalid escape or a lone surrogate fails.
func jsonUnescape(token string) (string, bool) {
	var builder strings.Builder
	for index := 0; index < len(token); index++ {
		if token[index] != '\\' {
			builder.WriteByte(token[index])
			continue
		}
		if index+1 >= len(token) {
			return "", false
		}
		index++
		switch token[index] {
		case '"', '\\', '/':
			builder.WriteByte(token[index])
		case 'b':
			builder.WriteByte('\b')
		case 'f':
			builder.WriteByte('\f')
		case 'n':
			builder.WriteByte('\n')
		case 'r':
			builder.WriteByte('\r')
		case 't':
			builder.WriteByte('\t')
		case 'u':
			unit, ok := hex4(token, index+1)
			if !ok {
				return "", false
			}
			index += 4
			switch {
			case unit >= 0xd800 && unit <= 0xdbff:
				if index+6 >= len(token) || token[index+1] != '\\' || token[index+2] != 'u' {
					return "", false
				}
				low, ok := hex4(token, index+3)
				if !ok || low < 0xdc00 || low > 0xdfff {
					return "", false
				}
				index += 6
				builder.WriteRune(rune(0x10000 + (unit-0xd800)<<10 + (low - 0xdc00)))
			case unit >= 0xdc00 && unit <= 0xdfff:
				return "", false
			default:
				builder.WriteRune(rune(unit))
			}
		default:
			return "", false
		}
	}
	return builder.String(), true
}

func hex4(text string, start int) (int, bool) {
	if start+4 > len(text) {
		return 0, false
	}
	value := 0
	for index := start; index < start+4; index++ {
		if !isHex(text[index]) {
			return 0, false
		}
		value = value<<4 | int(unhex(text[index]))
	}
	return value, true
}

func applyRules(text string, options redactOptions) (string, int) {
	count := 0
	for _, rule := range redactionRules {
		for range maxRulePasses {
			next, changed := applyRule(rule, text, options)
			if changed == 0 {
				break
			}
			text, count = next, count+changed
		}
	}
	// Last: the server's own names, as complete hosts, once every other rule
	// has had the text. A name can only ever replace what it matches, so
	// knowing more names never redacts less.
	next, changed := options.names.replace(text)
	return next, count + changed
}

// percentDecode decodes every %XX once; the result must be valid UTF-8.
func percentDecode(token string) (string, bool) {
	var builder strings.Builder
	for index := 0; index < len(token); index++ {
		if token[index] == '%' && index+2 < len(token) && isHex(token[index+1]) && isHex(token[index+2]) {
			builder.WriteByte(unhex(token[index+1])<<4 | unhex(token[index+2]))
			index += 2
			continue
		}
		builder.WriteByte(token[index])
	}
	decoded := builder.String()
	return decoded, utf8.ValidString(decoded)
}

func isHex(character byte) bool {
	return character >= '0' && character <= '9' || character >= 'a' && character <= 'f' || character >= 'A' && character <= 'F'
}

func unhex(character byte) byte {
	switch {
	case character >= '0' && character <= '9':
		return character - '0'
	case character >= 'a' && character <= 'f':
		return character - 'a' + 10
	default:
		return character - 'A' + 10
	}
}

// applyRule replaces every match's secret group once, left to right, and
// counts the matches whose replacement differs from what was there. A match
// the rule's accept rejects has still used up the boundary character after
// it, which may be the next secret's prefix (file.txt host.org): the search
// then starts again right after the rejected secret, with the character
// before it as context, so no neighbor is shadowed. A search from a context
// character may find a "match" starting in it (the slice's start reads as the
// text's): that is no match, and the search moves one character on.
func applyRule(rule redactionRule, text string, options redactOptions) (string, int) {
	names := options.names
	var builder strings.Builder
	changed, last, position := 0, 0, 0
	for {
		context := 0
		if position > 0 {
			_, size := utf8.DecodeLastRuneInString(text[:position])
			context = position - size
		}
		// Matches are found as they are used: a rescan after a rejected match
		// would otherwise find every later match again, each time.
		matches := ruleMatches{pattern: rule.pattern, text: text[context:]}
		rescan := -1
		for index := 0; ; index++ {
			found := matches.at(index)
			if found == nil {
				break
			}
			if len(found) != 8 || found[4] < 0 {
				continue
			}
			match := append([]int(nil), found...)
			for index := range match {
				if match[index] >= 0 {
					match[index] += context
				}
			}
			if match[4] < position {
				// The search's own start let this match begin in the context
				// character: it is none, and it may have used the boundary the
				// next match needs. Search again one character on.
				if position < len(text) {
					_, size := utf8.DecodeRuneInString(text[position:])
					rescan = position + size
					break
				}
				continue
			}
			secret := text[match[4]:match[5]]
			before, after := "", ""
			if match[2] >= 0 {
				before = text[match[2]:match[3]]
			}
			if match[6] >= 0 {
				after = text[match[6]:match[7]]
			}
			if rule.accept != nil && !rule.accept(secret, before, after, options) {
				if match[7] > match[5] && match[5] > position {
					rescan = match[5]
					break
				}
				continue
			}
			replacement := rule.placeholder
			if rule.rewrite != nil {
				replacement = rule.rewrite(secret, names)
			} else if (rule.name == "hostname" || rule.name == "localhost") &&
				names.contains(stripPort(secret)) {
				replacement = placeholderServer
			}
			if replacement == secret {
				continue
			}
			builder.WriteString(text[last:match[4]])
			builder.WriteString(replacement)
			last = match[5]
			changed++
		}
		if rescan < 0 {
			break
		}
		position = rescan
	}
	if changed == 0 {
		return text, 0
	}
	builder.WriteString(text[last:])
	return builder.String(), changed
}

// ruleMatches are a rule's matches in text, left to right as FindAll finds
// them, found only as far as they are asked for.
type ruleMatches struct {
	pattern *regexp.Regexp
	text    string
	found   [][]int
	done    bool
}

func (matches *ruleMatches) at(index int) []int {
	for index >= len(matches.found) && !matches.done {
		want := max(4, 2*len(matches.found))
		matches.found = matches.pattern.FindAllStringSubmatchIndex(matches.text, want)
		matches.done = len(matches.found) < want
	}
	if index < len(matches.found) {
		return matches.found[index]
	}
	return nil
}

var urlParts = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9+.-]*://)(?:[^/?#@]*@)?([^/?#]*)([^?#]*)`)

// rewriteURL keeps a URL's scheme and path; the host becomes [host] (or
// [server]) and user info, port, query and fragment are dropped. Capability
// path segments are replaced like free text.
func rewriteURL(raw string, names *ServerNames) string {
	parts := urlParts.FindStringSubmatch(raw)
	if parts == nil {
		return raw
	}
	host := placeholderHost
	switch name := stripPort(parts[2]); {
	case name == placeholderHost || name == placeholderServer:
		host = name
	case names.contains(name):
		host = placeholderServer
	}
	path := parts[3]
	for _, segment := range []*regexp.Regexp{grantSegment, resourceSegment} {
		path = segment.ReplaceAllString(path, "${1}"+placeholderResource+"${3}")
	}
	return parts[1] + host + path
}

// rewriteUserinfo replaces user info and its host: the host is [server] when
// it is the server's own name, else [host].
func rewriteUserinfo(secret string, names *ServerNames) string {
	host := strings.TrimSuffix(stripPort(secret[strings.LastIndexByte(secret, '@')+1:]), ".")
	if names.contains(host) {
		return placeholderSecret + "@" + placeholderServer
	}
	return placeholderSecret + "@" + placeholderHost
}

// stripPort drops a trailing :port and the brackets of an IPv6 literal.
func stripPort(host string) string {
	host = strings.ToLower(host)
	if strings.HasPrefix(host, "[") {
		if end := strings.Index(host, "]"); end > 0 {
			if inner := host[1:end]; inner == "host" || inner == "server" {
				return host[:end+1]
			}
			return host[1:end]
		}
	}
	if index := strings.LastIndex(host, ":"); index >= 0 && strings.Count(host, ":") == 1 {
		return host[:index]
	}
	return host
}
