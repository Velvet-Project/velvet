import assert from "node:assert/strict";
import { execFile, execFileSync, spawnSync } from "node:child_process";
import { copyFileSync, existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { createSecureContext, TLSSocket } from "node:tls";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";

const cwd = fileURLToPath(new URL(".", import.meta.url));
const fixture = {
  VELVET_DATA_PATH: "/synthetic/data",
  VELVET_MEDIA_PATH: "/synthetic/media",
  VELVET_POSTGRES_PASSWORD: "test",
  VELVET_BOOTSTRAP_DEVICE_TOKEN: "test",
  VELVET_METADATA_CREDENTIAL_KEY: "test",
  VELVET_DEVICE_TOKEN_SECRET: "test",
  VELVET_PROXY_NETWORK: "synthetic-proxy",
  VELVET_WEB_LAN_ADDRESS: "192.0.2.10",
  VELVET_SPEACHES_IMAGE: "example.invalid/speaches@sha256:" + "a".repeat(64),
  PUID: "1234", PGID: "2345",
};

// Explicit empty env file and synthetic mounts. No user settings, images or running stack needed.
function config(...overlays) {
  const files = ["compose.yaml", ...overlays].flatMap(file => ["-f", file]);
  return JSON.parse(execFileSync("docker", [
    "compose", "--env-file", "/dev/null", ...files, "config", "--format", "json",
  ], { cwd, env: { HOME: process.env.HOME, PATH: process.env.PATH, ...fixture } })).services;
}

test("rootless changes only the application identities and narrowly scopes initialization", () => {
  const base = config();
  const services = config("compose.rootless.yaml");
  for (const name of ["velvet-server", "velvet-web"]) {
    const app = services[name];
    assert.equal(base[name].user, "1234:2345");
    assert.equal(app.user, "0:0");
    assert.equal(app.read_only, true);
    assert.deepEqual(app.cap_drop, ["ALL"]);
    assert.deepEqual(app.security_opt, ["no-new-privileges:true"]);
    assert.deepEqual(app.volumes, base[name].volumes);
    assert.ok(!app.privileged && !app.cap_add && !app.devices && !app.ports);
  }
  const media = services["velvet-server"].volumes.find(mount => mount.target === "/media");
  assert.equal(media.read_only, true);
  assert.equal(media.bind.create_host_path, false);
  assert.equal(services.postgres.user, base.postgres.user);
  assert.deepEqual(services.postgres.command, base.postgres.command);
  assert.deepEqual(services.valkey, base.valkey);
  assert.equal(services.valkey.user, "999:1000");
  for (const name of ["postgres", "valkey", "velvet-server"]) {
    assert.equal(services[name].depends_on["data-init"].condition, "service_completed_successfully");
  }
  const init = services["data-init"];
  assert.equal(init.read_only, true);
  assert.deepEqual(init.cap_drop, ["ALL"]);
  assert.deepEqual(init.cap_add, ["CHOWN"]);
  assert.deepEqual(init.volumes.map(volume => volume.target), ["/data"]);
  const script = init.command[2].replaceAll("$$", () => "$");
  execFileSync("sh", ["-n", "-c", script]);
  assert.doesNotMatch(script, /(?:chown|chmod)\s+-R/);
  assert.deepEqual(script.match(/chown .+/g), ["chown 999:1000 /data/valkey"]);
  assert.ok(script.indexOf("/proc/self/uid_map") >= 0 && script.indexOf("/proc/self/uid_map") < script.indexOf("mkdir"));
});

test("the namespace check requires both host account IDs and enough subordinate IDs", t => {
  const dir = mkdtempSync(join(tmpdir(), "velvet-idmap-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const script = config("compose.rootless.yaml")["data-init"].command[2].replaceAll("$$", () => "$");
  // Execute only the guard against fixtures. Never expose host data to the initialization steps.
  const guard = script.slice(0, script.indexOf("\ndone\n") + 5).replaceAll("/proc/self/", "./");
  const mapped = "0 1000 1\n1 100000 65536\n";
  const rootful = "0 0 4294967295\n";
  for (const [uid, gid, status] of [
    [mapped, mapped, 0],
    [rootful, mapped, 1],
    [mapped, rootful, 1],
    ["0 1000 1\n1 100000 999\n", mapped, 1],
    ["0 100000 65536\n", mapped, 1],
  ]) {
    writeFileSync(join(dir, "uid_map"), uid);
    writeFileSync(join(dir, "gid_map"), gid);
    const result = spawnSync("sh", ["-ec", guard], { cwd: dir, encoding: "utf8" });
    assert.equal(result.status, status, result.stderr);
    if (status === 1) assert.match(result.stderr, /requires rootless Docker/);
  }
});

test("rootless composes with every Web publication option", () => {
  for (const overlay of ["compose.loopback.yaml", "compose.lan.yaml", "compose.proxy.yaml"]) {
    const base = config(overlay);
    const rootless = config("compose.rootless.yaml", overlay);
    for (const [name, service] of Object.entries(rootless)) {
      assert.deepEqual(service.ports, base[name].ports);
      assert.deepEqual(service.networks, base[name].networks);
    }
  }
});

test("preflight refuses rootful, remapped and unreachable daemons before creating data", t => {
  const dir = mkdtempSync(join(tmpdir(), "velvet-preflight-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  copyFileSync(join(cwd, "preflight.sh"), join(dir, "preflight.sh"));
  writeFileSync(join(dir, ".env"), "COMPOSE_FILE=compose.yaml:compose.rootless.yaml\n");
  const data = join(dir, "data");
  for (const reply of ["echo name=seccomp", "echo name=userns", "exit 1"]) {
    writeFileSync(join(dir, "docker"), "#!/bin/sh\n" + reply + "\n", { mode: 0o700 });
    const result = spawnSync("sh", ["preflight.sh"], {
      cwd: dir, encoding: "utf8",
      env: { ...fixture, PATH: dir + ":" + process.env.PATH, VELVET_DATA_PATH: data, VELVET_MEDIA_PATH: dir },
    });
    assert.equal(result.status, 1);
    assert.match(result.stderr, /requires an active rootless Docker daemon/);
    assert.equal(existsSync(data), false);
  }
});

test("preflight refuses a LAN address on every interface, and devices trusted as the proxy", t => {
  const dir = mkdtempSync(join(tmpdir(), "velvet-lan-preflight-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  for (const file of ["preflight.sh", "compose.yaml"]) copyFileSync(join(cwd, file), join(dir, file));
  for (const [settings, expected, shell] of [
    ["", /VELVET_WEB_LAN_ADDRESS must be/],
    ["VELVET_WEB_LAN_ADDRESS=0.0.0.0\n", /VELVET_WEB_LAN_ADDRESS must be/],
    ["VELVET_WEB_LAN_ADDRESS=192.0.2.10\nVELVET_WEB_BEHIND_PROXY=true\n", /leave VELVET_WEB_BEHIND_PROXY and/],
    ["VELVET_WEB_LAN_ADDRESS=192.0.2.10\nVELVET_WEB_TRUSTED_PROXIES=192.0.2.0/24\n", /VELVET_WEB_TRUSTED_PROXIES empty/],
    ["VELVET_WEB_LAN_ADDRESS=192.0.2.10\n", /Unset VELVET_WEB_LAN_ADDRESS/, { VELVET_WEB_LAN_ADDRESS: "0.0.0.0" }],
    ["VELVET_WEB_LAN_ADDRESS=192.0.2.10\n", /plain HTTP on 192\.0\.2\.10/],
  ]) {
    writeFileSync(join(dir, ".env"), "COMPOSE_FILE=compose.yaml:compose.lan.yaml\n" + settings);
    const { VELVET_WEB_LAN_ADDRESS: _, ...rest } = fixture;
    const result = spawnSync("sh", ["preflight.sh"], {
      cwd: dir, encoding: "utf8", env: { ...rest, PATH: process.env.PATH, VELVET_MEDIA_PATH: dir, VELVET_DATA_PATH: join(dir, "data"), ...shell },
    });
    assert.equal(result.status, 1);
    assert.match(result.stderr, expected);
  }
});

test("Speaches is opt-in and shares a dedicated network only with Server", () => {
  const base = config();
  assert.equal(base.speaches, undefined);
  const services = config("compose.speaches.yaml");
  const speech = services.speaches;
  assert.equal(speech.image, fixture.VELVET_SPEACHES_IMAGE);
  assert.equal(speech.ports, undefined);
  assert.deepEqual(speech.volumes.map(v => [v.type, v.target]), [["volume", "/home/ubuntu/.cache/huggingface/hub"]]);
  assert.deepEqual(Object.keys(speech.networks), ["velvet-speech"]);
  for (const [name, service] of Object.entries(base)) {
    const expected = Object.keys(service.networks);
    if (name === "velvet-server") expected.push("velvet-speech");
    assert.deepEqual(Object.keys(services[name].networks).sort(), expected.sort());
  }
});

test("Speaches preflight refuses missing or floating images before setup", t => {
  const dir = mkdtempSync(join(tmpdir(), "speaches-preflight-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  copyFileSync(join(cwd, "preflight.sh"), join(dir, "preflight.sh"));
  writeFileSync(join(dir, ".env"), "COMPOSE_FILE=compose.yaml:compose.speaches.yaml\n");
  for (const image of ["", "example.invalid/speaches:latest", "example.invalid/speaches@sha256:abc"]) {
    const result = spawnSync("sh", ["preflight.sh"], {
      cwd: dir, encoding: "utf8",
      env: { ...fixture, PATH: process.env.PATH, VELVET_SPEACHES_IMAGE: image },
    });
    assert.equal(result.status, 1);
    assert.match(result.stderr, /Pin VELVET_SPEACHES_IMAGE/);
  }
});

test("preflight checks the persisted database selection and keeps the connection private", async t => {
  const dir = mkdtempSync(join(tmpdir(), "velvet-database-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const overlay = "compose.external-postgres.yaml";
  for (const file of ["preflight.sh", "compose.yaml", overlay]) {
    copyFileSync(join(cwd, file), join(dir, file));
  }
  const base = "compose.yaml:compose.override.yaml";
  const external = base + ":" + overlay;
  const dsn = "host=db.example.org port=9432 dbname=catalog user=library";
  const password = "synthetic-secret-$#@:/-123456";
  const configure = (files, connection) => {
    const settings = {
      ...fixture, COMPOSE_FILE: files, VELVET_DATABASE_DSN: connection,
      VELVET_POSTGRES_PASSWORD: password, VELVET_MEDIA_PATH: cwd, VELVET_DATA_PATH: join(dir, "data"),
      VELVET_ADMIN_USERNAME: "admin", VELVET_ADMIN_PASSWORD: "synthetic-password",
      VELVET_PUBLIC_URL: "https://example.org", VELVET_WEB_SESSION_SECRET: "a".repeat(64),
      VELVET_WEB_ENCRYPTION_KEY: "b".repeat(44), VELVET_DEVICE_TOKEN_SECRET: "c".repeat(32),
      VELVET_METADATA_CREDENTIAL_KEY: "d".repeat(44), VELVET_BOOTSTRAP_DEVICE_TOKEN: "e".repeat(32),
    };
    writeFileSync(join(dir, ".env"), Object.entries(settings).map(([k, v]) => k + "='" + v + "'").join("\n"));
  };
  const check = (files, connection, shell = {}, args = []) => {
    configure(files, connection);
    const result = spawnSync("sh", [join(dir, "preflight.sh"), ...args], {
      cwd, encoding: "utf8", env: { HOME: process.env.HOME, PATH: process.env.PATH, ...shell },
    });
    const output = result.stdout + result.stderr;
    assert.ok(!output.includes(password) && !output.includes(dsn));
    return result;
  };
  writeFileSync(join(dir, "compose.override.yaml"), "services:\n  velvet-web:\n    restart: always\n");
  for (const [files, connection, message] of [[base, "", "bundled"], [external, dsn, "external"]]) {
    const result = check(files, connection);
    assert.equal(result.status, 0, result.stderr);
    assert.ok(result.stdout.includes(message + " PostgreSQL"));
  }
  assert.equal(check(external, "").status, 1);
  assert.equal(check(base, dsn).status, 1);
  assert.equal(check(external, dsn, { COMPOSE_FILE: base }).status, 1);
  assert.equal(check(external, dsn, { VELVET_DATABASE_DSN: "host=other.example.org" }).status, 1);
  const tls = ["--check-postgres-tls"];
  assert.match(check(base, "", {}, tls).stderr, /requires external PostgreSQL/);
  for (const mode of ["disable", "prefer", "require", "verify-ca"]) {
    const connection = dsn + " sslmode=" + mode;
    const normal = check(external, connection);
    assert.equal(normal.status, 0);
    assert.match(normal.stderr, /lacks full server verification/);
    const strict = check(external, connection, {}, tls);
    assert.equal(strict.status, 1);
    assert.match(strict.stderr, /requires sslmode=verify-full/);
  }
  const caField = " sslrootcert=/data/postgres-ca.crt";
  assert.match(check(external, dsn + caField, {}, tls).stderr, /public CA certificate/);
  assert.match(check(external, dsn + " host=other.example.org", {}, tls).stderr, /single-host/);
  assert.match(check(external, dsn + " port=443", {}, tls).stderr, /single-host/);
  await t.test("TLS checks require a trusted matching certificate and stop before login", async t => {
    const ca = join(dir, "data", "postgres-ca.crt");
    const key = join(dir, "test.key");
    execFileSync("openssl", ["req", "-new", "-x509", "-nodes", "-newkey", "rsa:2048", "-days", "1",
      "-subj", "/CN=localhost", "-addext", "subjectAltName=DNS:localhost", "-keyout", key, "-out", ca],
    { stdio: "ignore" });
    const secureContext = createSecureContext({ key: readFileSync(key), cert: readFileSync(ca) });
    let accept = false;
    let logins = 0;
    const listener = createServer(socket => {
      socket.once("readable", () => {
        assert.equal(socket.read(8).toString("hex"), "0000000804d2162f");
        if (!accept) return socket.end("N");
        socket.write("S");
        const peer = new TLSSocket(socket, { isServer: true, secureContext });
        peer.on("error", () => {}); // Expected when the certificate is rejected.
        peer.on("data", () => logins++);
      });
    });
    await new Promise(resolve => listener.listen(0, "127.0.0.1", resolve));
    t.after(() => listener.close());
    const probe = (host, suffix = caField) => {
      configure(external, "host=" + host + " port=" + listener.address().port + " user=velvet dbname=velvet" + suffix);
      return promisify(execFile)("sh", [join(dir, "preflight.sh"), ...tls], {
        cwd, env: { HOME: process.env.HOME, PATH: process.env.PATH }, timeout: 15000,
      });
    };
    await assert.rejects(probe("localhost"), /declined TLS/);
    accept = true;
    await assert.rejects(probe("127.0.0.1"), /certificate verification failed/);
    await assert.rejects(probe("localhost", ""), /certificate verification failed/);
    const { stdout, stderr } = await probe("localhost", caField + " sslmode=verify-full");
    assert.match(stdout, /certificate and host verified/);
    assert.ok(!(stdout + stderr).includes(password));
    assert.equal(logins, 0);
  });
  writeFileSync(join(dir, "compose.override.yaml"), "services:\n  postgres:\n    image: example.invalid/postgres\n");
  assert.match(check("compose.yaml:" + overlay + ":compose.override.yaml", dsn).stderr, /still includes postgres/);
});
