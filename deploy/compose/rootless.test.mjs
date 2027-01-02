import assert from "node:assert/strict";
import { execFile, execFileSync, spawnSync } from "node:child_process";
import { chmodSync, copyFileSync, existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, statSync, symlinkSync, writeFileSync } from "node:fs";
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
  const extra = typeof overlays.at(-1) === "object" ? overlays.pop() : {};
  const files = ["compose.yaml", ...overlays].flatMap(file => ["-f", file]);
  return JSON.parse(execFileSync("docker", [
    "compose", "--env-file", "/dev/null", ...files, "config", "--format", "json",
  ], { cwd, env: { HOME: process.env.HOME, PATH: process.env.PATH, ...fixture, ...extra } })).services;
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
  for (const folder of ["postgres", "valkey", "web"]) mkdirSync(join(dir, "data", folder), { recursive: true });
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

// A stack directory with valid settings, and preflight run in it. Needs the Compose CLI, no daemon.
function stack(t, external = false) {
  const dir = mkdtempSync(join(tmpdir(), "velvet-data-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const overlay = "compose.external-postgres.yaml";
  for (const file of ["preflight.sh", "compose.yaml", overlay]) copyFileSync(join(cwd, file), join(dir, file));
  const write = (changes = {}) => writeFileSync(join(dir, ".env"), Object.entries({
    COMPOSE_FILE: external ? "compose.yaml:" + overlay : "compose.yaml",
    VELVET_DATABASE_DSN: external ? "host=db.example.org user=velvet dbname=velvet sslmode=verify-full" : "",
    VELVET_MEDIA_PATH: cwd, VELVET_DATA_PATH: join(dir, "disk", "data"),
    VELVET_ADMIN_USERNAME: "admin", VELVET_ADMIN_PASSWORD: "synthetic-password", VELVET_PUBLIC_URL: "https://example.org",
    VELVET_POSTGRES_PASSWORD: "p".repeat(32), VELVET_WEB_SESSION_SECRET: "a".repeat(64), VELVET_WEB_ENCRYPTION_KEY: "b".repeat(44),
    VELVET_DEVICE_TOKEN_SECRET: "c".repeat(32), VELVET_METADATA_CREDENTIAL_KEY: "d".repeat(44), VELVET_BOOTSTRAP_DEVICE_TOKEN: "e".repeat(32),
    ...changes,
  }).map(([name, value]) => name + "='" + value + "'").join("\n"));
  write();
  const data = join(dir, "disk", "data");
  return {
    dir, data, write,
    make: (...folders) => folders.forEach(folder => mkdirSync(join(data, folder), { recursive: true })),
    tree: () => readdirSync(dir, { recursive: true }).sort(),
    preflight: (...args) => spawnSync("sh", ["preflight.sh", ...args], {
      cwd: dir, encoding: "utf8", env: { HOME: process.env.HOME, PATH: process.env.PATH },
    }),
  };
}

const bundledFolders = ["backups", "exports", "extensions", "generated", "instance", "postgres", "valkey", "velvet", "web"];

test("without data preflight stops and creates nothing", t => {
  for (const external of [false, true]) {
    const s = stack(t, external);
    const refused = () => {
      const before = s.tree();
      const result = s.preflight();
      assert.equal(result.status, 1, result.stdout);
      assert.match(result.stderr, /no Velvet data in .*Nothing was created/);
      assert.match(result.stderr, /disk may not be mounted, or the path may be wrong/);
      assert.match(result.stderr, /Only for a new installation, run \.\/preflight\.sh --new-install/);
      assert.deepEqual(s.tree(), before);
    };
    refused(); // The path is missing, as when it is mistyped.
    mkdirSync(s.data, { recursive: true });
    refused(); // An empty mount point.
    writeFileSync(join(s.data, "postgres-ca.crt"), "synthetic");
    mkdirSync(join(s.data, "lost+found"));
    refused(); // Somebody else's files.
  }
});

test("a new installation gets every folder Compose mounts, once", t => {
  for (const [external, folders] of [[false, bundledFolders], [true, bundledFolders.filter(name => name !== "postgres")]]) {
    const s = stack(t, external);
    const first = s.preflight("--new-install");
    assert.equal(first.status, 0, first.stderr);
    assert.match(first.stdout, /Created the folders for a new installation/);
    assert.deepEqual(readdirSync(s.data).sort(), folders);
    const before = s.tree();
    const again = s.preflight("--new-install");
    assert.equal(again.status, 1);
    assert.match(again.stderr, /not a new installation.*Nothing was changed/);
    assert.deepEqual(s.tree(), before);
    const later = s.preflight();
    assert.equal(later.status, 0, later.stderr);
    assert.deepEqual(s.tree(), before);
  }
});

test("a new installation accepts a prepared folder with a certificate", t => {
  const s = stack(t, true);
  mkdirSync(s.data, { recursive: true });
  writeFileSync(join(s.data, "postgres-ca.crt"), "synthetic");
  const result = s.preflight("--new-install");
  assert.equal(result.status, 0, result.stderr);
  assert.equal(readFileSync(join(s.data, "postgres-ca.crt"), "utf8"), "synthetic");
});

test("existing installations pass without the option, older ones and an emptied database folder included", t => {
  for (const [external, folders] of [
    [false, bundledFolders],
    [false, ["postgres", "valkey", "web"]],
    [false, ["postgres", "valkey", "web", "generated", "backups"]],
    [true, ["valkey", "web", "generated"]],
    [true, bundledFolders], // Moved to an external database; the old folder is still there.
  ]) {
    const s = stack(t, external);
    s.make(...folders);
    const before = s.tree();
    const result = s.preflight();
    assert.equal(result.status, 0, result.stderr);
    assert.deepEqual(s.tree(), before);
  }
});

test("a database folder only its own user can read counts as there", t => {
  const s = stack(t);
  s.make(...bundledFolders);
  const postgres = join(s.data, "postgres");
  chmodSync(postgres, 0);
  t.after(() => existsSync(postgres) && chmodSync(postgres, 0o700));
  const result = s.preflight();
  chmodSync(postgres, 0o700); // Before stack() removes the folder.
  assert.equal(result.status, 0, result.stderr);
});

test("an empty database folder beside others gets a note, not a refusal", t => {
  const note = /NOTE: PostgreSQL will start with an empty database\. If your library should be there, check its disk\./;
  const s = stack(t);
  s.make(...bundledFolders); // Also the state in the middle of a move to a new database.
  const postgres = join(s.data, "postgres");
  const before = s.tree();
  const empty = s.preflight();
  assert.equal(empty.status, 0, empty.stderr);
  assert.match(empty.stderr, note);
  assert.deepEqual(s.tree(), before);
  // Nobody can tell whether a folder they may not read, or not enter, is empty.
  if (process.getuid() !== 0) for (const mode of [0, 0o100, 0o400]) {
    chmodSync(postgres, mode);
    const closed = s.preflight();
    chmodSync(postgres, 0o700); // Before stack() removes the folder.
    assert.equal(closed.status, 0, closed.stderr);
    assert.doesNotMatch(closed.stderr, note);
  }
  writeFileSync(join(postgres, "PG_VERSION"), "17\n");
  assert.doesNotMatch(s.preflight().stderr, note);
  // An external database does not use the folder.
  const external = stack(t, true);
  external.make(...bundledFolders);
  const other = external.preflight();
  assert.equal(other.status, 0, other.stderr);
  assert.doesNotMatch(other.stderr, note);
});

test("a data path through a link to a missing disk names the disk", t => {
  const s = stack(t);
  symlinkSync(join(s.dir, "unmounted"), join(s.dir, "link"));
  for (const path of [join(s.dir, "link"), join(s.dir, "link", "velvet", "data")]) {
    s.write({ VELVET_DATA_PATH: path });
    const before = s.tree();
    for (const args of [[], ["--new-install"]]) {
      const result = s.preflight(...args);
      assert.equal(result.status, 1, result.stdout);
      assert.match(result.stderr, /link is a link to a folder that is not there\. Nothing was created/);
      assert.match(result.stderr, /disk may not be mounted/);
      assert.deepEqual(s.tree(), before);
    }
  }
});

test("a new installation is open to Velvet's user whatever the umask", t => {
  for (const umask of ["027", "077"]) {
    const s = stack(t);
    const result = spawnSync("sh", ["-c", "umask " + umask + "; exec sh preflight.sh --new-install"], {
      cwd: s.dir, encoding: "utf8", env: { HOME: process.env.HOME, PATH: process.env.PATH },
    });
    assert.equal(result.status, 0, result.stderr);
    for (const folder of ["", ...bundledFolders]) assert.equal(statSync(join(s.data, folder)).mode & 0o777, 0o755, folder);
  }
});

test("the settings alone can be checked without data, and nothing is created", t => {
  const s = stack(t);
  const before = s.tree();
  const result = s.preflight("--settings-only");
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stderr, /not the data folders/);
  assert.equal(s.preflight("--settings-only", "--new-install").status, 1);
  assert.doesNotMatch(s.preflight("--help").stderr, /settings-only/); // For run-smoke.sh, not for people.
  assert.deepEqual(s.tree(), before);
  s.write({ VELVET_POSTGRES_PASSWORD: "short" });
  assert.equal(s.preflight("--settings-only").status, 1);
  assert.match(readFileSync(join(cwd, "run-smoke.sh"), "utf8"), /preflight\.sh" --settings-only\n/);
});

test("rootless follows the same rules and needs its own user's folder", t => {
  const s = stack(t);
  s.write({ COMPOSE_FILE: "compose.yaml:compose.rootless.yaml" });
  const bin = join(s.dir, "bin");
  mkdirSync(bin);
  // No rootless daemon here, and GNU stat only on Linux: both answer from files.
  writeFileSync(join(bin, "docker"), "#!/bin/sh\ncase \"$1\" in info) echo name=rootless;; *) echo velvet-server;; esac\n", { mode: 0o700 });
  writeFileSync(join(bin, "stat"), "#!/bin/sh\necho \"${OWNER:-$(id -u)}\"\n", { mode: 0o700 });
  const run = (args = [], owner = "") => spawnSync("sh", ["-c", "umask 077; exec sh preflight.sh \"$@\"", "sh", ...args], {
    cwd: s.dir, encoding: "utf8", env: { HOME: process.env.HOME, PATH: bin + ":" + process.env.PATH, OWNER: owner },
  });
  if (process.getuid() === 0) return t.skip("rootless preflight refuses root");
  assert.match(run().stderr, /no Velvet data/);
  assert.equal(existsSync(s.data), false);
  const result = run(["--new-install"]);
  assert.equal(result.status, 0, result.stderr);
  assert.deepEqual(readdirSync(s.data).sort(), bundledFolders);
  assert.equal(statSync(s.data).mode & 0o777, 0o700); // The user's own umask decides.
  assert.equal(run().status, 0);
  assert.match(run([], "12345").stderr, /must belong to the rootless daemon user/);
});

test("a missing mounted folder beside others stops and is not created", t => {
  for (const [external, folder, advice] of [
    [false, "postgres", /holds your library.*only if you want to start with an empty database/],
    [false, "web", /create the missing folder yourself/],
    [false, "valkey", /create the missing folder yourself/],
    [true, "web", /create the missing folder yourself/],
  ]) {
    const s = stack(t, external);
    s.make(...bundledFolders.filter(name => name !== folder && !(external && name === "postgres")));
    const before = s.tree();
    for (const args of [[], ["--check-postgres-tls"]]) {
      const result = s.preflight(...args);
      assert.equal(result.status, 1, result.stdout);
      assert.match(result.stderr, new RegExp("these are missing: " + folder + "\\."));
      assert.match(result.stderr, advice);
      assert.deepEqual(s.tree(), before);
    }
    assert.equal(s.preflight("--new-install").status, 1);
    assert.deepEqual(s.tree(), before);
  }
});

test("a failed check or folder leaves nothing behind for a new installation", t => {
  const s = stack(t);
  const before = s.tree();
  for (const [changes, expected] of [
    [{ VELVET_POSTGRES_PASSWORD: "short" }, /too short/],
    [{ VELVET_PUBLIC_URL: "" }, /VELVET_PUBLIC_URL is required/],
    [{ VELVET_DATA_PATH: join(cwd, "not-created") }, /must not be inside media/],
    [{ VELVET_DATA_PATH: s.dir + "/disk/../data" }, /without \. or \.\./],
    [{ VELVET_DATA_PATH: join(s.dir, ".env", "data") }, /is not a folder/],
  ]) {
    s.write(changes);
    const result = s.preflight("--new-install");
    assert.equal(result.status, 1, result.stdout);
    assert.match(result.stderr, expected);
    assert.deepEqual(s.tree(), before);
  }
  assert.equal(existsSync(join(cwd, "not-created")), false);
  s.write();
  assert.equal(s.preflight("--new-instal").status, 1);
  assert.deepEqual(s.tree(), before);
  // The last folder cannot be made: a link that leads nowhere has its name.
  mkdirSync(s.data, { recursive: true });
  symlinkSync(join(s.dir, "nowhere"), join(s.data, "velvet"));
  const blocked = s.tree();
  const result = s.preflight("--new-install");
  assert.equal(result.status, 1);
  assert.match(result.stderr, /Could not create the Velvet folders/);
  assert.deepEqual(s.tree(), blocked);
});

test("a data path through a link is compared with the media by its real place", t => {
  const s = stack(t);
  mkdirSync(join(s.dir, "media"));
  symlinkSync(join(s.dir, "media"), join(s.dir, "link"));
  s.write({ VELVET_MEDIA_PATH: join(s.dir, "media"), VELVET_DATA_PATH: join(s.dir, "link", "new", "data") });
  const result = s.preflight("--new-install");
  assert.equal(result.status, 1);
  assert.match(result.stderr, /must not be inside media/);
  assert.deepEqual(readdirSync(join(s.dir, "media")), []);
});

test("Compose creates no data folder, with any overlay", () => {
  for (const overlays of [[], ["compose.rootless.yaml"], ["compose.external-postgres.yaml"], ["compose.loopback.yaml"], ["compose.lan.yaml"], ["compose.proxy.yaml"], ["compose.speaches.yaml"]]) {
    const extra = overlays[0] === "compose.external-postgres.yaml" ? { VELVET_DATABASE_DSN: "host=db.example.org" } : {};
    const services = config(...overlays, extra);
    const mounts = Object.values(services).flatMap(service => service.volumes ?? []).filter(mount => mount.source?.startsWith("/synthetic/data"));
    assert.equal(mounts.length, extra.VELVET_DATABASE_DSN ? 5 : 6);
    for (const mount of mounts) assert.equal(mount.bind?.create_host_path, false, mount.source);
  }
});

test("no service with data starts on an empty mount point", () => {
  for (const overlays of [[], ["compose.rootless.yaml"], ["compose.external-postgres.yaml", { VELVET_DATABASE_DSN: "host=db.example.org" }]]) {
    const services = config(...overlays);
    const withData = Object.entries(services).filter(([, service]) => service.volumes?.some(mount => mount.source?.startsWith("/synthetic/data")));
    assert.deepEqual(withData.map(([name]) => name).sort(),
      ["data-init", ...(services.postgres ? ["postgres"] : []), "valkey", "velvet-server", "velvet-web"]);
    for (const [name, service] of withData) {
      // data-init checks the folders itself. Every other service mounts one that an empty mount point lacks.
      if (name === "data-init") continue;
      assert.ok(service.volumes.some(mount => /^\/synthetic\/data\/(postgres|valkey|web)$/.test(mount.source ?? "") && mount.bind.create_host_path === false), name);
    }
    // Server's guard is read-only, outside /data and its scratch space, and leaves /data writable.
    const server = services["velvet-server"].volumes;
    const guard = server.filter(mount => mount.source === "/synthetic/data/web");
    assert.deepEqual(guard.map(mount => [mount.target, mount.read_only]), [["/run/velvet-data-check", true]]);
    const data = server.filter(mount => mount.target === "/data");
    assert.equal(data.length, 1);
    assert.equal(data[0].source, "/synthetic/data");
    assert.ok(!data[0].read_only && !server.some(mount => mount.target.startsWith("/data/")));
  }
});

test("data-init stops before it changes an empty mount point", t => {
  const dir = mkdtempSync(join(tmpdir(), "velvet-init-"));
  t.after(() => { chmodSync(dir, 0o700); rmSync(dir, { recursive: true, force: true }); });
  for (const overlays of [[], ["compose.rootless.yaml"]]) {
    const script = config(...overlays)["data-init"].command[2].replaceAll("$$", () => "$");
    // Only the check itself, on a folder of the test's own: from its list of folders to its end.
    const start = script.indexOf('mounted="valkey web"');
    const end = script.indexOf("\ndone\n", start) + 6;
    assert.ok(start >= 0 && end > start && start < script.indexOf("mkdir") && !/mkdir -p \/data\/(postgres|valkey)/.test(script));
    const guard = script.slice(start, end).replaceAll("/data/", dir + "/");
    const run = bundled => spawnSync("sh", ["-ec", guard], { encoding: "utf8", env: { PATH: process.env.PATH, ...(bundled ? {} : { VELVET_BUNDLED_POSTGRES: "false" }) } });
    assert.equal(run(true).status, 1);
    assert.match(run(true).stderr, /has no postgres folder\. Run \.\/preflight\.sh/);
    assert.equal(run(false).status, 1);
    assert.deepEqual(readdirSync(dir), []);
    for (const folder of ["valkey", "web"]) mkdirSync(join(dir, folder));
    assert.equal(run(false).status, 0);
    assert.equal(run(true).status, 1);
    mkdirSync(join(dir, "postgres"));
    assert.equal(run(true).status, 0);
    for (const folder of ["valkey", "web", "postgres"]) rmSync(join(dir, folder), { recursive: true });
  }
});

test("scripts that start a disposable stack make its mounted folders first", () => {
  for (const [file, root] of [["run-smoke.sh", "$SMOKE_ROOT"], ["remote-transcode-e2e.sh", "$E2E_ROOT"]]) {
    const script = readFileSync(join(cwd, file), "utf8");
    for (const folder of ["postgres", "valkey", "web"]) {
      const made = script.indexOf('"' + root + "/data/" + folder + '"');
      assert.ok(made > 0 && made < script.indexOf("compose run --rm -T --no-deps data-init"), file + " " + folder);
    }
  }
});
