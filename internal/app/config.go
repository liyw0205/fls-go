package app

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"fls-go/internal/platform"
)

type Config struct {
	Listen           string
	DataDir          string
	InstallationRoot string
	ManualSetup      bool
	// TLSCert/TLSKey enable built-in HTTPS when both are set; empty keeps plain HTTP.
	// TLSRedirect is an optional plain HTTP listener (PORT or HOST:PORT) that
	// answers 308 to the HTTPS form; it requires the TLS flags.
	TLSCert     string
	TLSKey      string
	TLSRedirect string
	// TrustedProxies are direct TCP peers whose X-Forwarded-Proto: https is
	// accepted for same-origin and Secure-cookie decisions. Empty trusts no
	// forwarding header.
	TrustedProxies   []netip.Prefix
	resolvedRedirect string
	rememberDefault  bool
}

func DefaultDataDir() (string, error) {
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
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	cfg := Config{}
	local := flags.Bool("local", false, "allow connections only from this device")
	flags.StringVar(&cfg.Listen, "listen", "", "listen address")
	flags.StringVar(&cfg.DataDir, "data-dir", defaultDir, "isolated runtime root")
	flags.BoolVar(&cfg.ManualSetup, "manual-setup", false, "require manual account setup on 127.0.0.1 instead of generating a random initial password")
	flags.StringVar(&cfg.TLSCert, "tls-cert", "", "serve HTTPS with this certificate chain file")
	flags.StringVar(&cfg.TLSKey, "tls-key", "", "private key for --tls-cert; must be owned by this user and readable only by it (0600/0400)")
	flags.StringVar(&cfg.TLSRedirect, "tls-redirect", "", "plain HTTP redirect listener, PORT or HOST:PORT; requires --tls-cert/--tls-key")
	trustedProxies := flags.String("trusted-proxies", "", "comma-separated CIDRs of reverse proxies whose X-Forwarded-Proto: https is trusted for origin and Secure-cookie checks")
	if err := flags.Parse(args); err != nil {
		return Config{}, err
	}
	if flags.NArg() != 0 {
		return Config{}, errors.New("unexpected positional argument")
	}
	cfg.TrustedProxies, err = parseTrustedProxies(*trustedProxies)
	if err != nil {
		return Config{}, err
	}
	if (cfg.TLSCert == "") != (cfg.TLSKey == "") {
		return Config{}, errors.New("tls-cert and tls-key must be provided together")
	}
	if cfg.TLSCert != "" {
		if cfg.TLSCert, err = filepath.Abs(cfg.TLSCert); err != nil {
			return Config{}, err
		}
		if cfg.TLSKey, err = filepath.Abs(cfg.TLSKey); err != nil {
			return Config{}, err
		}
	}
	if cfg.TLSRedirect != "" && cfg.TLSCert == "" {
		return Config{}, errors.New("tls-redirect needs tls-cert and tls-key; enable HTTPS first")
	}
	if cfg.TLSRedirect != "" {
		redirect := cfg.TLSRedirect
		if _, _, splitErr := net.SplitHostPort(redirect); splitErr != nil {
			if number, convErr := strconv.Atoi(redirect); convErr != nil || number < 0 || number > 65535 {
				return Config{}, errors.New("tls-redirect port must be 0..65535 (0 chooses an ephemeral port)")
			}
			redirect = net.JoinHostPort("", redirect)
		}
		redirectHost, redirectPort, splitErr := net.SplitHostPort(redirect)
		if splitErr != nil {
			return Config{}, fmt.Errorf("invalid tls-redirect: %w", splitErr)
		}
		if number, convErr := strconv.Atoi(redirectPort); convErr != nil || number < 0 || number > 65535 {
			return Config{}, errors.New("tls-redirect port must be 0..65535 (0 chooses an ephemeral port)")
		}
		if redirectHost != "" && net.ParseIP(redirectHost) == nil && !validHostname(redirectHost) {
			return Config{}, errors.New("invalid tls-redirect host")
		}
		cfg.resolvedRedirect = redirect
	}
	explicitListen := false
	flags.Visit(func(f *flag.Flag) {
		explicitListen = explicitListen || f.Name == "listen"
	})
	if explicitListen && *local {
		return Config{}, errors.New("choose either --local or --listen HOST:PORT")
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
	if !explicitListen {
		cfg.Listen = os.Getenv("FLS_GO_LISTEN")
		if cfg.Listen == "" {
			settings, readErr := os.ReadFile(filepath.Join(cfg.DataDir, "listen-address"))
			switch {
			case readErr == nil:
				cfg.Listen = strings.TrimSpace(string(settings))
			case !errors.Is(readErr, os.ErrNotExist):
				return Config{}, fmt.Errorf("could not read listen-address: %w", readErr)
			default:
				cfg.Listen = "0.0.0.0:5700"
				// Before listen-address existed, starting with no flags used loopback.
				// Do not open an unconfigured existing data directory to the network.
				_, databaseErr := os.Stat(filepath.Join(cfg.DataDir, "data", "panel.sqlite"))
				if databaseErr == nil {
					cfg.Listen = "127.0.0.1:5700"
				} else if !errors.Is(databaseErr, os.ErrNotExist) {
					return Config{}, databaseErr
				}
				cfg.rememberDefault = !*local && !cfg.ManualSetup
			}
		}
	}
	host, port, err := net.SplitHostPort(cfg.Listen)
	if err != nil {
		return Config{}, fmt.Errorf("invalid listen: %w", err)
	}
	number, err := strconv.Atoi(port)
	if err != nil || number < 0 || number > 65535 {
		return Config{}, errors.New("listen port must be 0..65535 (0 chooses an isolated ephemeral port)")
	}
	if *local || (cfg.ManualSetup && !explicitListen) {
		cfg.Listen = net.JoinHostPort("127.0.0.1", port)
	} else if cfg.ManualSetup && !net.ParseIP(host).IsLoopback() {
		return Config{}, errors.New("--manual-setup needs a local address; use --local or --listen 127.0.0.1:PORT")
	}
	return cfg, nil
}

func parseTrustedProxies(value string) ([]netip.Prefix, error) {
	if strings.TrimSpace(value) == "" {
		return nil, nil
	}
	var prefixes []netip.Prefix
	seen := map[netip.Prefix]bool{}
	for _, entry := range strings.Split(value, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			return nil, errors.New("trusted-proxies contains an empty CIDR")
		}
		prefix, err := netip.ParsePrefix(entry)
		if err != nil {
			return nil, fmt.Errorf("invalid trusted-proxies CIDR %q", entry)
		}
		if prefix.Addr().Is4In6() || prefix.Addr().Zone() != "" {
			return nil, fmt.Errorf("invalid trusted-proxies CIDR %q: use a plain IPv4 or IPv6 CIDR", entry)
		}
		prefix = prefix.Masked()
		if !seen[prefix] {
			seen[prefix] = true
			prefixes = append(prefixes, prefix)
		}
	}
	return prefixes, nil
}

// RedirectAddress returns the listener address for --tls-redirect, filling
// the TLS listener host when only a port was given.
func (c Config) RedirectAddress() string {
	if c.resolvedRedirect == "" {
		return ""
	}
	redirectHost, redirectPort, err := net.SplitHostPort(c.resolvedRedirect)
	if err != nil || redirectHost != "" {
		return c.resolvedRedirect
	}
	listenHost, _, listenErr := net.SplitHostPort(c.Listen)
	if listenErr != nil {
		listenHost = c.Listen
	}
	return net.JoinHostPort(listenHost, redirectPort)
}

func validHostname(value string) bool {
	if value == "" || len(value) > 253 {
		return false
	}
	for _, character := range value {
		if !(character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' ||
			character >= '0' && character <= '9' || character == '-' || character == '.' || character == '_') {
			return false
		}
	}
	return true
}

func (c Config) saveDefaultListen() error {
	if !c.rememberDefault {
		return nil
	}
	file, err := os.OpenFile(filepath.Join(c.DataDir, "listen-address"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(file, c.Listen)
	return errors.Join(err, file.Close())
}
