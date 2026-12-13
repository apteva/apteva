#!/usr/bin/env node
"use strict";

// The npm package carries hashes for this exact release. Never consult the
// moving latest-version manifest when installing a pinned version.
const fs = require("node:fs");
const path = require("node:path");
const os = require("node:os");
const https = require("node:https");
const crypto = require("node:crypto");
const { execFileSync } = require("node:child_process");
const { pipeline } = require("node:stream/promises");

const binaries = ["apteva", "apteva-server", "apteva-core", "apteva-mcp-runner", "apteva-host"];
const platforms = ["darwin-arm64", "darwin-amd64", "linux-arm64", "linux-amd64"];
const reserve = 256 * 1024 * 1024;

function fingerprint(file) {
  const stat = fs.lstatSync(file);
  if (!stat.isFile() || !stat.size) throw new Error("Missing or invalid file: " + file);
  const hash = crypto.createHash("sha256");
  const buffer = Buffer.allocUnsafe(256 * 1024);
  const fd = fs.openSync(file, "r");
  try {
    let n;
    while ((n = fs.readSync(fd, buffer, 0, buffer.length, null))) hash.update(buffer.subarray(0, n));
  } finally {
    fs.closeSync(fd);
  }
  return { bytes: stat.size, sha256: hash.digest("hex") };
}

function checkManifest(manifest, version) {
  if (manifest.version !== version || !/^\d+\.\d+\.\d+(?:-[a-zA-Z0-9.-]+)?$/.test(version)) {
    throw new Error("Release manifest does not match package version " + version);
  }
  for (const platform of platforms) {
    const artifact = manifest.artifacts?.[platform];
    for (const item of [artifact, ...binaries.map(name => artifact?.files?.[name])]) {
      if (!Number.isSafeInteger(item?.bytes) || item.bytes <= 0 || !/^[a-f0-9]{64}$/.test(item.sha256)) {
        throw new Error("Incomplete release manifest for " + platform);
      }
    }
  }
}

function matches(file, expected, executable = false) {
  const stat = fs.lstatSync(file, { throwIfNoEntry: false });
  if (!stat?.isFile() || stat.size !== expected.bytes || (executable && !(stat.mode & 0o111))) return false;
  return fingerprint(file).sha256 === expected.sha256;
}

function complete(dir, artifact) {
  return fs.lstatSync(dir, { throwIfNoEntry: false })?.isDirectory() &&
    binaries.every(name => matches(path.join(dir, name), artifact.files[name], true));
}

function available(dir) {
  if (fs.statfsSync) {
    const stat = fs.statfsSync(dir);
    return stat.bavail * stat.bsize;
  }
  // Node 18 before 18.15 has no statfsSync.
  const row = execFileSync("df", ["-Pk", dir], { encoding: "utf8" }).trim().split("\n").pop();
  return Number(row.split(/\s+/)[3]) * 1024;
}

function checkSpace(dir, bytes, free) {
  const space = free(dir);
  if (!Number.isFinite(space) || space < bytes + reserve) {
    throw new Error("Insufficient disk space in " + dir + ". Need " +
      Math.ceil((bytes + reserve) / 1048576) + " MiB including the 256 MiB reserve. Free space and retry.");
  }
}

function response(url, redirects = 0) {
  return new Promise((resolve, reject) => {
    if (redirects > 5 || url.protocol !== "https:") return reject(new Error("Invalid release redirect"));
    const request = https.get(url, { headers: { "User-Agent": "apteva-npm" } }, res => {
      if (res.statusCode === 200) return resolve(res);
      res.resume();
      if (res.statusCode >= 300 && res.statusCode < 400 && res.headers.location) {
        try { resolve(response(new URL(res.headers.location, url), redirects + 1)); }
        catch (err) { reject(err); }
      } else {
        reject(new Error("Release download returned HTTP " + res.statusCode));
      }
    });
    request.setTimeout(60000, () => request.destroy(new Error("Release download timed out")));
    request.on("error", reject);
  });
}

async function download(url, dest, expected) {
  const stream = await response(new URL(url));
  let received = 0;
  await pipeline(stream, async function* (source) {
    for await (const chunk of source) {
      received += chunk.length;
      if (received > expected) throw new Error("Release exceeds expected archive size");
      yield chunk;
    }
  }, fs.createWriteStream(dest, { flags: "wx" }));
}

async function archiveFor(home, version, platform, artifact, fetch, free) {
  const releases = path.join(home, "releases");
  fs.mkdirSync(releases, { recursive: true });
  const name = "apteva-" + version + "-" + platform + ".tar.gz";
  const archive = path.join(releases, name);
  if (matches(archive, artifact)) return archive;
  checkSpace(releases, artifact.bytes, free);
  const work = fs.mkdtempSync(path.join(releases, ".download-"));
  try {
    const file = path.join(work, name);
    await fetch("https://github.com/apteva/apteva/releases/download/v" + version + "/" + name, file, artifact.bytes);
    if (!matches(file, artifact)) throw new Error("Release archive size or SHA-256 checksum mismatch");
    fs.renameSync(file, archive);
    return archive;
  } finally {
    fs.rmSync(work, { recursive: true, force: true });
  }
}

// Publish only a complete directory. If another install has already repaired
// the cache, use it. Roll back a displaced incomplete directory on failure.
function publish(stage, target, artifact) {
  if (!complete(stage, artifact)) throw new Error("Missing, non-executable or corrupt release binary");
  if (complete(target, artifact)) return;
  const previous = stage + ".previous";
  const replace = fs.lstatSync(target, { throwIfNoEntry: false });
  if (replace) fs.renameSync(target, previous);
  try {
    fs.renameSync(stage, target);
  } catch (err) {
    if (replace && !fs.lstatSync(target, { throwIfNoEntry: false })) fs.renameSync(previous, target);
    throw err;
  }
  if (replace) fs.rmSync(previous, { recursive: true, force: true });
}

function stageDirectory(parent, target, artifact, populate) {
  const stage = fs.mkdtempSync(path.join(parent, ".install-"));
  try {
    populate(stage);
    fs.chmodSync(stage, 0o755);
    publish(stage, target, artifact);
  } finally {
    fs.rmSync(stage, { recursive: true, force: true });
  }
}

// Shims always follow current. Only the last rename changes the active version.
function activate(home, version) {
  const bin = path.join(home, "bin");
  fs.mkdirSync(bin, { recursive: true });
  const work = fs.mkdtempSync(path.join(bin, ".links-"));
  try {
    for (const name of [...binaries, "current"]) {
      const target = name === "current" ? "../versions/" + version : "current/" + name;
      const link = path.join(bin, name);
      if (fs.lstatSync(link, { throwIfNoEntry: false })?.isSymbolicLink() && fs.readlinkSync(link) === target) continue;
      const temp = path.join(work, name);
      fs.symlinkSync(target, temp);
      fs.renameSync(temp, link);
    }
  } finally {
    fs.rmSync(work, { recursive: true, force: true });
  }
}

async function install({ home, dir, platform, version, manifest, fetch = download, free = available }) {
  if (!platforms.includes(platform)) throw new Error("Unsupported platform " + platform);
  checkManifest(manifest, version);
  const artifact = manifest.artifacts[platform];
  const expanded = binaries.reduce((n, name) => n + artifact.files[name].bytes, 0);
  const versions = path.join(home, "versions");
  const target = path.join(versions, version);
  const fallback = path.join(dir, ".native");
  fs.mkdirSync(versions, { recursive: true });
  if (!complete(target, artifact)) {
    const archive = await archiveFor(home, version, platform, artifact, fetch, free);
    checkSpace(versions, expanded, free);
    stageDirectory(versions, target, artifact, stage => {
      execFileSync("tar", ["-xzf", archive, "-C", stage, ...binaries], { stdio: "pipe" });
    });
  }
  // Preserve the npm shim's offline fallback without exposing partial copies.
  if (!complete(fallback, artifact)) {
    checkSpace(dir, expanded, free);
    stageDirectory(dir, fallback, artifact, stage => {
      for (const name of binaries) {
        fs.copyFileSync(path.join(target, name), path.join(stage, name), fs.constants.COPYFILE_FICLONE);
      }
    });
  }
  activate(home, version);
}

async function main() {
  const version = require("./package.json").version;
  const arch = os.arch() === "x64" ? "amd64" : os.arch();
  const platform = os.platform() + "-" + arch;
  const home = path.resolve(process.env.APTEVA_HOME || path.join(os.homedir(), ".apteva"));
  await install({ home, dir: __dirname, platform, version, manifest: require("./release-manifest.json") });
  console.log("apteva: verified and installed v" + version + " for " + platform);
}

module.exports = { binaries, platforms, fingerprint, checkManifest, install };
if (require.main === module) main().catch(err => {
  console.error("apteva: installation failed: " + err.message);
  process.exitCode = 1;
});
