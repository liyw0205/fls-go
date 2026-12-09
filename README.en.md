# fls-go

[简体中文](README.md) | English

An independent rebuild of the FLS script task management panel.

The backend is written in Go. The responsive web frontend uses Vue 3 and
TypeScript, and its build output is embedded in the Go service.
The Go backend does not replace Python, Node.js, or other user script runtimes.

## Current Status

This is a development release. It provides standalone health diagnostics,
version queries, and exclusive locking for each runtime directory. Implemented
features include SQLite business tables and transactional migrations, migration
checkpoints and isolated database recovery, independent AES-256-GCM keys, local
one-time bootstrap, Argon2id admin credentials, Cookie/Bearer sessions, TOTP
enrollment and login challenges, credential rotation, Telegram notification
codes with persistent cooldown and explicit resend, and basic
offline installation, updates, and uninstallation in user/no-start mode.
Notification verification requires received-code confirmation and cannot bypass
enabled TOTP. Failed or unknown delivery never grants a session. Other notification
channels, the login UI, task execution, and other business APIs are not implemented yet.
Public prereleases are available, but production Linux/Windows deployment has
not been accepted. Keep the loopback binding and do not connect real workloads.

Operation receipt queries, exact intent-based idempotent claims, persistent
request aliases, transactional actions, and append-only events are available.
Incomplete operations become `unknown` after restart and are never automatically
executed again. Queries preserve the original result instead of current resource
state. Production business write APIs, bounded jobs, and reconciliation actions
do not yet consume this foundation.

This repository does not continue development of the old FLS Android app and
does not directly modify the old FLS repository or its runtime data.

## Documentation

- [Project Overview](docs/PROJECT.md): scope, technical boundaries, and current status (Chinese).
- [Running Guide](docs/RUNNING.md): implemented build, startup, health checks, configuration, and database recovery (Chinese).
- `doc/`: local rebuild specifications, development plans, progress, and verification evidence. This directory is Git-ignored and is not distributed through commits or pushes; new clones do not include it.

## Contribution Scope

Public project documentation belongs in `docs/`. Development materials belong
only in `doc/`. Do not bypass Git ignore rules with `git add -f`, and do not
copy development materials into public READMEs, commit messages, or release
archives. Commit messages use Chinese for readability.
