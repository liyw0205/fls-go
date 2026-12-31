# fls-go

[简体中文](README.md) | English

FLS Go is a browser-based panel for editing scripts, scheduling tasks, checking logs, and managing notifications. The executable includes the web interface. Install Python, Node.js, or other runtimes only if your tasks need them.

The supported platforms have changed: there are no more Windows or Docker builds. From the next development prerelease, fls-go ships four targets — Linux amd64 / arm64, Termux arm64, and the native Android module ZIP — with three Lite builds. The Android module now bundles a SHA-256-pinned Debian rootfs that the panel provisions into a chroot script runtime (on-device flashing acceptance is still pending).

`v0.1.2-dev.1` predates this change and is still downloadable, including its Windows and Docker assets, but those are no longer updated. Check the release notes for validation details, and back up your data before upgrading.

## Choose your download

Get the archive and its matching `SHA256SUMS` from [GitHub Releases](https://github.com/liyw0205/fls-go/releases):

| Platform | Archive suffix |
| --- | --- |
| Linux x86_64 / ARM64 | `linux_amd64.tar.gz` / `linux_arm64.tar.gz` |
| Termux ARM64 | `termux_arm64.tar.gz` |
| Magisk / KernelSU ARM64 | `android_module_arm64.zip` |

Those are the four current release targets. Linux x86_64 / ARM64 and Termux ARM64 also offer a Lite executable — three Lite builds in total — with a separate `SHA256SUMS-lite`.

Termux needs the `termux_arm64` archive, not a Linux one. If you want a full Linux environment inside Termux or in a legacy app deployment, use the proot route described below, which runs the panel against a Linux rootfs.

## Install, update, or uninstall

### Linux and Termux

Run only the line you need: install, install for this device only, update, or uninstall without deleting data.

```sh
curl -fsSL https://raw.githubusercontent.com/liyw0205/fls-go/main/scripts/install.sh -o fls-go-install.sh && sh fls-go-install.sh install
curl -fsSL https://raw.githubusercontent.com/liyw0205/fls-go/main/scripts/install.sh -o fls-go-install.sh && sh fls-go-install.sh install --local
curl -fsSL https://raw.githubusercontent.com/liyw0205/fls-go/main/scripts/install.sh -o fls-go-install.sh && sh fls-go-install.sh update --yes
curl -fsSL https://raw.githubusercontent.com/liyw0205/fls-go/main/scripts/install.sh -o fls-go-install.sh && sh fls-go-install.sh uninstall --yes

GitHub downloads made *inside* the script (packages, the Termux proot container) automatically probe built-in accelerator mirrors, fall through on failure and end with a direct connection; fetching the script itself is never proxied. Pick the container layer with `FLS_GO_CONTAINER=python|full|skip` (see docs/RUNNING.md, "Container releases and accelerators").
```

The script selects the latest stable release by default. To try the prerelease, append `--version v0.1.2-dev.1` to an install or update command. Add `--variant lite` to install the Lite executable. The default data directory is `$HOME/fls-data`; use `--data-dir` with an absolute path for another location.

When run as root with systemd, a new installation starts automatically. Elsewhere, pass `--start` or follow the printed start command. Use `--no-start` to leave the service stopped. If you started a custom service yourself, stop it before updating. An update keeps your recorded data directory and network settings.

### Android module (Magisk / KernelSU)

Install the ARM64 ZIP in Magisk or KernelSU and reboot; remove it in the same manager, which keeps your data. During the flash inside the manager you can pick the container tier with the volume keys: volume up downloads the full proot container in the background on first boot (mirror chain plus SHA-256 verification), volume down or no press keeps the default (nothing downloaded); later on, `action.sh container full` or the panel can add it. The module runs the native Go panel and now ships a Debian rootfs archive whose SHA-256 is pinned by the release lock. On the panel Dependencies page, "Install Linux runtime" verifies and unpacks it into /data/linux/fls-go with no download (a copy left by an older module is migrated once), after which Python, Bash, Node.js and other interpreters install with one click (apt inside the chroot) and task scripts run through it automatically. Reboots re-attach the mounts; module updates keep your data and offer to rebuild plus reinstall recorded interpreters when the rootfs version changes. Without the runtime installed, the panel behaves as before and can use any Android-compatible interpreters you provide. module.prop publishes `updateJson=https://raw.githubusercontent.com/liyw0205/fls-go/main/version.json`, so Magisk / KernelSU managers can offer in-app updates; every release must refresh the repository-root `version.json` to point at the new ZIP asset and release notes. Check the release notes for on-device flashing acceptance status.

`serve --tls-cert PATH --tls-key PATH` (both flags together) enables built-in HTTPS with HTTP/1.1 and HTTP/2 over TLS 1.2+. Startup is refused unless the key matches the certificate, the leaf is within its validity window, and the key file is a regular file owned by the running user with no group/other permissions (0600/0400). Session cookies gain the Secure flag automatically. X-Forwarded-For/Proto headers are not trusted by default. To terminate TLS at a reverse proxy and forward plain HTTP to the panel, pass `--trusted-proxies CIDR[,CIDR...]`: only when the direct TCP peer is inside those CIDRs and the request carries exactly one `X-Forwarded-Proto: https` are same-origin checks compared as `https` and cookies treated as secure. Forwarded IP headers are still ignored, and local manual setup is never relaxed.

The module runs as root: prefer local access and run only trusted scripts. In an authorized root shell, `sh /data/adb/modules/fls-go-native/action.sh local` restricts access to this device; run `sh /data/adb/modules/fls-go-native/action.sh lan` to allow network access again. Both keep the port.

### Termux and the legacy app: proot runtime (in development)

To run the panel inside a complete Linux environment (Debian rootfs, Python, Node.js, and so on), or to keep using the legacy app deployment style, use the proot entry points instead of the Android module ZIP. These commands are still in development and their arguments may change, so test them on a spare device with a separate data directory first:

```sh
fls-go proot install-deployment --source-dir /path/to/runtime --archive /path/to/fls-go_VERSION_linux_arm64.tar.gz --checksums /path/to/SHA256SUMS --expected-deployment-sha256 none --local --json
fls-go proot deployment-status --json
fls-go proot supervise-deployment --json
```

`--local` allows access from this device only; without it a new deployment allows other devices to connect. Use `--listen HOST:PORT` to pick an address and port. [Running and configuration](docs/RUNNING.md) covers building and moving the runtime, module packing, and rollback. This proot deployment does not support the old `/data/adb/fls-a.sh` commands and does not take over data from an earlier installation on its own: export or back it up with the old version first, then import it.

### Manual start and first login

Verify the archive against the checksums in the same release before extracting it. Then choose one of these commands:

```sh
./fls-go serve
./fls-go serve --local
./fls-go serve --listen 0.0.0.0:5700
```

New installations listen on all IPv4 interfaces on port 5700. Open `http://127.0.0.1:5700/` on the device running the panel. From another device, use the panel host's IP and port. Allow only trusted networks to connect; set up HTTPS and access controls before exposing the panel to the internet.

The panel reads an explicit command-line option first, then `FLS_GO_LISTEN`, then `listen-address` in the data directory. `--local` keeps the effective port but binds only to this device. Existing data directories without a listener setting retain the previous loopback default. Restart after changing the setting. Do not combine `--local` with `--listen`. When a reverse proxy terminates TLS and forwards plain HTTP, add `--trusted-proxies CIDR[,CIDR...]`; do not enable it without limiting it to your proxy address, because clients could otherwise forge the forwarded protocol.

## Account security and integrations

- **Long-lived API tokens** on `/security`: create named read-only or read+write tokens for scripts; the plaintext is shown once, stored only as a SHA-256 digest, and can be revoked immediately. Call the API with `Authorization: Bearer fls_<64 hex>`. Read-only tokens are limited to GET/HEAD/OPTIONS; no token can access account or settings endpoints or manage other tokens. Token management needs a real signed-in session plus the current password.
- **Cron preview** in the task form: shows the next runs using the panel timezone and time offset, matching the scheduler rules, without saving or executing anything.
- **Trusted reverse proxy diagnostics** on `/settings`: shows the configured CIDRs and how many requests were trusted or not, with the latest decision (whether the direct peer matched a trusted CIDR and how many `X-Forwarded-Proto` headers arrived). Only counts and booleans are kept in memory; client addresses and header values are never stored.
- **Offline notification channel validation**: each saved channel has a validate action that checks required fields, URLs, templates, headers, SMTP and Telegram formats without sending a message or making network requests. It returns field-level issues and never echoes configured values.

At first start, the panel creates `admin` with a random password. On the host, read `initial-credentials.json` in the data directory, log in, and change the password. The panel removes the file after the password change. It does not reset existing accounts. For manual setup, start with `--local --manual-setup` and open `/setup` on the host without a proxy.

## Run scripts and keep your data safe

- Open **Runtime environment** to check what the panel host can run. Install a missing runtime there when supported, or follow its manual instructions. The browser's operating system does not determine compatibility.
- The panel runs on Linux or Android, so Windows `.bat` and `.ps1` files cannot be executed there. You can still view and edit existing files.
- When a request is still being verified, wait for the outcome before submitting it again. A stop request does not mean the task has exited.
- Back up before updating, and keep backups private: the ZIP is not encrypted. Uninstalling keeps the data directory and leaves your interpreters installed.

See [running and configuration](docs/RUNNING.md) for the application settings, account recovery, and command reference.
