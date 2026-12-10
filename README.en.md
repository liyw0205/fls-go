# fls-go

[简体中文](README.md) | English

An independent rebuild of the FLS script task management panel, with a Go backend and a Vue 3 + TypeScript frontend. The web interface is embedded in the executable, so running the panel does not require Node.js. User scripts still require their respective Python, Node.js, or other runtimes.

## Features

- A Chinese responsive interface for desktop and mobile browsers.
- One-time setup, admin login, Cookie sessions, TOTP, and Telegram verification codes.
- Task search, filtering, pagination, creation and editing, with non-sensitive drafts and explicit revision-conflict recovery.
- Original operation receipts, linked job progress, cancellation, and unknown bulk-job reconciliation.
- SQLite storage, encrypted task environment values, and offline installation, updates, and uninstallation.

Current releases are prereleases. Scheduling and script execution are unavailable; saving a task does not execute it. Execution, stop, and bulk-management views are not provided. Use an isolated directory, retain the loopback binding, and do not use this release for production workloads.

## Download

Download the archive for your platform and the matching `SHA256SUMS` from [GitHub Releases](https://github.com/liyw0205/fls-go/releases):

| Platform | Archive suffix |
| --- | --- |
| Linux x86_64 | `linux_amd64.tar.gz` |
| Linux ARM64 | `linux_arm64.tar.gz` |
| Windows x86_64 | `windows_amd64.zip` |
| Windows ARM64 | `windows_arm64.zip`, build validation only |

There is no native Android/Termux release. Linux archives cannot be installed as native Android packages.

## Install

### One-command Script (Linux)

Requires `curl`, `tar`, `sha256sum`, and `awk`; selecting the latest public release also requires `jq` and includes prereleases. The script supports per-user Linux x86_64/ARM64 installations only. It verifies SHA256 before running the manager, needs no root, does not start the service, and does not modify shell configuration. Use the manual manager instructions below on Windows.

```sh
curl -fsSL -o fls-go-install.sh https://raw.githubusercontent.com/liyw0205/fls-go/main/scripts/install.sh && sh fls-go-install.sh install
"$HOME/.local/bin/fls-go" serve --listen 127.0.0.1:5700
```

Use `sh fls-go-install.sh install --version v0.1.0-dev.15` for a specific release, and add `--data-dir /absolute/path` for an isolated data directory. Checksums are not release signatures; verify the download source.

### Manual Installation

For Linux, replace `VERSION` and `TARGET` with your downloaded version and platform. Run these commands from the download directory, confirming successful verification before extraction and installation. Only per-user installation is supported; it does not require root, start the service, or modify shell configuration.

```sh
VERSION=0.1.0-dev.15
TARGET=linux_amd64
sha256sum --check --ignore-missing SHA256SUMS
tar -xzf "fls-go_${VERSION}_${TARGET}.tar.gz"
cd "fls-go_${VERSION}_${TARGET}"
./fls-goctl install --user --package-dir "$PWD" --no-start --json
"$HOME/.local/bin/fls-go" serve --listen 127.0.0.1:5700
```

Open `http://127.0.0.1:5700/` and set an admin token on the setup page. Read the one-time bootstrap token locally from `secrets/bootstrap.token` under the data directory. The default data directory is `$HOME/.local/share/fls-go` on Linux or `%LOCALAPPDATA%\fls-go` on Windows. Use `--data-dir` during installation to select an isolated directory.

On Windows, compare `Get-FileHash -Algorithm SHA256` with `SHA256SUMS`, then extract the ZIP without renaming its root directory. Run `fls-goctl.exe install --user --package-dir . --no-start --json` inside that directory. Run `fls-go.exe serve --listen 127.0.0.1:5700` from the returned `program_dir`. The installer does not modify Windows PATH or register a system service.

## Update

Stop the service first. This command downloads and verifies a higher version, then runs the manager from the new archive:

```sh
curl -fsSL -o fls-go-install.sh https://raw.githubusercontent.com/liyw0205/fls-go/main/scripts/install.sh && sh fls-go-install.sh update --yes
```

Add `--version vVERSION` to select a release. Pass the same `--data-dir` if installation used a custom data directory. Start the service manually after updating. For manual updates:

Stop the service, download a higher version and its matching `SHA256SUMS`, then verify and extract the archive. Run the manager from the **new package**, outside the installed program directory, replacing the paths below with your downloaded files:

```sh
./fls-goctl update --user --archive /path/to/fls-go_VERSION_TARGET.tar.gz --checksums /path/to/SHA256SUMS --no-start --yes --json
"$HOME/.local/bin/fls-go" serve --listen 127.0.0.1:5700
```

Updates preserve data and keys. Same-version replacement, downgrades, and updates while the service is running are unsupported. On Windows, use the new package's `fls-goctl.exe` and ZIP archive. Never delete lock files to bypass a running instance.

## Uninstall

Stop the service first. This script operation needs no release archive and retains all runtime data by default:

```sh
curl -fsSL -o fls-go-install.sh https://raw.githubusercontent.com/liyw0205/fls-go/main/scripts/install.sh && sh fls-go-install.sh uninstall --yes
```

With an existing script, run `sh fls-go-install.sh uninstall --yes` directly. Pass the same `--data-dir` for a custom installation. For manual uninstallation:

Stop the service and run the manager from outside the installed program directory. On Windows, use `fls-goctl.exe` from an extracted package:

```sh
"$HOME/.local/bin/fls-goctl" uninstall --user --yes --json
```

Uninstallation removes the programs and registered entrypoints while preserving the database, keys, and runtime data. It does not remove user script interpreters. `--purge-data` is unsupported.

## Documentation

- [Running and Configuration](docs/RUNNING.md): source builds, authentication, database recovery, and APIs (Chinese).
- [Project Overview](docs/PROJECT.md): scope and feature boundaries (Chinese).

This project does not automatically import old FLS data or modify the old FLS repository or Android app.
