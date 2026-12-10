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
enabled TOTP. Failed or unknown delivery never grants a session. The Chinese web
panel now provides bootstrap, cookie login, second-factor challenges, service
health, and original operation receipt queries. Task management forms and other
notification channels are not implemented yet.
Public prereleases are available, but production Linux/Windows deployment has
not been accepted. Keep the loopback binding and do not connect real workloads.

Operation receipt queries, exact intent-based idempotent claims, persistent
request aliases, transactional actions, and append-only events are available.
Incomplete operations become `unknown` after restart and are never automatically
executed again. Queries preserve the original result instead of current resource
state. Task APIs support create, paginated queries, update, delete, copy, enabled
flags, and pinning. Task environment values are encrypted and never returned;
copies rebind encryption to the new task ID, and deletion retains history.
Bounded jobs perform bulk enable/disable, pin/unpin, copy, and delete with
progress, per-item failures, and independent cancellation receipts. Incomplete
jobs also become `unknown` on restart without automatic re-execution.

Nonempty Cron is explicitly rejected. Save receipts report `scheduler_pending`;
a successful save does not mean a script was scheduled or executed. Task writes
can be previewed with a single-use token bound to the normalized intent,
principal, instance, and expiry; token consumption is atomic with the business
change. Previews cover registered task writes and bulk actions only and do not
execute tasks. Existing clients that omit a token retain their compatibility
behavior. Unknown bulk jobs can be reconciled only from per-item transaction
receipts; current task fields are not used to infer outcomes, and items are never
automatically retried. The task management UI, other notification channels,
scheduling, script execution, and other business APIs remain unimplemented.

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
