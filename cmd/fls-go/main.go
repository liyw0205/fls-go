package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"fls-go/internal/app"
	"fls-go/internal/buildinfo"
	"fls-go/internal/manager"
	"fls-go/internal/panelupdate"
	"fls-go/internal/platform"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, out, stderr io.Writer) int {
	if len(args) == 2 && args[0] == "__panel-update-helper" {
		return panelupdate.RunHelper(args[1])
	}
	if len(args) != 0 && args[0] == "__update-helper" {
		if len(args) != 2 {
			return 2
		}
		return manager.RunUpdateHelper(args[1])
	}
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" {
		printHelp(out)
		return 0
	}
	if args[0] == "version" {
		if len(args) == 2 && args[1] == "--json" {
			if err := json.NewEncoder(out).Encode(buildinfo.Current()); err != nil {
				return 1
			}
			return 0
		}
		if len(args) != 1 {
			fmt.Fprintln(stderr, "invalid version arguments")
			return 2
		}
		fmt.Fprintln(out, buildinfo.Current().Version)
		return 0
	}
	switch args[0] {
	case "auth":
		return runAuth(ctx, args[1:], os.Stdin, out, stderr)
	case "import-legacy":
		return runLegacyImport(ctx, args[1:], out, stderr)
	case "backup":
		return backupCommand(args[1:], out, stderr)
	case "database":
		return databaseCommand(args[1:], out, stderr)
	case "proot":
		return prootCommand(args[1:], out, stderr)
	case "update-status":
		return updateStatusCommand(args[1:], out, stderr)
	case "service":
		return runService(args[1:], hasFlag(args[1:], "--json"), out, stderr)
	case "install", "update", "uninstall":
		return runLifecycle(args[0], args[1:], out, stderr)
	case "serve":
		cfg, err := app.ParseConfig(args[1:])
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		err = app.Run(ctx, cfg, slog.New(slog.NewJSONHandler(stderr, nil)))
		if err != nil {
			fmt.Fprintln(stderr, err)
			if errors.Is(err, platform.ErrBusy) {
				return 6
			}
			return 1
		}
		return 0
	default:
		fmt.Fprintln(stderr, "unknown command")
		return 2
	}
}

func hasFlag(args []string, name string) bool {
	for _, arg := range args {
		if arg == name {
			return true
		}
	}
	return false
}

func printHelp(out io.Writer) {
	fmt.Fprintln(out, "fls-go serve [--local | --listen HOST:PORT] [--data-dir PATH] [--manual-setup] [--tls-cert PATH --tls-key PATH] [--trusted-proxies CIDR[,CIDR...]]")
	fmt.Fprintln(out, "  New installations listen on all IPv4 interfaces at port 5700. Use --local for this device only.")
	fmt.Fprintln(out, "  --tls-cert/--tls-key serve HTTPS (HTTP/1.1 + h2). The key must be owner-only (0600/0400).")
	fmt.Fprintln(out, "  --tls-redirect PORT|HOST:PORT adds a plain HTTP listener answering 308 to HTTPS.")
	fmt.Fprintln(out, "  --trusted-proxies lists reverse proxy CIDRs whose X-Forwarded-Proto: https is trusted for same-origin and Secure-cookie checks only; forwarded IPs are always ignored.")
	fmt.Fprintln(out, "  Open http://127.0.0.1:5700 on this device. Allow only trusted networks to connect.")
	fmt.Fprintln(out, "  Read your first password from initial-credentials.json in the data directory, not the service logs.")
	fmt.Fprintln(out, "fls-go version [--json]")
	fmt.Fprintln(out, "fls-go auth migrate [--data-dir PATH] [--input-stdin]")
	fmt.Fprintln(out, "fls-go import-legacy --source-dir PATH --data-dir PATH [--include-scripts] [--include-logs] [--include-settings] [--apply]")
	fmt.Fprintln(out, "fls-go install|update --package-dir PATH | --archive PATH --checksums PATH | --repo OWNER/REPO [--version TAG] [--channel stable|prerelease] [--system] [--user] [--no-start] [--yes] [--dry-run] [--json]")
	fmt.Fprintln(out, "fls-go uninstall --yes [--user|--system] [--dry-run] [--json]")
	fmt.Fprintln(out, "fls-go service install|uninstall|status|start|stop|restart [--json]")
	fmt.Fprintln(out, "fls-go update-status --operation ID [--user|--system] [--json]")
	fmt.Fprintln(out, "fls-go backup create --data-dir PATH --output ARCHIVE [--json]")
	fmt.Fprintln(out, "fls-go backup preview --archive ARCHIVE [--json]")
	fmt.Fprintln(out, "fls-go backup restore --archive ARCHIVE --target-dir NEW_PATH --yes [--json]")
	fmt.Fprintln(out, "fls-go database verify --data-dir PATH --checkpoint ID [--json]")
	fmt.Fprintln(out, "fls-go database recover --data-dir PATH --checkpoint ID --target-dir NEW_PATH --yes [--json]")
	fmt.Fprintln(out, "fls-go proot --help 查看容器/模块打包与部署子命令（运行 fls-goctl 原 proot 子命令参数相同）")
}
