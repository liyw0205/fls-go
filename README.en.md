# fls-go

[简体中文](README.md) | English

FLS Go is a browser-based panel for editing scripts, scheduling tasks, checking logs, and managing notifications. The executable includes the web interface. Install Python, Node.js, or other runtimes only if your tasks need them.

The eight-platform `v0.1.2-dev.1` prerelease is for testing. It does not replace the stable release. Check the release notes for validation details, and back up your data before upgrading.

## Choose your download

Get the archive and its matching `SHA256SUMS` from [GitHub Releases](https://github.com/liyw0205/fls-go/releases):

| Platform | Archive suffix |
| --- | --- |
| Linux x86_64 / ARM64 | `linux_amd64.tar.gz` / `linux_arm64.tar.gz` |
| Windows x86_64 / ARM64 | `windows_amd64.zip` / `windows_arm64.zip` |
| Termux ARM64 | `termux_arm64.tar.gz` |
| Magisk / KernelSU ARM64 | `android_module_arm64.zip` |
| Docker Linux x86_64 / ARM64 | `docker_linux_amd64.tar.gz` / `docker_linux_arm64.tar.gz` |

The five desktop and Termux targets also offer a Lite executable and a separate `SHA256SUMS-lite`. Termux needs the Android executable; a PRoot Linux environment instead uses a Linux package.

## Install, update, or uninstall

### Linux and Termux

Run only the line you need: install, install for this device only, update, or uninstall without deleting data.

```sh
curl -fsSL https://raw.githubusercontent.com/liyw0205/fls-go/main/scripts/install.sh -o fls-go-install.sh && sh fls-go-install.sh install
curl -fsSL https://raw.githubusercontent.com/liyw0205/fls-go/main/scripts/install.sh -o fls-go-install.sh && sh fls-go-install.sh install --local
curl -fsSL https://raw.githubusercontent.com/liyw0205/fls-go/main/scripts/install.sh -o fls-go-install.sh && sh fls-go-install.sh update --yes
curl -fsSL https://raw.githubusercontent.com/liyw0205/fls-go/main/scripts/install.sh -o fls-go-install.sh && sh fls-go-install.sh uninstall --yes
```

The script selects the latest stable release by default. To try the prerelease, append `--version v0.1.2-dev.1` to an install or update command. Add `--variant lite` to install the Lite executable. The default data directory is `$HOME/fls-data`; use `--data-dir` with an absolute path for another location.

When run as root with systemd, a new installation starts automatically. Elsewhere, pass `--start` or follow the printed start command. Use `--no-start` to leave the service stopped. If you started a custom service yourself, stop it before updating. An update keeps your recorded data directory and network settings.

### Windows PowerShell

Run only the line you need, in the same order as above:

```powershell
$p = Join-Path $PWD 'fls-go-install.ps1'; Invoke-WebRequest -UseBasicParsing 'https://raw.githubusercontent.com/liyw0205/fls-go/main/scripts/install.ps1' -OutFile $p -ErrorAction Stop; & $p install
$p = Join-Path $PWD 'fls-go-install.ps1'; Invoke-WebRequest -UseBasicParsing 'https://raw.githubusercontent.com/liyw0205/fls-go/main/scripts/install.ps1' -OutFile $p -ErrorAction Stop; & $p install -Local
$p = Join-Path $PWD 'fls-go-install.ps1'; Invoke-WebRequest -UseBasicParsing 'https://raw.githubusercontent.com/liyw0205/fls-go/main/scripts/install.ps1' -OutFile $p -ErrorAction Stop; & $p update -Yes
$p = Join-Path $PWD 'fls-go-install.ps1'; Invoke-WebRequest -UseBasicParsing 'https://raw.githubusercontent.com/liyw0205/fls-go/main/scripts/install.ps1' -OutFile $p -ErrorAction Stop; & $p uninstall -Yes
```

User installations default to `%LOCALAPPDATA%\fls-go` for data. Add `-Version v0.1.2-dev.1` to select the prerelease or `-Variant lite` to install the Lite executable. Use `-Start` or `-NoStart` to control startup. For a Windows service, open an administrator PowerShell and add `-System` to each action with the standard package. If local policy prohibits downloaded scripts, use a verified ZIP and run `fls-go.exe serve` instead.

### Docker and Android modules

See the [Docker install, update, uninstall, and offline commands](docs/DOCKER.md). Use `--local` on install to restrict the published host port. Updates retain the host address, port, and data volume.

For native ARM64 Android, install the ZIP in Magisk or KernelSU and reboot. The module runs as root: prefer local access and run only trusted scripts. In an authorized root shell, `sh /data/adb/modules/fls-go-native/action.sh local` restricts access to this device; run `sh /data/adb/modules/fls-go-native/action.sh lan` to allow network access again. Both keep the port. Remove the module in the manager; it keeps your data.

### Manual start and first login

Verify the archive against the checksums in the same release before extracting it. Then choose one of these commands. On Windows, use `fls-go.exe`:

```sh
./fls-go serve
./fls-go serve --local
./fls-go serve --listen 0.0.0.0:5700
```

New installations listen on all IPv4 interfaces on port 5700. Open `http://127.0.0.1:5700/` on the device running the panel. From another device, use the panel host's IP and port. Allow only trusted networks to connect; set up HTTPS and access controls before exposing the panel to the internet.

The panel reads an explicit command-line option first, then `FLS_GO_LISTEN`, then `listen-address` in the data directory. `--local` keeps the effective port but binds only to this device. Existing data directories without a listener setting retain the previous loopback default. Restart after changing the setting. Do not combine `--local` with `--listen`.

At first start, the panel creates `admin` with a random password. On the host, read `initial-credentials.json` in the data directory, log in, and change the password. The panel removes the file after the password change. It does not reset existing accounts. For manual setup, start with `--local --manual-setup` and open `/setup` on the host without a proxy.

## Run scripts and keep your data safe

- Open **Runtime environment** to check what the panel host can run. Install a missing runtime there when supported, or follow its manual instructions. The browser's operating system does not determine compatibility.
- Windows `.bat` and `.ps1` files do not run on non-Windows hosts. You can still view and edit existing files.
- When a request is still being verified, wait for the outcome before submitting it again. A stop request does not mean the task has exited.
- Back up before updating, and keep backups private: the ZIP is not encrypted. Uninstalling keeps the data directory and leaves your interpreters installed.

See [running and configuration](docs/RUNNING.md) for the application settings, account recovery, and command reference.
