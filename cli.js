#!/usr/bin/env node
"use strict";

// cli.js — npm shim. The user runs `apteva` (or `npx apteva`); npm
// resolves it to this file via package.json's "bin" field, and we
// hand off to the Go binary.
//
// Path resolution order:
//
//   1. ~/.apteva/bin/apteva — the load-bearing symlink chain that
//      `apteva update` flips. Preferred so `apteva update` followed
//      by re-running `apteva` actually picks up the new version
//      (vs running the stale __dirname copy from npm's install).
//
//   2. A verified, complete fallback set in the package's .native/ directory.
//      Never mix an incomplete installation with another version.
//
// APTEVA_SERVER_BIN / APTEVA_CORE_BIN propagate to the Go process
// so its findServerBinary / findCoreBinary helpers prefer the
// symlinked siblings rather than re-resolving against $PATH.

const os = require("os");
const path = require("path");
const fs = require("fs");
const { spawnSync } = require("child_process");

const home = process.env.APTEVA_HOME || path.join(os.homedir(), ".apteva");
const required = ["apteva", "apteva-server", "apteva-core", "apteva-mcp-runner"];
const dir = [path.join(home, "bin"), path.join(__dirname, ".native")].find(root =>
  required.every(name => {
    try {
      const file = path.join(root, name);
      fs.accessSync(file, fs.constants.X_OK);
      const stat = fs.statSync(file);
      return stat.isFile() && stat.size > 0;
    } catch { return false; }
  })
);
if (!dir) {
  console.error("apteva: incomplete installation. Reinstall the apteva package to repair it.");
  process.exit(1);
}
const aptevaBin = path.join(dir, "apteva");
const serverBin = path.join(dir, "apteva-server");
const coreBin = path.join(dir, "apteva-core");

const result = spawnSync(aptevaBin, process.argv.slice(2), {
  stdio: "inherit",
  env: {
    ...process.env,
    APTEVA_SERVER_BIN: serverBin || "",
    APTEVA_CORE_BIN: coreBin || "",
  },
});

if (result.error) {
  console.error(`apteva: ${result.error.message}`);
  process.exit(1);
}

process.exit(result.status || 0);
