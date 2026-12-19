import { test } from "node:test";
import assert from "node:assert/strict";
import {
  mkdtempSync,
  readFileSync,
  readdirSync,
  rmSync,
  statSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { transcribe } from "./generate-subtitles.mjs";

test("only audio reaches Speaches and output is private and never overwritten", (t) => {
  const dir = mkdtempSync(join(tmpdir(), "velvet-vtt-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const output = join(dir, "test.vtt");
  const source = "/media/movie with spaces.mp4";
  const audio = Buffer.from("audio");
  const vtt = "WEBVTT\n\n00:00:01.000 --> 00:00:02.000\nExample\n";
  const run = (args, input) => {
    if (args[0] === "velvet-server") {
      assert.equal(args[args.indexOf("-i") + 1], source);
      assert.ok(args.includes("0:a:0"));
      return audio;
    }
    assert.equal(args[0], "speaches");
    assert.equal(input, audio);
    assert.ok(!args.includes(source));
    assert.ok(args.includes("model=chosen/model"));
    assert.ok(args.includes("language=en"));
    assert.ok(args.includes("response_format=vtt"));
    assert.equal(args.at(-1), "http://127.0.0.1:8000/v1/audio/transcriptions");
    return Buffer.from(vtt);
  };
  const params = [source, "chosen/model", output, "en"];
  assert.throws(
    () => transcribe(["https://example.org/test", ...params.slice(1)], run),
    /Usage/,
  );
  assert.throws(
    () => transcribe(params, () => Buffer.from("WEBVTT\n")),
    /No usable/,
  );
  assert.deepEqual(readdirSync(dir), []);
  transcribe(params, run);
  assert.equal(readFileSync(output, "utf8"), vtt);
  assert.equal(statSync(output).mode & 0o077, 0);
  assert.throws(() => transcribe(params, run), { code: "EEXIST" });
});
