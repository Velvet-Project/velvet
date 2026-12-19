// Read-only edge check. Force each protocol so TCP fallback cannot pass for QUIC.
import { spawnSync } from "node:child_process";
import { pathToFileURL } from "node:url";

// Only messages created here can be shown to an operator.
class CheckError extends Error {}

const size = 4 * 1024 * 1024;
const range = `${size}-${2 * size - 1}`;
const fields = [
  "%{http_version}",
  "%{response_code}",
  "%{time_starttransfer}",
  "%{time_total}",
  "%header{content-range}",
  "%{content_type}",
];

function request(url, protocol, cookie, run) {
  const media = Boolean(cookie);
  const env = { ...process.env };
  delete env.SMOKE_AUTH_COOKIE;
  const result = run(
    "curl",
    [
      "--disable",
      "--silent",
      "--proto",
      "=https",
      "--globoff",
      protocol === "3" ? "--http3-only" : "--http2",
      "--connect-timeout",
      "5",
      "--max-time",
      "20",
      "--max-filesize",
      String(media ? size : 65536),
      "--write-out",
      "%{stderr}" + fields.join("\n"),
      ...(media ? ["--range", range, "--header", "@-"] : []),
      url.href,
    ],
    {
      env,
      input: media ? `Cookie: ${cookie}\n` : "",
      timeout: 22000,
      maxBuffer: size + 65536,
    },
  );
  if (result.status !== 0 || result.error) {
    throw new CheckError(
      `HTTP/${protocol} transfer failed (curl ${result.status ?? "unavailable"})`,
    );
  }
  const [negotiated, status, first, total, contentRange, type] = result.stderr
    .toString()
    .split("\n");
  if (negotiated !== protocol || status !== (media ? "206" : "200")) {
    throw new CheckError(
      `Expected HTTP/${protocol} and ${media ? "206" : "200"}`,
    );
  }
  const bytes = result.stdout;
  if (media) {
    const [bounds, length, extra] = contentRange.split("/");
    if (
      bounds !== "bytes " + range ||
      extra !== undefined ||
      !/^\d+$/.test(length) ||
      Number(length) < 2 * size ||
      bytes.length !== size ||
      !/^(video\/|application\/octet-stream)/i.test(type)
    ) {
      throw new CheckError("Invalid media range");
    }
  } else if (JSON.parse(bytes).status !== "READY") {
    throw new CheckError("Velvet Web is not ready");
  }
  return {
    bytes,
    contentRange,
    timing: {
      protocol,
      firstByteMs: Math.round(Number(first) * 1000),
      totalMs: Math.round(Number(total) * 1000),
      bytes: bytes.length,
    },
  };
}

export function checkTransport(config, run = spawnSync) {
  const {
    SMOKE_BASE_URL: base,
    SMOKE_SCENE_ID: scene,
    SMOKE_RENDITION_ID: rendition,
    SMOKE_AUTH_COOKIE: cookie,
  } = config;
  const origin = new URL(base);
  if (origin.protocol !== "https:" || origin.href !== origin.origin + "/") {
    throw new CheckError("Expected an HTTPS origin");
  }
  const paths = ["/healthz"];
  if (scene || rendition || cookie) {
    if (
      ![scene, rendition].every(
        (id) => id && /^[A-Za-z0-9-]{1,80}$/.test(id),
      ) ||
      !cookie ||
      /[^\x20-\x7e]/.test(cookie)
    ) {
      throw new CheckError(
        "Expected scene ID, rendition ID and a single-line cookie",
      );
    }
    paths.push(`/api/v1/scenes/${scene}/renditions/${rendition}/original`);
  }
  return paths.map((path, index) => {
    const url = new URL(path, origin);
    const read = (protocol) => request(url, protocol, index ? cookie : "", run);
    const h2 = read("2");
    const h3 = read("3");
    if (
      index &&
      (h2.contentRange !== h3.contentRange || !h2.bytes.equals(h3.bytes))
    ) {
      throw new CheckError("Media differs between HTTP/2 and HTTP/3");
    }
    return {
      check: index ? "range" : "health",
      samples: [h2.timing, h3.timing],
    };
  });
}

if (
  process.argv[1] &&
  import.meta.url === pathToFileURL(process.argv[1]).href
) {
  try {
    console.log(JSON.stringify(checkTransport(process.env)));
  } catch (error) {
    // A URL or response body may contain private information.
    console.error(
      error instanceof CheckError
        ? error.message
        : "Check the HTTPS origin and Velvet health response.",
    );
    process.exitCode = 1;
  }
}
