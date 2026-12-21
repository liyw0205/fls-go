# fls-go

[简体中文](README.md) | English

An independent rebuild of the FLS script task management panel, with a Go backend and a Vue 3 + TypeScript frontend. The web interface is embedded in the executable, so running the panel does not require Node.js. User scripts still require their respective Python, Node.js, or other runtimes.

> `v0.1.0-dev.22` is an **experimental build-only prerelease**, cross-built locally without CI or version-specific native Linux/Windows lifecycle acceptance. Its release manifest deliberately retains `publishable:false` and the missing native checks. Do not use it for production workloads.

## Features

- A Chinese responsive interface for desktop and mobile browsers.
- Username/password setup, admin login, Cookie sessions, TOTP, and Telegram verification codes.
- First-login notification onboarding supports channel configuration, testing, and confirmation of a successful test. The bot step supports Telegram/QQ/OneBot configuration and requires a successful identity test, an explicitly selected valid binding, and confirmation; it can also be explicitly skipped.
- Basic Telegram, QQ official Bot and OneBot v11 configuration, identity tests, one-use identity bindings and revocation, sender/chat allowlists, and help/status/paginated task queries. Notification targets and shared management for all three adapters are implemented and stage-verified. Schema30 adds explicit Bot onboarding confirmation with five-field evidence committed atomically with its original receipt. Confirmation never retests or sends, and later configuration changes or revocation do not rewrite the original result.
- The source provides all 13 ordinary notification channels, default policies, task-form notification selection, test/task-terminal/system-event deliveries, business history, explicit retries, and notification onboarding.
- Task search, filtering, pagination, creation and editing, with non-sensitive drafts and explicit revision-conflict recovery.
- Task-row action menus and current-page selection for enable/disable, pin/unpin, copy and delete, with preview confirmation and per-item receipts.
- Task execution and stop controls, Run status and exit codes, log downloads, and original-request recovery after refresh.
- Run-history search, status/source filters, pagination, per-Run details, and complete same-filter CSV downloads.
- Log management with account-scoped search, bounded tails, version-checked deletion, and automatic retention; active, unknown, and imported legacy logs are protected.
- Original operation receipts, linked job progress, cancellation, and unknown bulk-job reconciliation.
- SQLite storage, encrypted task environment values, and offline installation, updates, and uninstallation.
- Revision-checked script-type settings and opt-in legacy `task_types` migration; admitted runs retain their original execution policy.
- Online script refresh/install history and locally retained original request references, including task imports; reads never resend operations.
- Authenticated `/backups` integrity preview and explicitly confirmed restore to a generated new sibling root. Online archives and expanded payloads are each limited to64 MiB. Creation remains a stopped-service CLI operation; restores never activate or replace the live instance.

Current releases are prereleases. The source backend provides manual and Cron task execution, stop, bounded queuing, random delays, execution timeouts, failure retries, pending-run cancellation on task disable/delete, filtered/paginated run history and CSV exports, run status, original execution receipts, and authenticated log downloads; published packages have the capabilities of their specific version. The task page supports execution, stop, and refresh recovery. A stop request is not proof of process exit; an uncertain write retains its original request for lookup instead of being automatically repeated. The run-history page retains filters and pagination, shows actual exit codes, timestamps and retry relationships, and offers complete same-filter CSV downloads, logs for started Runs, and per-Run detail pages. Details show the current Run snapshot separately from its persistently bound original execution receipt; stop receipts never replace or rewrite historical results. Deleting a task preserves its history. Cron triggers scheduled tasks automatically without backfilling missed executions after restart; save receipts and plan application status are separate. The separate log management page provides bounded tail reads, version-checked deletion, and per-account retention. Cross-page bulk selection is not available yet. Use an isolated directory, retain the loopback binding, and do not use this release for production workloads.

The source includes an authenticated dashboard view and read-only API. The home page shows task counts, all eleven subject-isolated Run status counts, unreleased slots, the ten latest Runs, and a separate scheduler snapshot. The [API contract](docs/dashboard-openapi.json) describes consistency and failure boundaries. Navigation, foreground restoration, and manual refresh re-read without executing tasks or reloading the scheduler. Read failures distinguish stale statistics from independently readable scheduling data; expired sessions return through login without retaining another subject's data.

The source provides authenticated collection CRUD, actual member counts, and atomic add/remove of up to 100 members through the [Collections API](docs/collections-openapi.json), sharing membership data with the task list. Writes support revision checks, real previews, and original operation receipts. Deleting a collection only detaches members; it never deletes or stops tasks. The separate [Task Bulk API](docs/task-bulk-openapi.json) offers cross-collection move/remove jobs with per-item transactions, partial success and original receipts, without stopping execution. The Web collection pages provide paginated search, edit/delete confirmation and member management. The task list supports collection filtering and all eight bulk actions. Web membership changes use per-item jobs, not the atomic member API; unknown writes are resolved through the original request.

The source provides an authenticated [Script File API](docs/scripts-openapi.json) and `/scripts` page: directory pagination, breadcrumbs, search, content/versions, versioned downloads, text creation/updates, and task configuration reads/writes with durable original task revision/path bindings. Text and directory creation require preview and confirmation; creation never replaces a target. Browsers persist original request identifiers only, not paths, content, or confirmation tokens. Uncertain writes remain locked for original-request lookup or explicit evidence verification. Windows updates use `ReplaceFileW` on local volumes; missing or mixed evidence stays unknown without automatic publication or rollback. Configuration writes share task-change/process-admission coordination without file IO inside SQL transactions. Rename/delete and explicit config_path reference mapping are connected in the Web UI: after a successful rename, selected task paths can be previewed and confirmed; lost-response recovery reloads impacts and compares the original reference version. Commands are never rewritten. D03.2 lifecycle and interruption recovery have focused coverage, including immutable legacy schema33 receipts during cleanup recovery. General import, repository pull, and debugging remain pending; real-browser and native platform acceptance are tracked separately.

D03.2 implements rename/delete and explicit task config_path mapping. The read-only `GET /api/v1/scripts/change-preview` observes whole-file/directory digests, configuration-path and literal `task` references, opaque Shell commands, and unreleased Run snapshots before rename/delete. `POST /api/v1/scripts/change` and the Web flow use the schema33 journal, cross-platform staging/no-replace publication, recovery, confirmation, original-request lookup, and explicit verification. Focused lifecycle coverage exercises preflight rejection, staged interruption recovery, published-but-unknown verification, terminal commit/cleanup failure, and immutable legacy schema33 receipts. Real-browser and native-platform validation remain separate acceptance work; preflight is not completion or authorization.

## Download

Download the archive for your platform and the matching `SHA256SUMS` from [GitHub Releases](https://github.com/liyw0205/fls-go/releases):

| Platform | Archive suffix |
| --- | --- |
| Linux x86_64 | `linux_amd64.tar.gz` |
| Linux ARM64 | `linux_arm64.tar.gz` |
| Termux ARM64 | `termux_arm64.tar.gz`, experimental native Android package |
| Windows x86_64 | `windows_amd64.zip` |
| Windows ARM64 | `windows_arm64.zip`, build validation only |

Termux requires the native Android archive, not a Linux archive. Use Linux archives inside proot. All five dev.22 assets are build-only experimental packages, not native acceptance or supported production deployments.

## Install

### One-command Script (Linux / Termux)

Supports Linux x86_64/ARM64 and Termux ARM64. Missing `curl`, `tar`, `gzip`, `sha256sum`, `awk`, `jq`, and HTTPS certificates are installed automatically using Termux `pkg` or common Linux package managers. Linux dependency installation requires root or `sudo`; otherwise an ordinary user can run the script. Omitting the version selects the latest public release, including prereleases. Archives are SHA256-verified before installation. The service stays stopped.

The executable is named `fls-go`. Linux root prefers writable `/usr/local/bin`; ordinary users use a writable user PATH directory, falling back to `$HOME/.local/bin` with shell PATH configuration. Termux uses `$PREFIX/bin`. New installations store data in `$HOME/fls-data`; updates retain recorded paths and never silently move old data.

```sh
curl -fsSL -o fls-go-install.sh https://raw.githubusercontent.com/liyw0205/fls-go/main/scripts/install.sh && sh fls-go-install.sh install
fls-go serve --listen 127.0.0.1:5700
```

The initial download needs `curl`; alternatively download the script from the repository and run it to install missing dependencies. When PATH configuration is added, run the printed `export PATH=...` command or open a new terminal before starting. Use `sh fls-go-install.sh install --version v0.1.0-dev.22` for a specific release, and add `--data-dir /absolute/path` for an isolated data directory. Checksums are not release signatures; verify the download source.

### Manual Installation

For Linux, replace `VERSION` and `TARGET` with your downloaded version and platform. Run these commands from the download directory, confirming successful verification before extraction and installation. Only per-user installation is supported; it does not require root, start the service, or modify shell configuration.

```sh
VERSION=0.1.0-dev.22
TARGET=linux_amd64
sha256sum --check --ignore-missing SHA256SUMS
tar -xzf "fls-go_${VERSION}_${TARGET}.tar.gz"
cd "fls-go_${VERSION}_${TARGET}"
./fls-goctl install --user --package-dir "$PWD" --no-start --json
"$HOME/.local/bin/fls-go" serve --listen 127.0.0.1:5700
```

Open `http://127.0.0.1:5700/`, create a username and password, then log in. Usernames contain 3 to 32 ASCII letters, digits, underscores, dots, or hyphens and are case-sensitive. Passwords contain 8 to 32 Unicode characters, with no control characters; spaces are not trimmed. No admin or bootstrap token is required. Initial setup requires direct local access to a loopback-bound listener, not a proxy or public bind.

The default data directory is `$HOME/fls-data` on Linux/Termux or `%LOCALAPPDATA%\fls-go` on Windows. Use `--data-dir` during installation to select an isolated directory. After the first login, notification onboarding supports channel creation, testing, and confirmation of a successful test, or an explicit skip. Confirmation does not send another notification. The bot step and separate `/bots` page support basic Telegram/QQ/OneBot configuration, identity tests, bindings and revocation; configuration does not complete onboarding automatically; select a valid binding and explicitly confirm a successful identity test, or skip. Schema27 preserves Telegram credentials, the polling cursor and bindings, and adds QQ credentials, scoped identities and durable message deduplication. Use `/help`, `/status`, and `/tasks [page]` for read-only queries; chat text is never executed as Shell input. Schema28 adds OneBot v11 reverse WebSocket at /ws on the panel port, with an independent access token, actual TCP-peer source allowlists, verified bot identity and private/group authorization scopes; no additional port. Schema29 implements notification targets and shared management for all three adapters. Protocol/migration/UI checks, standalone upgrade/delivery/forced-restart checks and actual target-browser workflows at 360/1280 pixels passed. Schema30 adds explicit Bot onboarding confirmation with five-field evidence committed atomically with its original receipt. Confirmation never retests or sends, and later configuration changes or revocation do not rewrite the original result. The separate `/notifications` page provides ordinary channel management, test/task-terminal/system-event deliveries, business history, and explicit retries. Task forms support none/default/custom notification modes and validate selected channels before saving. Schema24 adds authenticated page-open events and a single alert after three actual credential failures with a persistent 300-second lock. Schema25 persists notification onboarding evidence atomically with the original receipt; uncertain requests recover only their original result, without automatic resends. Telegram isolated upgrade/forced-restart checks and actual Termux Chromium workflows at 360/1280 pixels passed; QQ focused checks, isolated upgrade, TLS integration and forced-restart no-resend checks passed; OneBot protocol/migration/HTTP/UI checks, builds, isolated upgrade/restart no-resend checks and actual browser configuration recovery at 360/1280 pixels passed. Remaining proxy/ordinary-notification browser and native-platform validation are pending. Published packages and existing previews have the capabilities of their specific version; see the [refactoring roadmap](docs/REFACTOR-ROADMAP.md) and [Bot usage](docs/RUNNING.md#telegram-bot-基础接入). Telegram verification codes remain a separate login second-factor feature.

On Windows, compare `Get-FileHash -Algorithm SHA256` with `SHA256SUMS`, then extract the ZIP without renaming its root directory. Run `fls-goctl.exe install --user --package-dir . --no-start --json` inside that directory. Run `fls-go.exe serve --listen 127.0.0.1:5700` from the returned `program_dir`. The installer does not modify Windows PATH or register a system service.

## Update

Stop the service first. This command downloads and verifies a higher version, then runs the manager from the new archive:

```sh
curl -fsSL -o fls-go-install.sh https://raw.githubusercontent.com/liyw0205/fls-go/main/scripts/install.sh && sh fls-go-install.sh update --yes
```

Omitting the version updates to the latest public release; add `--version vVERSION` to select a release. Existing entrypoints and data paths are retained automatically. An explicit `--data-dir` must match the recorded path. Start the service manually after updating. For manual updates:

Stop the service, download a higher version and its matching `SHA256SUMS`, then verify and extract the archive. Run the manager from the **new package**, outside the installed program directory, replacing the paths below with your downloaded files:

```sh
./fls-goctl update --user --archive /path/to/fls-go_VERSION_TARGET.tar.gz --checksums /path/to/SHA256SUMS --no-start --yes --json
"$HOME/.local/bin/fls-go" serve --listen 127.0.0.1:5700
```

Updates preserve data and keys. Same-version replacement, downgrades, and updates while the service is running are unsupported. On Windows, use the new package's `fls-goctl.exe` and ZIP archive. Never delete lock files to bypass a running instance.

### Migrate a Legacy Token Account

After upgrading from dev.15 or earlier, if the login page requests migration, stop the panel and run the new executable against the **original data directory**:

```sh
fls-go auth migrate --data-dir "$HOME/fls-data"
fls-go serve --listen 127.0.0.1:5700
```

Replace custom paths with the original directory. On Windows use `fls-go.exe` and the original Windows data path. The terminal prompts for the old admin token, username, and new password twice without echoing input. Enabled second-factor verification still requires a valid code. Never put passwords in command arguments. Migration preserves tasks, receipts, keys, and enabled verification, revokes old sessions and challenges, and disables token login. A failed migration retains the original account; do not delete the database or keys.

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
