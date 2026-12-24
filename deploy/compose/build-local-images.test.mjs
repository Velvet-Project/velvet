import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { readFileSync } from "node:fs";
import test from "node:test";

const source = readFileSync(new URL("./build-local-images.sh", import.meta.url), "utf8");
const reader = source.slice(source.indexOf("transfer_image_id()"), source.indexOf("SERVER_IMAGE_ID=$("));
const tag = "velvet-server:local-abcdef123456";
const digest = "a".repeat(64);
const image = { RepoTags: [tag], Config: digest + ".json" };

// Supply just the saved manifest to the same shell function used by the build.
function inspect(entries) {
  return spawnSync("sh", ["-c", 'tar() { cat; }\n' + reader + '\ntransfer_image_id "$1"', "test", tag],
    { input: JSON.stringify(entries), encoding: "utf8" });
}

test("local export accepts Docker and OCI config digests with exact local or qualified tags", () => {
  for (const entry of [image, { RepoTags: ["docker.io/library/" + tag], Config: "blobs/sha256/" + digest }]) {
    const result = inspect([{ RepoTags: null }, entry]);
    assert.equal(result.status, 0, result.stderr);
    assert.equal(result.stdout, "sha256:" + digest);
  }
});

test("local export refuses other registries, ambiguous tags and malformed config digests", () => {
  for (const entries of [
    [{ ...image, RepoTags: ["example.org/library/" + tag] }],
    [image, { ...image, RepoTags: ["docker.io/library/" + tag] }],
    [{ ...image, Config: "blobs/sha256/bad" }],
  ]) {
    assert.equal(inspect(entries).status, 1);
  }
});
