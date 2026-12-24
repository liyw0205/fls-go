package app

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"

	"fls-go/internal/platform"
)

type Config struct {
	Listen           string
	DataDir          string
	InstallationRoot string
	ManualSetup      bool
}

func DefaultDataDir() (string, error) {
	if runtime.GOOS == "windows" {
		if root := os.Getenv("LOCALAPPDATA"); root != "" {
			return filepath.Join(root, "fls-go"), nil
		}
		return "", errors.New("LOCALAPPDATA is not set")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "fls-data"), nil
}

func ParseConfig(args []string) (Config, error) {
	executable, err := os.Executable()
	if err != nil {
		return Config{}, err
	}
	return parseConfig(args, executable)
}
func parseConfig(args []string, executable string) (Config, error) {
	defaultDir, err := DefaultDataDir()
	if err != nil {
		return Config{}, err
	}
	if env := os.Getenv("FLS_GO_DATA_DIR"); env != "" {
		defaultDir = env
	}
	executable, err = filepath.EvalSymlinks(executable)
	if err != nil {
		return Config{}, err
	}
	binding, err := platform.LoadRuntimeBinding(executable)
	if err != nil {
		return Config{}, err
	}
	if binding != nil {
		defaultDir = binding.DataDir
	}
	listen := "127.0.0.1:5700"
	if env := os.Getenv("FLS_GO_LISTEN"); env != "" {
		listen = env
	}
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	cfg := Config{}
	flags.StringVar(&cfg.Listen, "listen", listen, "listen address")
	flags.StringVar(&cfg.DataDir, "data-dir", defaultDir, "isolated runtime root")
	flags.BoolVar(&cfg.ManualSetup, "manual-setup", false, "require manual account setup on 127.0.0.1 instead of generating a random initial password")
	if err := flags.Parse(args); err != nil {
		return Config{}, err
	}
	if flags.NArg() != 0 {
		return Config{}, errors.New("unexpected positional argument")
	}
	if cfg.DataDir == "" {
		return Config{}, errors.New("data-dir is empty")
	}
	cfg.DataDir, err = filepath.Abs(cfg.DataDir)
	if err != nil {
		return Config{}, err
	}
	if binding != nil {
		if cfg.DataDir != binding.DataDir {
			return Config{}, errors.New("managed service must use its bound data-dir")
		}
		cfg.InstallationRoot = binding.Root
	}
	home, _ := os.UserHomeDir()
	if filepath.Dir(cfg.DataDir) == cfg.DataDir || cfg.DataDir == filepath.Clean(home) {
		return Config{}, errors.New("unsafe data-dir")
	}
	_, port, err := net.SplitHostPort(cfg.Listen)
	if err != nil {
		return Config{}, fmt.Errorf("invalid listen: %w", err)
	}
	number, err := strconv.Atoi(port)
	if err != nil || number < 0 || number > 65535 {
		return Config{}, errors.New("listen port must be 0..65535 (0 chooses an isolated ephemeral port)")
	}
	return cfg, nil
}
