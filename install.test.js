const { test, expect, beforeEach, afterEach } = require("bun:test");
const fs = require("node:fs");
const path = require("node:path");
const os = require("node:os");
const { execFileSync } = require("node:child_process");
const { binaries, platforms, fingerprint, install } = require("./install");
const { buildManifest } = require("./scripts/npm-manifest");

const version = "1.2.3";
const platform = os.platform() + "-" + (os.arch() === "x64" ? "amd64" : os.arch());
let root, source, home, dir, target, archive, cached, options, downloads;

function pack(file, names = binaries) {
  execFileSync("tar", ["-czf", file, "-C", source, ...names],
    { env: { ...process.env, COPYFILE_DISABLE: "1" } });
}

beforeEach(() => {
  root = fs.mkdtempSync(path.join(os.tmpdir(), "apteva install-"));
  home = path.join(root, "home");
  dir = path.join(root, "package");
  source = path.join(root, "source");
  target = path.join(home, "versions", version);
  const name = "apteva-" + version + "-" + platform + ".tar.gz";
  archive = path.join(root, name);
  cached = path.join(home, "releases", name);
  for (const folder of [dir, source, path.join(home, "bin")]) fs.mkdirSync(folder, { recursive: true });
  for (const bin of binaries) {
    fs.writeFileSync(path.join(source, bin), "#!/bin/sh\necho " + bin + "\n", { mode: 0o755 });
  }
  pack(archive);
  for (const key of platforms) {
    if (key !== platform) fs.copyFileSync(archive, path.join(root, "apteva-" + version + "-" + key + ".tar.gz"));
  }
  downloads = 0;
  options = {
    home, dir, version, platform, manifest: buildManifest(version, root),
    free: () => 2 ** 30,
    fetch: async (url, dest) => {
      expect(url).toBe("https://github.com/apteva/apteva/releases/download/v" + version + "/" + name);
      downloads++;
      fs.copyFileSync(archive, dest);
    },
  };
});
afterEach(() => fs.rmSync(root, { recursive: true, force: true }));

function checkInstall() {
  for (const bin of binaries) {
    const expected = fingerprint(path.join(source, bin));
    for (const folder of [target, path.join(dir, ".native")]) {
      const file = path.join(folder, bin);
      expect(fingerprint(file)).toEqual(expected);
      fs.accessSync(file, fs.constants.X_OK);
    }
    expect(fs.realpathSync(path.join(home, "bin", bin))).toBe(fs.realpathSync(path.join(target, bin)));
  }
}

function previous() {
  const active = path.join(home, "bin", "current");
  const old = path.join(home, "versions", "0.9.9");
  fs.mkdirSync(old, { recursive: true });
  fs.writeFileSync(path.join(old, "apteva"), "old");
  fs.symlinkSync("../versions/0.9.9", active);
  return () => {
    expect(fs.readlinkSync(active)).toBe("../versions/0.9.9");
    expect(fs.readFileSync(path.join(active, "apteva"), "utf8")).toBe("old");
    for (const sub of ["releases", "versions", "bin"]) {
      const folder = path.join(home, sub);
      if (fs.existsSync(folder)) expect(fs.readdirSync(folder).filter(n => n.startsWith("."))).toEqual([]);
    }
  };
}

test("repairs a CLI-only cache and reuses a complete offline install", async () => {
  fs.mkdirSync(target, { recursive: true });
  fs.copyFileSync(path.join(source, "apteva"), path.join(target, "apteva"));
  await install(options);
  checkInstall();
  fs.unlinkSync(cached);
  await install(options);
  checkInstall();
  expect(downloads).toBe(1);
});

test("repairs corrupt, missing, non-executable and symlinked binaries from a verified archive", async () => {
  await install(options);
  const core = path.join(target, "apteva-core");
  fs.writeFileSync(core, Buffer.alloc(fs.statSync(core).size));
  fs.unlinkSync(path.join(target, "apteva-host"));
  fs.chmodSync(path.join(target, "apteva-server"), 0o644);
  const runner = path.join(target, "apteva-mcp-runner");
  fs.unlinkSync(runner);
  fs.symlinkSync(path.join(source, "apteva-mcp-runner"), runner);
  await install(options);
  expect(downloads).toBe(1);
  checkInstall();
});

test("rejects a wrong manifest or platform before fetching", async () => {
  await expect(install({ ...options, version: "2.0.0" })).rejects.toThrow("version");
  await expect(install({ ...options, platform: "win32-amd64" })).rejects.toThrow("Unsupported");
  delete options.manifest.artifacts[platform].files["apteva-host"];
  await expect(install(options)).rejects.toThrow("Incomplete");
  expect(downloads).toBe(0);
});

test("a bad cached archive is replaced, a bad download is never extracted", async () => {
  const unchanged = previous();
  fs.mkdirSync(path.dirname(cached));
  fs.writeFileSync(cached, "partial");
  await expect(install({ ...options, fetch: async (_, file) => {
    fs.writeFileSync(file, Buffer.alloc(fs.statSync(archive).size));
  }})).rejects.toThrow("checksum");
  unchanged();
  expect(fs.existsSync(target)).toBe(false);
  await install(options);
  checkInstall();
});

test("interrupted download is cleaned up and retry succeeds", async () => {
  const unchanged = previous();
  await expect(install({ ...options, fetch: async (_, dest) => {
    fs.writeFileSync(dest, "partial");
    throw new Error("interrupted");
  }})).rejects.toThrow("interrupted");
  unchanged();
  expect(fs.existsSync(cached)).toBe(false);
  await install(options);
  checkInstall();
});

test("incomplete tar and mismatched extracted file cannot activate", async () => {
  const unchanged = previous();
  const artifact = options.manifest.artifacts[platform];
  pack(archive, binaries.slice(0, -1));
  Object.assign(artifact, fingerprint(archive));
  await expect(install(options)).rejects.toThrow();
  unchanged();
  expect(fs.existsSync(target)).toBe(false);
  pack(archive);
  Object.assign(artifact, fingerprint(archive));
  artifact.files["apteva-core"].sha256 = "0".repeat(64);
  await expect(install(options)).rejects.toThrow("binary");
  unchanged();
  expect(fs.existsSync(target)).toBe(false);
});

test("rejects a low-space download before the network and rechecks before extraction and fallback", async () => {
  const unchanged = previous();
  for (const folder of [path.dirname(cached), path.dirname(target), dir]) {
    const free = where => where === folder ? 256 * 1024 * 1024 : 2 ** 30;
    await expect(install({ ...options, free })).rejects.toThrow("Insufficient disk space");
    unchanged();
    if (folder === path.dirname(cached)) expect(downloads).toBe(0);
    if (folder !== dir) expect(fs.existsSync(target)).toBe(false);
  }
  await install(options);
  checkInstall();
  expect(downloads).toBe(1);
});

test("wrapper falls back to one complete binary set when the active set breaks", async () => {
  await install(options);
  fs.copyFileSync("cli.js", path.join(dir, "cli.js"));
  fs.writeFileSync(path.join(target, "apteva"), "#!/bin/sh\necho wrong\n");
  fs.unlinkSync(path.join(target, "apteva-core"));
  const out = execFileSync(process.execPath, [path.join(dir, "cli.js")], {
    env: { ...process.env, APTEVA_HOME: home }, encoding: "utf8",
  });
  expect(out.trim()).toBe("apteva");
});

test("streams a redirected HTTPS download and refuses a downgrade or oversized response", async () => {
  const https = require("node:https");
  const { Readable } = require("node:stream");
  const { EventEmitter } = require("node:events");
  const original = https.get;
  let mode = "downgrade";
  try {
    https.get = (url, _, receive) => {
      const req = new EventEmitter();
      req.setTimeout = () => req;
      const redirect = url.host === "github.com";
      const file = fs.readFileSync(archive);
      const body = redirect ? [] : [file.subarray(0, 5), file.subarray(5)];
      if (!redirect && mode === "oversized") body.push(Buffer.from("!"));
      const res = Readable.from(body);
      res.statusCode = redirect ? 302 : 200;
      res.headers = { location: (mode === "downgrade" ? "http" : "https") + "://assets.example.test/bin" };
      queueMicrotask(() => receive(res));
      return req;
    };
    const download = { ...options, fetch: undefined };
    await expect(install(download)).rejects.toThrow("redirect");
    mode = "oversized";
    await expect(install(download)).rejects.toThrow("exceeds");
    expect(fs.existsSync(cached)).toBe(false);
    mode = "valid";
    await install(download);
    checkInstall();
  } finally { https.get = original; }
});

test("a failed final rename leaves the previous version active", async () => {
  const unchanged = previous();
  const rename = fs.renameSync;
  try {
    fs.renameSync = (src, dest) => {
      if (dest === path.join(home, "bin", "current")) throw new Error("activation failure");
      return rename(src, dest);
    };
    await expect(install(options)).rejects.toThrow("activation failure");
    unchanged();
  } finally { fs.renameSync = rename; }
  await install(options);
  expect(downloads).toBe(1);
  checkInstall();
});
