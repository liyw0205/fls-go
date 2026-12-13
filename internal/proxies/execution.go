package proxies

import (
	"context"
	"database/sql"
	"net"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"unicode/utf8"

	"fls-go/internal/operations"
	"fls-go/internal/store"
)

// Inject captures the selected configuration in the run admission transaction.
// It never writes credentials into a Run or Operation; retries keep this environment.
func Inject(ctx context.Context, tx *sql.Tx, database *store.Store, id string, values map[string]string) error {
	proxy, cipher, err := load(ctx, tx, id)
	if err != nil {
		return err
	}
	if !proxy.Enabled {
		return ErrDisabled
	}
	key := func(value string) string {
		if runtime.GOOS == "windows" {
			return strings.ToUpper(value)
		}
		return value
	}
	set := func(name, value string) { values[key(name)] = value }
	if proxy.Type == "github" {
		return injectGitPrefix(proxy.URL, values, key)
	}
	u := &url.URL{Scheme: proxy.Type, Host: net.JoinHostPort(strings.Trim(proxy.Host, "[]"), strconv.Itoa(*proxy.Port))}
	if proxy.Username != "" || len(cipher) > 0 {
		password := ""
		if len(cipher) > 0 {
			plain, err := database.OpenSecret("proxies", id, "password", cipher)
			if err != nil || !utf8.Valid(plain) || strings.ContainsRune(string(plain), 0) {
				return operations.ErrCorrupt
			}
			password = string(plain)
		}
		u.User = url.UserPassword(proxy.Username, password)
	}
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"} {
		set(name, u.String())
	}
	// An inherited bypass list must not silently defeat an explicitly bound proxy.
	set("NO_PROXY", "")
	set("no_proxy", "")
	return nil
}

func injectGitPrefix(prefix string, values map[string]string, key func(string) string) error {
	count := 0
	if value := values[key("GIT_CONFIG_COUNT")]; value != "" {
		var err error
		count, err = strconv.Atoi(value)
		if err != nil || count < 0 || count > 100 {
			return ErrInvalid
		}
	}
	values[key("GIT_CONFIG_KEY_"+strconv.Itoa(count))] = "url." + strings.TrimRight(prefix, "/") + "/https://github.com/.insteadOf"
	values[key("GIT_CONFIG_VALUE_"+strconv.Itoa(count))] = "https://github.com/"
	values[key("GIT_CONFIG_COUNT")] = strconv.Itoa(count + 1)
	return nil
}
