package proxies

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"fls-go/internal/platform"
)

const probeTimeout = 10 * time.Second
const sampleBytes = 65536

var curlVersion = regexp.MustCompile(`^curl ([0-9]+)\.([0-9]+)\.`)

func supportedCurl(ctx context.Context, path string) bool {
	command := exec.CommandContext(ctx, path, "-q", "--version")
	var output boundedOutput
	command.Stdout, command.Stderr = &output, io.Discard
	if command.Run() != nil || output.overflow {
		return false
	}
	match := curlVersion.FindSubmatch(output.data)
	if len(match) != 3 {
		return false
	}
	major, err := strconv.Atoi(string(match[1]))
	if err != nil {
		return false
	}
	minor, err := strconv.Atoi(string(match[2]))
	if err != nil {
		return false
	}
	return major > 8 || major == 8 && minor >= 4
}

type boundedOutput struct {
	data     []byte
	overflow bool
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	n := len(p)
	remaining := 32768 - len(b.data)
	if len(p) > remaining {
		p = p[:remaining]
		b.overflow = true
	}
	b.data = append(b.data, p...)
	return n, nil
}

// Separate pipes keep credentials off disk and argv, while ManagedProcess owns
// descendants on timeout/cancel as well as after a successful leader exit.
func probeProcess(ctx context.Context, args []string, input string, env []string) (int, []byte, bool, error) {
	dir, err := os.MkdirTemp("", "fls-probe-")
	if err != nil {
		return 0, nil, false, err
	}
	defer os.RemoveAll(dir)
	out, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		return 0, nil, false, err
	}
	defer out.Close()
	stdin, writer, err := os.Pipe()
	if err != nil {
		return 0, nil, false, err
	}
	defer stdin.Close()
	defer writer.Close()
	reader, stderr, err := os.Pipe()
	if err != nil {
		return 0, nil, false, err
	}
	defer reader.Close()
	defer stderr.Close()
	process, err := platform.StartManagedProcess(platform.ProcessSpec{Args: args, WorkingDir: dir, Env: env, Input: stdin, Output: out, ErrorOutput: stderr})
	if err != nil {
		return 0, nil, false, err
	}
	stdin.Close()
	stderr.Close()
	written := make(chan struct{})
	go func() { defer close(written); io.WriteString(writer, input); writer.Close() }()
	var buffer boundedOutput
	read := make(chan error, 1)
	go func() { _, err := io.Copy(&buffer, reader); read <- err }()
	exit, err := process.Wait(ctx)
	if ctx.Err() != nil {
		if stopErr := process.Terminate(); stopErr != nil {
			err = errors.Join(err, stopErr)
		}
		exit, err = process.Wait(context.Background())
	}
	if err != nil && process.ReleasePending() {
		exit, err = process.RetryRelease(context.Background())
	}
	writer.Close()
	<-written
	if err != nil || !exit.TreeReleased || exit.ReturnCode == nil {
		reader.Close()
		<-read
		return 0, nil, false, platform.ErrProcessTree
	}
	if err := <-read; err != nil {
		return 0, nil, false, err
	}
	return *exit.ReturnCode, buffer.data, buffer.overflow, nil
}

func probeEnvironment() map[string]string {
	values := make(map[string]string)
	for _, entry := range os.Environ() {
		key, value, ok := strings.Cut(entry, "=")
		upper := strings.ToUpper(key)
		if !ok || strings.HasPrefix(upper, "GIT_") {
			continue
		}
		switch upper {
		case "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY":
			continue
		}
		values[key] = value
	}
	return values
}
func environment(values map[string]string) []string {
	result := make([]string, 0, len(values))
	for key, value := range values {
		result = append(result, key+"="+value)
	}
	return result
}
func curlQuote(value string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`, "\t", `\t`, "\v", `\v`).Replace(value) + `"`
}

func runProbe(parent context.Context, proxy Proxy, password, target string, attempt int, mode string) (Probe, error) {
	probe := Probe{Target: target, Attempt: attempt, Mode: mode}
	if parent.Err() != nil {
		probe.Code = "cancelled"
		return probe, nil
	}
	if !proxy.Enabled {
		probe.Code = "proxy_disabled"
		return probe, nil
	}
	ctx, cancel := context.WithTimeout(parent, probeTimeout)
	defer cancel()
	start := time.Now()
	u, _ := url.Parse(target)
	gitTarget := proxy.Type == "github" && strings.HasSuffix(u.Path, ".git")
	if gitTarget && !strings.HasPrefix(target, "https://github.com/") {
		probe.Code = "target_invalid"
		return probe, nil
	}
	client := "curl"
	if gitTarget {
		client = "git"
	}
	executable, err := exec.LookPath(client)
	if err != nil {
		probe.Code = "client_unavailable"
		return probe, nil
	}
	// curl 8.4+ enforces max-filesize even without a Content-Length header.
	if !gitTarget && !supportedCurl(ctx, executable) {
		probe.Code = "client_unavailable"
		return probe, nil
	}
	values := probeEnvironment()
	var args []string
	var config string
	if gitTarget {
		// Git ignores an empty global config path, even on hosts emulating /dev/null with a file.
		values["GIT_CONFIG_GLOBAL"] = ""
		values["GIT_CONFIG_NOSYSTEM"], values["GIT_TERMINAL_PROMPT"] = "1", "0"
		if err := injectGitPrefix(proxy.URL, values, func(key string) string { return key }); err != nil {
			return probe, err
		}
		args = []string{executable, "-c", "credential.helper=", "-c", "http.proxy=", "-c", "http.followRedirects=false", "-c", "protocol.allow=never", "-c", "protocol.http.allow=always", "-c", "protocol.https.allow=always", "ls-remote", "--", target}
	} else {
		proxyURL := ""
		auth := ""
		if proxy.Type == "github" {
			target = strings.TrimRight(proxy.URL, "/") + "/" + target
		} else {
			value := &url.URL{Scheme: proxy.Type, Host: net.JoinHostPort(proxy.Host, strconv.Itoa(*proxy.Port))}
			if proxy.Username != "" || password != "" {
				if proxy.Type == "http" || proxy.Type == "https" {
					auth = "proxy-header = " + curlQuote("Proxy-Authorization: Basic "+base64.StdEncoding.EncodeToString([]byte(proxy.Username+":"+password))) + "\n"
				} else {
					if strings.Contains(proxy.Username, ":") {
						probe.Code = "credentials_unsupported"
						return probe, nil
					}
					auth = "proxy-user = " + curlQuote(proxy.Username+":"+password) + "\n"
				}
			}
			proxyURL = value.String()
		}
		args = []string{executable, "-q", "--config", "-"}
		if proxy.Type == "https" {
			for _, key := range []string{"CURL_CA_BUNDLE", "SSL_CERT_FILE"} {
				if value := os.Getenv(key); value != "" {
					auth += "proxy-cacert = " + curlQuote(value) + "\n"
					break
				}
			}
		}
		config = "silent\nproto = \"=http,https\"\nconnect-timeout = 5\nmax-time = 10\nmax-filesize = 65536\nrange = \"0-4095\"\nlocation\nmax-redirs = 3\nnoproxy = \"\"\nproxy = " + curlQuote(proxyURL) + "\n" + auth + "url = " + curlQuote(target) + "\nwrite-out = " + curlQuote(`%{stderr}{"http_status":"%{http_code}","bytes":%{size_download},"exitcode":%{exitcode}}`) + "\n"
	}
	code, output, overflow, err := probeProcess(ctx, args, config, environment(values))
	probe.DurationMS = time.Since(start).Milliseconds()
	if err != nil {
		return probe, err
	}
	if ctx.Err() != nil {
		probe.Code = "timeout"
		if parent.Err() != nil {
			probe.Code = "cancelled"
		}
		return probe, nil
	}
	if gitTarget {
		if code == 0 {
			probe.Reachable, probe.Complete = true, true
		} else {
			probe.Code = "git_failed"
		}
		return probe, nil
	}
	var metric struct {
		Status string  `json:"http_status"`
		Bytes  float64 `json:"bytes"`
		Exit   int     `json:"exitcode"`
	}
	if overflow || json.Unmarshal(output, &metric) != nil || metric.Exit != code || metric.Bytes < 0 || metric.Bytes > sampleBytes {
		probe.Code = "client_output_invalid"
		return probe, nil
	}
	probe.HTTPStatus, err = strconv.Atoi(metric.Status)
	if err != nil || probe.HTTPStatus < 0 || probe.HTTPStatus > 599 {
		probe.Code = "client_output_invalid"
		return probe, nil
	}
	probe.Bytes = int64(metric.Bytes)
	probe.Reachable = probe.HTTPStatus > 0
	// max-filesize cut off a large download stream after receiving enough bytes: the proxy works.
	if code == 63 && probe.HTTPStatus >= 200 && probe.HTTPStatus < 400 && probe.Bytes > 0 {
		probe.Complete = true
		probe.Code = ""
		return probe, nil
	}
	switch {
	case code == 63 || code == 18:
		probe.Code = "sample_limit"
	case code == 28:
		probe.Code = "timeout"
	case code == 5 || code == 6:
		probe.Code = "dns_failed"
	case code == 7:
		probe.Code = "connect_failed"
	case code == 35 || code == 60 || code == 97:
		probe.Code = "tls_or_proxy_failed"
	case code != 0:
		probe.Code = "request_failed"
	case probe.HTTPStatus == 407:
		probe.Code = "proxy_auth_failed"
	case probe.HTTPStatus < 200 || probe.HTTPStatus >= 300:
		probe.Code = "target_http_error"
	default:
		probe.Complete = true
	}
	return probe, nil
}
