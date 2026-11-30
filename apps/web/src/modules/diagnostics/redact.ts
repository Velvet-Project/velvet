/**
 * The problem report redaction rules, the same table in the same order as Core's
 * internal/problemreports/redact.go. Report parts are typed (sanitizePart.ts): the rules run on
 * the one free text a report carries, the person's description, as best effort, and check that
 * no typed value names an address or the server. Core runs the same rules once more on arrival.
 * The shared fixture corpus (fixtures/problem-report-redaction-cases.json, synced from
 * api/fixtures) holds both implementations to the same output.
 *
 * Every rule has exactly three groups: a kept prefix, the secret, a kept suffix. Text is
 * normalized first (NFKC, Unicode spaces folded, default-ignorable characters dropped), so the
 * ASCII-only patterns match the same characters in Go and here. Whitespace is ASCII only.
 */
// Named imports: only these lists ship, never the test cases beside them.
import {
  codeReceiverLabels,
  fileExtensionLabels,
  genericTopLevelDomains,
} from '../../platform/velvet/fixtures/problem-report-redaction-cases.json';
import { hostForms } from './idn';

const TOKEN = '[token]';
const SECRET = '[secret]';
const EMAIL = '[email]';
const HOST = '[host]';
const SERVER = '[server]';
const RESOURCE = '[resource]';
const HOME = '~';
const REDACTED = '[redacted]';

// Fail closed (as Core): every dotted name ending in letters (any script) or punycode is a host,
// unless it is a file name or a two-label code property these shared lists define.
/** Suffixes that are hosts in every shape (shared with Core). */
export const GENERIC_TOP_LEVEL_DOMAINS: readonly string[] = genericTopLevelDomains;
/** Labels that end file names (shared with Core). */
export const FILE_EXTENSION_LABELS: readonly string[] = fileExtensionLabels;
/** First labels that make a two-label name a code property (shared with Core). */
export const CODE_RECEIVER_LABELS: readonly string[] = codeReceiverLabels;
const genericTLDs = new Set(GENERIC_TOP_LEVEL_DOMAINS);
const fileLabels = new Set(FILE_EXTENSION_LABELS);
const codeReceivers = new Set(CODE_RECEIVER_LABELS);

const OCTET = '(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])';
const IPV4 = `${OCTET}(?:\\.${OCTET}){3}`;
const SEPARATOR = String.raw`["']?[\t ]*[:=][\t ]*`;
const QUOTED_OR_BARE = String.raw`("[^"]*"|'[^']*'|[^\t\n\f\r &;,"']+)`;
const TOKEN_WORDS =
  'access_token|refresh_token|id_token|auth_token|session_token|token|sessionid|session_id|sid';
const SECRET_WORDS =
  'password|passwd|pwd|pass|secret|client_secret|api_key|apikey|api-key|private_key|key|passcode|credential|signature|sig';

const grantSegment =
  /(\/playback-grants\/|\/timed-action-links\/|\/device-download-files\/)([^/\t\n\f\r ?#"'[\]]+)()/g;
const resourceSegment =
  /(\/playback-sessions\/[^/\t\n\f\r ?#"']+\/resources\/)([^/\t\n\f\r ?#"'[\]]+)()/g;

/** What a caller knows about the text (as Core's redactOptions). */
interface RedactOptions {
  /** The user's own server's names: always [server], whatever their suffix. */
  names: ServerNames;
  /** A version field, whose whole value may be a reduced browser version. */
  versionPath: boolean;
}

/** Whether a match is a secret at all; before and after are the kept groups around it. */
type Accept = (secret: string, before: string, after: string, options: RedactOptions) => boolean;

interface RedactionRule {
  name: string;
  pattern: RegExp;
  placeholder: string;
  rewrite?: (secret: string, names: ServerNames) => string;
  accept?: Accept;
}

const rule = (
  name: string,
  source: string,
  flags: string,
  placeholder = '',
  accept?: Accept
): RedactionRule => ({ name, pattern: new RegExp(source, `g${flags}`), placeholder, accept });

// A browser's reduced version (131.0.0.0).
const REDUCED_VERSION = /^[0-9]{1,4}\.0\.0\.0$/;

const acceptIPv4: Accept = (secret, before, after, options) => {
  if (!REDUCED_VERSION.test(secret)) return true;
  return !(options.versionPath && before === '' && after === '');
};

/**
 * A run of numbers inet_aton reads as an IPv4 address that looks like one (as Core's
 * acceptInetAton): any hex or octal part in a dotted form, a single number of at least 2^24,
 * four decimal parts, or a short decimal form that starts with 127, has a port, or follows "@"
 * or "/". A version field is never one.
 */
const acceptInetAton: Accept = (secret, before, _after, options) => {
  if (options.versionPath) return false;
  let port = false;
  const colon = secret.indexOf(':');
  if (colon >= 0) {
    secret = secret.slice(0, colon);
    port = true;
  }
  const values: bigint[] = [];
  let plain = true;
  for (const part of secret.toLowerCase().split('.')) {
    let digits = part;
    let pattern = /^[0-9]+$/;
    let prefix = '';
    if (part.startsWith('0x')) {
      digits = part.slice(2);
      pattern = /^[0-9a-f]+$/;
      prefix = '0x';
      plain = false;
    } else if (part.length > 1 && part[0] === '0') {
      digits = part.slice(1);
      pattern = /^[0-7]+$/;
      prefix = '0o';
      plain = false;
    }
    if (!pattern.test(digits)) return false;
    values.push(BigInt(prefix + digits));
  }
  // The last part fills the bytes the others leave.
  const last = values.length - 1;
  if (values.slice(0, last).some((value) => value > 255n)) return false;
  if (values[last] >= 1n << BigInt(8 * (4 - last))) return false;
  if (values.length === 1) return values[0] >= 1n << 24n;
  if (!plain || values.length === 4) return true;
  return values[0] === 127n || port || before === '@' || before === '/';
};

// Every dotted name is a host except a file name, or a two-label code property with no port
// (a code receiver first, and a last label that is not a generic top-level domain).
const acceptHostname: Accept = (secret) => {
  let name = secret.toLowerCase();
  let port = false;
  const colon = name.lastIndexOf(':');
  if (colon >= 0) {
    name = name.slice(0, colon);
    port = true;
  }
  const labels = name.split('.');
  const last = labels[labels.length - 1];
  if (fileLabels.has(last)) return false;
  return port || labels.length !== 2 || !codeReceivers.has(labels[0]) || genericTLDs.has(last);
};

function acceptBase64(secret: string): boolean {
  if (secret.endsWith('=') || secret.includes('+')) return true;
  if (!secret.includes('/') || secret.startsWith('/') || secret.endsWith('/')) return false;
  if (secret.split('/').some((segment) => segment.length >= 3 && /^[a-z]+$/.test(segment)))
    return false;
  return /[0-9]/.test(secret) && /[A-Z]/.test(secret) && /[a-z]/.test(secret);
}

const RULES: readonly RedactionRule[] = [
  rule(
    'cookie',
    String.raw`()(\b(?:set-)?cookie["']?[\t ]*[:=][^\r\n]*(?:\r?\n[\t ]+[^\r\n]*)*)()`,
    'i'
  ),
  // A header folded onto continuation lines goes whole, as cookies do.
  rule(
    'authorization_folded',
    String.raw`(\b(?:proxy-)?authori[sz]ation["']?[\t ]*:[\t ]*)([^\r\n]*(?:\r?\n[\t ]+[^\r\n]*)+)()`,
    'i',
    TOKEN
  ),
  rule(
    'authorization',
    String.raw`(\b(?:proxy-)?authori[sz]ation${SEPARATOR}["']?(?:(?:bearer|basic|token|digest)[\t ]+)?)([^\t\n\f\r ,;"']+)()`,
    'i',
    TOKEN
  ),
  rule('bearer', String.raw`(\bbearer[\t ]+)([A-Za-z0-9._~+/=-]{8,})()`, 'i', TOKEN),
  rule(
    'jwt',
    String.raw`()(\beyJ[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]*)()`,
    '',
    TOKEN
  ),
  {
    ...rule('url', String.raw`()(\b[A-Za-z][A-Za-z0-9+.-]{1,15}:\/\/[^\t\n\f\r "'<>]+)()`, ''),
    rewrite: rewriteURL,
  },
  rule('query', String.raw`(\/[A-Za-z0-9._~%/-]*)(\?[^\t\n\f\r "'<>]+)()`, ''),
  { name: 'grant', pattern: grantSegment, placeholder: RESOURCE },
  { name: 'resource', pattern: resourceSegment, placeholder: RESOURCE },
  // User info without a scheme goes with its host: [secret]@[host] (or [server]).
  {
    ...rule(
      'userinfo',
      String.raw`(^|[\t\n\f\r "'(<\[,;=])([^\t\n\f\r "'<>\[\]:@/]{1,64}:[^\t\n\f\r "'<>@/]{1,128}@(?:\[[0-9A-Fa-f:.]+\]|[\p{L}\p{N}][\p{L}\p{N}.-]*)(?::[0-9]{1,5})?)()`,
      'u'
    ),
    rewrite: rewriteUserinfo,
  },
  rule(
    'email',
    String.raw`()([\p{L}\p{N}._%+-]+@[\p{L}\p{N}-]+(?:\.[\p{L}\p{N}-]+)*\.(?:xn--[a-z0-9-]{1,59}|\p{L}{2,63}))()`,
    'iu',
    EMAIL
  ),
  rule(
    'device_code',
    String.raw`(^|[^A-Za-z0-9-])([a-hjkmnp-z2-9]{4}-[a-hjkmnp-z2-9]{4}-[a-hjkmnp-z2-9]{4})($|[^A-Za-z0-9-])`,
    'i',
    SECRET
  ),
  rule(
    'token_value',
    String.raw`((?:^|[^A-Za-z0-9])(?:${TOKEN_WORDS})${SEPARATOR})${QUOTED_OR_BARE}()`,
    'i',
    TOKEN
  ),
  rule(
    'secret_value',
    String.raw`((?:^|[^A-Za-z0-9])(?:${SECRET_WORDS})${SEPARATOR})${QUOTED_OR_BARE}()`,
    'i',
    SECRET
  ),
  rule(
    'pin',
    String.raw`(\bpin(?:[\t ]*code)?(?:["']?[\t ]*(?:[=:]|is|was))?[\t ]*["']?)([0-9]{4,10})()`,
    'i',
    SECRET
  ),
  // Home directories in any case, a username with spaces included.
  rule('home_path', String.raw`()(\/(?:users|home)\/+[^/"':\r\n]+)()`, 'i', HOME),
  // With or without its drive; never inside a longer path (\\nas\Users\alice is UNC).
  rule(
    'windows_home_path',
    String.raw`(^|[^\\\p{L}\p{N}])((?:[a-z]:[\t ]*)?\\{1,2}(?:users|documents and settings)\\{1,2}[^\\"':\r\n]+)()`,
    'iu',
    HOME
  ),
  // Whole, to its last component; a component may hold spaces but never ends in one;
  // backslashes may be doubled (JSON-escaped); never right after a drive's colon.
  rule(
    'unc_path',
    String.raw`(^|[^:\\])(\\\\(?:\\\\)?[^\\\t\n\f\r "'](?:[^\\\t\n\f\r"']*[^\\\t\n\f\r "'])?(?:\\{1,2}(?:[^\\\t\n\f\r"']*[^\\\t\n\f\r "']))+)()`,
    '',
    HOST
  ),
  rule(
    'bracketed_ipv6',
    String.raw`()(\[[0-9A-Fa-f.]*:[0-9A-Fa-f:.]*\](?::[0-9]{1,5})?)()`,
    '',
    HOST
  ),
  rule('ipv4_mapped', String.raw`(^|[^0-9a-z:])(::ffff:(?:0{1,4}:)?${IPV4})($|[^0-9.])`, 'i', HOST),
  rule('ipv4', String.raw`(^|[^0-9.])(${IPV4}(?::[0-9]{1,5})?)($|[^0-9.])`, '', HOST, acceptIPv4),
  // Every other way inet_aton reads an IPv4 address (0x7f000001, 0177.0.0.1, 2130706433, 127.1).
  rule(
    'ipv4_inet',
    String.raw`(^|[^\p{L}\p{N}._-])((?:0x[0-9a-f]{1,8}|[0-9]{1,10})(?:\.(?:0x[0-9a-f]{1,8}|[0-9]{1,10})){0,3}(?::[0-9]{1,5})?)($|[^\p{L}\p{N}._-]|\.(?:$|[^\p{L}\p{N}]))`,
    'iu',
    HOST,
    acceptInetAton
  ),
  rule(
    'ipv6',
    String.raw`(^|[^0-9a-z:])((?:[0-9a-f]{1,4}:){4,7}[0-9a-f]{1,4}|(?:[0-9a-f]{1,4}:){1,6}:[0-9a-f]{0,4}(?::[0-9a-f]{1,4}){0,5}|::(?:[0-9a-f]{1,4}:){1,6}[0-9a-f]{1,4}|::1)($|[^0-9a-z:])`,
    'i',
    HOST
  ),
  rule(
    'localhost',
    String.raw`(^|[^A-Za-z0-9.-])(localhost(?::[0-9]{1,5})?)($|[^A-Za-z0-9-])`,
    'i',
    HOST
  ),
  // Any dotted name in any script ending in letters or punycode.
  rule(
    'hostname',
    String.raw`(^|[^\p{L}\p{N}.@-])((?:[\p{L}\p{N}](?:[\p{L}\p{N}-]{0,61}[\p{L}\p{N}])?\.)+(?:xn--[a-z0-9-]{1,59}|\p{L}{2,63})(?::[0-9]{1,5})?)($|[^\p{L}\p{N}-])`,
    'iu',
    HOST,
    acceptHostname
  ),
  rule(
    'base64',
    String.raw`(^|[^A-Za-z0-9+/=_-])([A-Za-z0-9+/]{16,}={0,2})($|[^A-Za-z0-9+/=_-])`,
    '',
    SECRET,
    acceptBase64
  ),
  rule('opaque', String.raw`(^|[^A-Za-z0-9_-])([A-Za-z0-9_-]{40,})($|[^A-Za-z0-9_-])`, '', SECRET),
];

const MAX_RULE_PASSES = 8;
const MAX_DECODED_TOKEN = 4096;
// Decoded while %XX remains, up to four times (%25253A).
const MAX_DECODE_PASSES = 4;
// The same characters Core folds (normalizeText), as code points.
const codePoints = (...values: (number | [number, number])[]): string =>
  values
    .map((value) =>
      Array.isArray(value)
        ? `\\u${value[0].toString(16).padStart(4, '0')}-\\u${value[1].toString(16).padStart(4, '0')}`
        : `\\u${value.toString(16).padStart(4, '0')}`
    )
    .join('');
const FOLDED_SPACES = new RegExp(
  `[${codePoints(0x00a0, 0x0085, 0x1680, [0x2000, 0x200a], 0x2028, 0x2029, 0x202f, 0x205f, 0x3000)}]`,
  'g'
);
// Unicode's Default_Ignorable_Code_Point, bidi controls among them (as Core's
// defaultIgnorableSpans).
const DEFAULT_IGNORABLE = new RegExp(
  `[${(
    [
      [0x00ad, 0x00ad],
      [0x034f, 0x034f],
      [0x061c, 0x061c],
      [0x115f, 0x1160],
      [0x17b4, 0x17b5],
      [0x180b, 0x180f],
      [0x200b, 0x200f],
      [0x202a, 0x202e],
      [0x2060, 0x206f],
      [0x3164, 0x3164],
      [0xfe00, 0xfe0f],
      [0xfeff, 0xfeff],
      [0xffa0, 0xffa0],
      [0xfff0, 0xfff8],
      [0x1bca0, 0x1bca3],
      [0x1d173, 0x1d17a],
      [0xe0000, 0xe0fff],
    ] as const
  )
    .map(([low, high]) => `\\u{${low.toString(16)}}-\\u{${high.toString(16)}}`)
    .join('')}]`,
  'gu'
);

/**
 * NFKC, every remaining Unicode space a plain space, and every default-ignorable character
 * (zero-width characters, bidi controls, the soft hyphen, the combining grapheme joiner,
 * variation selectors) gone, so none can split a word a rule reads.
 */
export function normalizeText(text: string): string {
  return text.normalize('NFKC').replace(FOLDED_SPACES, ' ').replace(DEFAULT_IGNORABLE, '');
}

export interface Redaction {
  text: string;
  /** How many values were replaced; zero for text already redacted. */
  redactions: number;
}

/** The field a value is (as Core's redactOptions): its context exception. */
export interface FieldContext {
  versionPath?: boolean;
}

/**
 * Applies every rule to text. Idempotent: redacting the output again replaces nothing.
 * serverHosts names the user's own server, whose names become [server] whatever their suffix.
 */
export function redactText(text: string, serverHosts: readonly string[] = []): Redaction {
  return redactField(text, serverHosts, {});
}

/** text as the value of a field with context's exceptions. */
export function redactField(
  text: string,
  serverHosts: readonly string[],
  context: FieldContext
): Redaction {
  return redact(text, { names: serverNames(serverHosts), versionPath: !!context.versionPath });
}

const PERCENT = /%[0-9A-Fa-f]{2}/;
// A JSON-escaped run: a \uXXXX escape or an escaped slash.
const JSON_ESCAPE = /\\(?:u[0-9A-Fa-f]{4}|\/)/;
const utf8Length = (text: string): number => textBytes.encode(text).length;

function redact(text: string, options: RedactOptions): Redaction {
  if (!text) return { text, redactions: 0 };
  // Encoded runs first (fail closed): each is decoded completely and the decoded text replaces
  // it, so the rules then read the whole decoded text; a run that cannot be read completely is
  // redacted whole.
  let failed = 0;
  const decodedText = normalizeText(text).replace(/[^\t\n\f\r ]+/g, (token) => {
    if (!PERCENT.test(token) && !JSON_ESCAPE.test(token)) return token;
    const decoded = decodeToken(token);
    if (decoded === null) {
      failed++;
      return REDACTED;
    }
    return normalizeText(decoded);
  });
  const [output, count] = applyRules(decodedText, options);
  return { text: output, redactions: count + failed };
}

/** One encoded run decoded completely (as Core's decodeToken), or null. */
function decodeToken(token: string): string | null {
  if (utf8Length(token) > MAX_DECODED_TOKEN) return null;
  let decoded = token;
  if (JSON_ESCAPE.test(decoded)) {
    const next = jsonUnescape(decoded);
    if (next === null) return null;
    decoded = next;
  }
  for (let pass = 0; PERCENT.test(decoded); pass++) {
    if (pass === MAX_DECODE_PASSES) return null;
    const next = percentDecode(decoded);
    if (next === null) return null;
    decoded = next;
  }
  // A control character decoded from an escape (\n, \f, %0A) means the run was not what it
  // seemed (a Windows path read as JSON escapes): redacted whole.
  for (const character of decoded) {
    const point = character.codePointAt(0)!;
    if (point < 0x20 || point === 0x7f) return null;
  }
  return decoded;
}

const hex4 = (text: string, start: number): number | null =>
  /^[0-9A-Fa-f]{4}$/.test(text.slice(start, start + 4)) && start + 4 <= text.length
    ? parseInt(text.slice(start, start + 4), 16)
    : null;

/** Every JSON string escape read, left to right; an invalid one or a lone surrogate fails. */
function jsonUnescape(token: string): string | null {
  let output = '';
  for (let index = 0; index < token.length; index++) {
    if (token[index] !== '\\') {
      output += token[index];
      continue;
    }
    if (index + 1 >= token.length) return null;
    index++;
    const escape = token[index];
    if (escape === '"' || escape === '\\' || escape === '/') output += escape;
    else if (escape === 'b') output += '\b';
    else if (escape === 'f') output += '\f';
    else if (escape === 'n') output += '\n';
    else if (escape === 'r') output += '\r';
    else if (escape === 't') output += '\t';
    else if (escape === 'u') {
      const unit = hex4(token, index + 1);
      if (unit === null) return null;
      index += 4;
      if (unit >= 0xd800 && unit <= 0xdbff) {
        if (index + 6 >= token.length || token[index + 1] !== '\\' || token[index + 2] !== 'u')
          return null;
        const low = hex4(token, index + 3);
        if (low === null || low < 0xdc00 || low > 0xdfff) return null;
        index += 6;
        output += String.fromCodePoint(0x10000 + ((unit - 0xd800) << 10) + (low - 0xdc00));
      } else if (unit >= 0xdc00 && unit <= 0xdfff) return null;
      else output += String.fromCharCode(unit);
    } else return null;
  }
  return output;
}

function applyRules(text: string, options: RedactOptions): [string, number] {
  let count = 0;
  for (const item of RULES) {
    for (let pass = 0; pass < MAX_RULE_PASSES; pass++) {
      const [next, changed] = applyRule(item, text, options);
      if (changed === 0) break;
      text = next;
      count += changed;
    }
  }
  // Last: the server's own names, as complete hosts, once every other rule has had the text, so
  // knowing more names never redacts less.
  const [next, changed] = options.names.replace(text);
  return [next, count + changed];
}

/** At most this many of the server's names are redacted (as Core's MaxServerNames). */
export const MAX_SERVER_NAMES = 8;

/** The user's own server's names, held to DNS limits and compiled once (as Core's ServerNames). */
interface ServerNames {
  readonly names: readonly string[];
  has(host: string): boolean;
  replace(text: string): [string, number];
}

const isIPAddress = (name: string): boolean => {
  if (/^[0-9.]+$/.test(name)) {
    const octets = name.split('.');
    return (
      octets.length === 4 &&
      octets.every((octet) => /^(0|[1-9][0-9]{0,2})$/.test(octet) && Number(octet) <= 255)
    );
  }
  if (!name.includes(':') || !/^[0-9a-f:.]+$/.test(name)) return false;
  try {
    return new URL(`http://[${name}]/`).hostname !== '';
  } catch {
    return false;
  }
};

/**
 * host as a server name (as Core's ValidServerName): port and one terminal dot dropped,
 * normalized and lower case, labels of letters, digits and hyphens in any script within DNS
 * limits in their ASCII form, or an IP address; else null.
 */
export function validServerName(host: string): string | null {
  const trimmed = host.trim();
  if (!trimmed || trimmed.length > 1024) return null;
  let name = normalizeText(stripPort(trimmed)).toLowerCase();
  if (name.endsWith('.')) name = name.slice(0, -1);
  if (!name || name === HOST || name === SERVER) return null;
  if (isIPAddress(name)) return name;
  if (!name.split('.').every((label) => /^[\p{L}\p{N}-]+$/u.test(label))) return null;
  const forms = hostForms(name);
  if (!forms) return null;
  const ascii = forms[forms.length - 1];
  if (ascii.length > 253 || ascii.split('.').some((label) => label.length > 63)) return null;
  return name;
}

const compiled = new Map<string, ServerNames>();

function serverNames(hosts: readonly string[]): ServerNames {
  const cacheKey = hosts.join('\n');
  const cached = compiled.get(cacheKey);
  if (cached) return cached;
  const names: string[] = [];
  const matchers: RegExp[] = [];
  let kept = 0;
  for (const host of hosts) {
    const name = validServerName(host);
    if (name === null || names.includes(name) || kept >= MAX_SERVER_NAMES) continue;
    const forms = isIPAddress(name) ? [name] : hostForms(name);
    if (!forms) continue;
    kept++;
    for (const form of forms) {
      if (names.includes(form)) continue;
      names.push(form);
      const escaped = form.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
      // A complete host only: no label character, and no dot going on into another label.
      matchers.push(
        new RegExp(
          `(^|[^\\p{L}\\p{N}.-])(${escaped})($|[^\\p{L}\\p{N}.-]|\\.(?:$|[^\\p{L}\\p{N}-]))`,
          'giu'
        )
      );
    }
  }
  const result: ServerNames = {
    names,
    has: (host) => names.includes(host.endsWith('.') ? host.slice(0, -1) : host),
    replace: (text) => {
      let count = 0;
      for (const pattern of matchers) {
        for (let pass = 0; pass < MAX_RULE_PASSES; pass++) {
          let output = '';
          let last = 0;
          let found = 0;
          for (const match of text.matchAll(pattern)) {
            if (match.index === undefined) continue;
            const start = match.index + match[1].length;
            output += text.slice(last, start) + SERVER;
            last = start + match[2].length;
            found++;
          }
          if (found === 0) break;
          text = output + text.slice(last);
          count += found;
        }
      }
      return [text, count];
    },
  };
  if (compiled.size > 16) compiled.clear();
  compiled.set(cacheKey, result);
  return result;
}

const utf8 = new TextDecoder('utf-8', { fatal: true });
const textBytes = new TextEncoder();

/** Decodes every %XX once (as Go does, byte by byte); the result must be valid UTF-8. */
function percentDecode(token: string): string | null {
  const source = textBytes.encode(token);
  const bytes: number[] = [];
  const hex = (code: number) =>
    code >= 48 && code <= 57
      ? code - 48
      : code >= 97 && code <= 102
        ? code - 87
        : code >= 65 && code <= 70
          ? code - 55
          : -1;
  for (let index = 0; index < source.length; index++) {
    const high = index + 2 < source.length ? hex(source[index + 1]) : -1;
    const low = index + 2 < source.length ? hex(source[index + 2]) : -1;
    if (source[index] === 37 && high >= 0 && low >= 0) {
      bytes.push((high << 4) | low);
      index += 2;
    } else {
      bytes.push(source[index]);
    }
  }
  try {
    return utf8.decode(new Uint8Array(bytes));
  } catch {
    return null;
  }
}

/** The start of the code point that ends text[0, position). */
const previousCodePoint = (text: string, position: number): number => {
  if (position <= 0) return 0;
  const low = text.charCodeAt(position - 1);
  const high = position >= 2 ? text.charCodeAt(position - 2) : 0;
  return low >= 0xdc00 && low <= 0xdfff && high >= 0xd800 && high <= 0xdbff
    ? position - 2
    : position - 1;
};

// As Core's applyRule: a rejected match has used up the boundary after it, so the search starts
// again right after the rejected secret, with the code point before it as context.
function applyRule(item: RedactionRule, text: string, options: RedactOptions): [string, number] {
  const { names } = options;
  let output = '';
  let last = 0;
  let changed = 0;
  let position = 0;
  for (;;) {
    const context = previousCodePoint(text, position);
    let rescan = -1;
    for (const match of text.slice(context).matchAll(item.pattern)) {
      const prefix = match[1] ?? '';
      const secret = match[2];
      if (secret === undefined || match.index === undefined) continue;
      const start = context + match.index + prefix.length;
      if (start < position) {
        // The search's own start let this match begin in the context character: it is none,
        // and it may have used the boundary the next match needs. Search again one on.
        if (position < text.length) {
          rescan = position + (text.codePointAt(position)! > 0xffff ? 2 : 1);
          break;
        }
        continue;
      }
      const end = start + secret.length;
      const suffix = match[3] ?? '';
      if (item.accept && !item.accept(secret, prefix, suffix, options)) {
        if (suffix.length > 0 && end > position) {
          rescan = end;
          break;
        }
        continue;
      }
      let replacement = item.placeholder;
      if (item.rewrite) replacement = item.rewrite(secret, names);
      else if (
        (item.name === 'hostname' || item.name === 'localhost') &&
        names.has(stripPort(secret))
      )
        replacement = SERVER;
      if (replacement === secret) continue;
      output += text.slice(last, start) + replacement;
      last = end;
      changed++;
    }
    if (rescan < 0) break;
    position = rescan;
  }
  if (changed === 0) return [text, 0];
  return [output + text.slice(last), changed];
}

const URL_PARTS = /^([A-Za-z][A-Za-z0-9+.-]*:\/\/)(?:[^/?#@]*@)?([^/?#]*)([^?#]*)/;

function rewriteURL(raw: string, names: ServerNames): string {
  const parts = raw.match(URL_PARTS);
  if (!parts) return raw;
  const name = stripPort(parts[2]);
  let host = HOST;
  if (name === HOST || name === SERVER) host = name;
  else if (names.has(name)) host = SERVER;
  let path = parts[3];
  for (const segment of [grantSegment, resourceSegment]) {
    path = path.replace(segment, (_match, keep: string) => `${keep}${RESOURCE}`);
  }
  return parts[1] + host + path;
}

/** User info and its host: [secret]@[server] for the server's own name, else [secret]@[host]. */
function rewriteUserinfo(secret: string, names: ServerNames): string {
  let host = stripPort(secret.slice(secret.lastIndexOf('@') + 1));
  if (host.endsWith('.')) host = host.slice(0, -1);
  return `${SECRET}@${names.has(host) ? SERVER : HOST}`;
}

function stripPort(raw: string): string {
  const host = raw.toLowerCase();
  if (host.startsWith('[')) {
    const end = host.indexOf(']');
    if (end > 0) {
      const inner = host.slice(1, end);
      return inner === 'host' || inner === 'server' ? host.slice(0, end + 1) : inner;
    }
  }
  const index = host.lastIndexOf(':');
  if (index >= 0 && host.split(':').length === 2) return host.slice(0, index);
  return host;
}

/** The hosts this page knows as the user's own server. */
export function ownServerHosts(): string[] {
  try {
    return typeof window === 'undefined' ? [] : [window.location.host, window.location.hostname];
  } catch {
    return [];
  }
}
