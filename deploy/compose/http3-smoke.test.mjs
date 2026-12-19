import assert from "node:assert/strict";
import test from "node:test";
import { checkTransport } from "./http3-smoke.mjs";

const base = { SMOKE_BASE_URL: "https://velvet.example.com" };
const fixture = {
  ...base,
  SMOKE_SCENE_ID: "scene",
  SMOKE_RENDITION_ID: "test",
  SMOKE_AUTH_COOKIE: "velvet=fixture",
};

function response(_, args, opts) {
  const version = args.includes("--http3-only") ? "3" : "2";
  const media = args.includes("--range");
  assert.equal(args[0], "--disable");
  assert.ok(!args.includes("--location"));
  assert.ok(!args.includes("--insecure"));
  assert.ok(!args.join(" ").includes(fixture.SMOKE_AUTH_COOKIE));
  assert.equal(opts.env.SMOKE_AUTH_COOKIE, undefined);
  assert.equal(opts.input, media ? "Cookie: velvet=fixture\n" : "");
  return {
    status: 0,
    stdout: media ? Buffer.alloc(4194304) : Buffer.from('{"status":"READY"}'),
    stderr: Buffer.from(
      [
        version,
        media ? "206" : "200",
        "0.020",
        "0.25",
        media ? "bytes 4194304-8388607/8388608" : "",
        media ? "video/mp4" : "application/json",
      ].join("\n"),
    ),
  };
}

test("checks both negotiated protocols and only sends credentials on the optional range", () => {
  assert.equal(checkTransport(base, response).length, 1);
  const result = checkTransport(fixture, response);
  assert.deepEqual(
    result[1].samples.map((s) => s.protocol),
    ["2", "3"],
  );
  assert.equal(result[1].samples[0].bytes, 4194304);
  assert.ok(!JSON.stringify(result).includes("fixture"));
});

test("rejects unsafe origins, paths and headers before sending requests", () => {
  for (const invalid of [
    { SMOKE_BASE_URL: "http://example.com" },
    { SMOKE_BASE_URL: "https://user@example.com" },
    { SMOKE_SCENE_ID: "../go" },
    { SMOKE_AUTH_COOKIE: "x\r\nHost: example.com" },
    { SMOKE_RENDITION_ID: "" },
  ]) {
    let calls = 0;
    assert.throws(() =>
      checkTransport({ ...fixture, ...invalid }, () => calls++),
    );
    assert.equal(calls, 0);
  }
});

test("rejects downgrade, redirects, wrong ranges and mismatched bytes", () => {
  for (const mutate of [
    (r) => r.stderr.write("2"),
    (r) => r.stderr.write("3\n302"),
    (r) =>
      (r.stderr = Buffer.from(r.stderr.toString().replace("4194304", "0"))),
    (r) => (r.stdout[0] = 1),
  ]) {
    assert.throws(() =>
      checkTransport(fixture, (...args) => {
        const result = response(...args);
        if (args[1].includes("--http3-only") && args[1].includes("--range"))
          mutate(result);
        return result;
      }),
    );
  }
});
