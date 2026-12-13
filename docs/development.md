# CLI development

This repository is the CLI and release entry point for Apteva. The server, agent runtime, dashboard, apps, and integrations live in separate repositories; links are in the [main README](../README.md).

## Repository layout

```text
main.go                  Small executable entry point
internal/cli/            CLI implementation and Go tests
cli.js                   npm command wrapper
install.js               Native release installer
package.json             npm package and CLI version source
version.json             Public platform update manifest
deploy/                  Docker build definitions
docs/                    Development, deployment, and app testing
scripts/                 Version maintenance
.github/workflows/       CLI checks and platform releases
```

The root entry point preserves `go build .`, `go run .`, and source installation of `github.com/apteva/apteva`. It passes `main.Version` to the internal CLI, so existing release flags such as `-X main.Version=0.80.0` still work.

## Build and test

Use the Go version required by `go.mod` or a newer compatible version. Run these commands from this repository:

```bash
go build -o apteva .
go test ./...
./apteva --help
```

Tests live alongside the implementation under `internal/cli/`. Use `go test ./...` to include them; `go test .` only selects the root entry point.

To test version injection:

```bash
go build -ldflags "-X main.Version=0.80.0" -o apteva .
./apteva version
```

A CLI-only source build needs companion `apteva-server` and `apteva-core` binaries to start a local workspace. Put them beside the CLI or set `APTEVA_SERVER_BIN` and `APTEVA_CORE_BIN`. The npm installer downloads the release binaries together.

To connect to an existing server:

```bash
./apteva --no-spawn --server localhost:5280
```

The opt-in startup test runs the terminal onboarding code with a temporary home, a real Server and Core, and a local provider fixture. It checks first-account registration, project-scoped connections, model selection, agent startup, and the terminal reply channel. It requires no provider account or model calls.

```sh
APTEVA_SERVER_BIN=/absolute/path/to/apteva-server \
APTEVA_CORE_BIN=/absolute/path/to/apteva-core \
RUN_STARTUP_TEST=1 go test -count=1 -run '^TestStartupFlow$' ./internal/cli
```

Normal unit tests do not require a running platform. See [app scenarios](testing-scenarios.md) and [multi-agent topology](test-topology.md) for the CLI's app test runner.

## Releases and compatibility

The release workflow checks out the companion repositories as siblings, builds the dashboard and integration assets before embedding them in the server, and packages the native binaries. Build commands still target the root CLI package.

The release job runs `node scripts/npm-manifest.js artifacts` against all four native archives. It includes the resulting `release-manifest.json` in the npm package. Packaging fails if any archive or required binary is missing, or the manifest version differs from the package version. Never generate this file from a moving latest release.

The installer verifies archive and executable sizes and SHA-256 hashes against the bundled manifest. It keeps at least 256 MiB of headroom in its space estimates, verifies staged binaries, then activates the version by renaming the `bin/current` symlink. A valid cached archive can repair an interrupted install offline. The npm wrapper uses one complete set from the shared installation or its private `.native` directory.

Run `bun test ./install.test.js` for installer regression tests and `bash scripts/test-npm-install.sh` for an offline npm lifecycle test. Both use temporary homes and small fixture archives.

Keep `version.json` at the repository root. Installed CLIs and servers fetch `https://raw.githubusercontent.com/apteva/apteva/main/version.json`; moving it would break update discovery for existing installations. Preserve release archive and binary names as well.

Docker builds use `deploy/Dockerfile.server`; the [deployment guide](deployment.md) describes its sibling checkout context.

## Freeze platform release sources

Before tagging a platform release, record the tested sibling repository commits in a `SOURCE_COMMITS` file (`repository-name full-commit-sha` per line). Refresh both archive and Docker checkout pins from that manifest:

```sh
python3 scripts/pin-release-sources.py --sources /path/to/SOURCE_COMMITS
python3 scripts/pin-release-sources.py --sources /path/to/SOURCE_COMMITS --check
```

Commit the updated workflow together with the package version before pushing the release tag. The check fails if either build matrix or the dashboard/integrations version-metadata URLs retain a stale component revision. Published archive and Docker build logs must also match the frozen manifest.
