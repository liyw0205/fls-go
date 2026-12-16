package manager

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

type Options struct {
	Action, PackageDir, Archive, Checksums, DataDir string
	Repo, Version, Channel                          string
	User, System, NoStart, Yes, DryRun, JSON        bool
}
type Result struct {
	Action          string `json:"action"`
	State           string `json:"state"`
	OperationID     string `json:"operation_id,omitempty"`
	ExitCode        int    `json:"exit_code,omitempty"`
	Version         string `json:"version"`
	PreviousVersion string `json:"previous_version"`
	Platform        string `json:"platform"`
	ProgramDir      string `json:"program_dir"`
	DataDir         string `json:"data_dir"`
	Service         string `json:"service"`
	RetainedData    bool   `json:"retained_data"`
	Error           string `json:"error,omitempty"`
	DryRun          bool   `json:"dry_run"`
}
type Failure struct {
	Code           int
	State, Message string
}

func (e *Failure) Error() string                 { return e.Message }
func fail(code int, state, message string) error { return &Failure{code, state, message} }
func failure(err error) *Failure {
	var value *Failure
	if errors.As(err, &value) {
		return value
	}
	if errors.Is(err, os.ErrPermission) {
		return &Failure{5, "failed", err.Error()}
	}
	return &Failure{3, "failed", err.Error()}
}
func Parse(action string, args []string) (Options, error) {
	options := Options{Action: action, NoStart: true}
	flags := flag.NewFlagSet(action, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&options.PackageDir, "package-dir", "", "verified unpacked release directory")
	flags.StringVar(&options.Archive, "archive", "", "offline archive")
	flags.StringVar(&options.Checksums, "checksums", "", "SHA256SUMS for this archive")
	flags.StringVar(&options.DataDir, "data-dir", "", "isolated runtime root")
	flags.BoolVar(&options.User, "user", false, "user installation (default)")
	flags.BoolVar(&options.System, "system", false, "system installation")
	flags.BoolVar(&options.NoStart, "no-start", true, "keep the instance stopped")
	flags.BoolVar(&options.Yes, "yes", false, "confirm update or uninstall")
	flags.BoolVar(&options.DryRun, "dry-run", false, "validate without writing")
	flags.BoolVar(&options.JSON, "json", false, "JSON result")
	flags.StringVar(&options.Repo, "repo", "", "GitHub owner/repository for online releases")
	flags.StringVar(&options.Version, "version", "", "online release version")
	flags.StringVar(&options.Channel, "channel", "", "online release channel: stable or prerelease")
	module := flags.String("module", "", "module manager")
	purge := flags.Bool("purge-data", false, "remove retained data")
	if err := flags.Parse(args); err != nil {
		return options, fail(2, "failed", err.Error())
	}
	if flags.NArg() != 0 || options.User && options.System {
		return options, fail(2, "failed", "unexpected arguments or mutually exclusive modes")
	}
	if options.PackageDir != "" && (options.Archive != "" || options.Checksums != "" || options.Repo != "") || options.Archive != "" && options.Repo != "" {
		return options, fail(2, "failed", "package inputs are mutually exclusive")
	}
	if options.System && runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		return options, fail(4, "unsupported", "system installation is currently supported on Linux and Windows")
	}
	if *module != "" || *purge || !options.NoStart || options.System && options.DataDir != "" {
		return options, fail(4, "unsupported", "module management, data removal and starting after management are unavailable; system mode uses its fixed platform data directory")
	}
	if options.Repo == "" && (options.Version != "" || options.Channel != "") {
		return options, fail(2, "failed", "--version and --channel require --repo")
	}
	if options.Repo != "" {
		if action == "uninstall" || options.PackageDir != "" || options.Archive != "" || options.Checksums != "" {
			return options, fail(2, "failed", "online releases are available only for install/update and cannot be combined with local package inputs")
		}
		if !validRepository(options.Repo) {
			return options, fail(2, "failed", "--repo must be a GitHub owner/repository")
		}
		if options.Version == "latest" {
			options.Version = ""
		} else if options.Version != "" {
			version := strings.TrimPrefix(options.Version, "v")
			if len(version) > 80 || !versionPattern.MatchString(version) {
				return options, fail(2, "failed", "invalid online version")
			}
			options.Version = version
			match := versionPattern.FindStringSubmatch(version)
			if match[5] != "" && options.Channel != "prerelease" {
				return options, fail(2, "failed", "prerelease versions require --channel prerelease")
			}
		}
		if options.Channel != "" && options.Channel != "stable" && options.Channel != "prerelease" {
			return options, fail(2, "failed", "--channel must be stable or prerelease")
		}
	} else if options.Version != "" || options.Channel != "" {
		return options, fail(2, "failed", "--version and --channel require --repo")
	}
	if action == "uninstall" {
		if options.PackageDir != "" || options.Archive != "" || options.Checksums != "" {
			return options, fail(2, "failed", "uninstall does not accept package input")
		}
	} else if options.Repo == "" && (options.PackageDir == "" && (options.Archive == "" || options.Checksums == "") || options.PackageDir != "" && options.Checksums != "") {
		return options, fail(2, "failed", "provide --package-dir or --archive with --checksums")
	}
	if action != "install" && !options.Yes && !options.DryRun {
		return options, fail(2, "failed", "update and uninstall require --yes")
	}
	return options, nil
}

type Paths struct {
	Root, Data, Bin, Home  string
	System                 bool
	ServiceUID, ServiceGID uint32
	ServiceUser            string
}

func DefaultPaths() (Paths, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Paths{}, err
	}
	return defaultPaths(runtime.GOOS, home, os.Getenv("LOCALAPPDATA"), os.Getenv("PREFIX"), os.Getenv("FLS_GO_BIN_DIR"))
}

func SystemPaths() (Paths, error) {
	if runtime.GOOS == "windows" {
		return windowsSystemPaths()
	}
	if runtime.GOOS != "linux" {
		return Paths{}, fail(4, "unsupported", "system installation is currently supported on Linux and Windows")
	}
	return Paths{Root: "/opt/fls-go", Data: "/var/lib/fls-go", Bin: "/usr/local/bin", Home: "/root", System: true}, nil
}

func defaultPaths(goos, home, local, prefix, bin string) (Paths, error) {
	if goos == "windows" {
		if local == "" {
			return Paths{}, errors.New("LOCALAPPDATA is not set")
		}
		return Paths{Root: filepath.Join(local, "Programs", "fls-go"), Data: filepath.Join(local, "fls-go"), Home: home}, nil
	}
	if goos != "linux" && goos != "android" {
		return Paths{}, fail(4, "unsupported", "native packages are available for Linux, Windows and Termux")
	}
	if goos == "android" && !filepath.IsAbs(prefix) {
		return Paths{}, fail(4, "unsupported", "Termux requires an absolute PREFIX")
	}
	if bin == "" {
		bin = filepath.Join(home, ".local", "bin")
		if goos == "android" {
			bin = filepath.Join(prefix, "bin")
		}
	}
	if !filepath.IsAbs(bin) {
		return Paths{}, errors.New("FLS_GO_BIN_DIR must be an absolute path")
	}
	return Paths{Root: filepath.Join(home, ".local", "lib", "fls-go"), Data: filepath.Join(home, "fls-data"), Bin: bin, Home: home}, nil
}
func safePath(path string) (string, error) {
	if path == "" {
		return "", errors.New("empty path")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	for current := absolute; ; current = filepath.Dir(current) {
		info, err := os.Lstat(current)
		if err == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				return "", fmt.Errorf("linked path is forbidden: %s", current)
			}
			if current != absolute && !info.IsDir() {
				return "", errors.New("path parent is not a directory")
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		if filepath.Dir(current) == current {
			break
		}
	}
	return absolute, nil
}
func samePath(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
	}
	return filepath.Clean(a) == filepath.Clean(b)
}
func overlaps(a, b string) bool {
	return containsPath(a, b) || containsPath(b, a)
}
func containsPath(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}
