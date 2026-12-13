"use strict";

// Run only in release packaging, using this run's four native archives.
// Never fetch the latest tag: an older npm package must stay reproducible.
const fs = require("node:fs");
const path = require("node:path");
const os = require("node:os");
const { execFileSync } = require("node:child_process");
const { binaries, platforms, fingerprint, checkManifest } = require("../install.js");

function buildManifest(version, archives) {
  const manifest = { version, artifacts: {} };
  for (const platform of platforms) {
    const file = path.resolve(archives, "apteva-" + version + "-" + platform + ".tar.gz");
    const work = fs.mkdtempSync(path.join(os.tmpdir(), "apteva-package-"));
    try {
      const artifact = { ...fingerprint(file), files: {} };
      execFileSync("tar", ["-xzf", file, "-C", work, ...binaries]);
      for (const name of binaries) {
        const binary = path.join(work, name);
        artifact.files[name] = fingerprint(binary);
        fs.accessSync(binary, fs.constants.X_OK);
      }
      manifest.artifacts[platform] = artifact;
    } finally {
      fs.rmSync(work, { recursive: true, force: true });
    }
  }
  checkManifest(manifest, version);
  return manifest;
}

if (require.main === module) {
  const manifest = buildManifest(require("../package.json").version, process.argv[2]);
  fs.writeFileSync(path.join(__dirname, "../release-manifest.json"), JSON.stringify(manifest, null, 2) + "\n");
}

module.exports = { buildManifest };
