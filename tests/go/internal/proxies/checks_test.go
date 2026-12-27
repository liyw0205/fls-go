package proxies

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	"fls-go/internal/store"
)

func awaitCheck(t *testing.T, s *Service, q *jobs.Service, id, state string) Check {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		check, err := s.GetCheck(context.Background(), q, "admin", id)
		if err != nil {
			t.Fatal(err)
		}
		if check.Job.Status == state {
			return check
		}
		if check.Job.Status == "unknown" || check.Job.Status == "failed" && state != "failed" {
			t.Fatal("unexpected check", check.Job.Status, check.Job.Code, string(check.Job.Result))
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("check did not reach", state)
	return Check{}
}

func TestSupportedCurlAcceptsLegacyVersion(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	path := filepath.Join(t.TempDir(), "curl")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nprintf 'curl 7.88.1\\n'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if !supportedCurl(ctx, path) {
		t.Fatal("an executable legacy curl client should be accepted")
	}
}

func TestChecksAuthenticatedSamplingSecretsRevisionCancelAndRetry(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl unavailable")
	}
	ctx := context.Background()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ops := operations.New(db)
	s := New(db, ops)
	q, err := jobs.New(db, ops, jobs.Options{Workers: 1})
	if err != nil {
		t.Fatal(err)
	}
	block := make(chan struct{}, 1)
	release := make(chan struct{})
	if err = q.Register("test.block", func(ctx context.Context, _ jobs.Job, _ jobs.Progress) (operations.Change, error) {
		block <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
		}
		return operations.Change{State: "succeeded"}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err = q.Register(CheckKind, s.CheckHandler); err != nil {
		t.Fatal(err)
	}
	if err = q.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if err = q.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stop, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		q.Stop(stop)
		q.Wait()
	})
	var requests atomic.Int32
	traffic := make(chan string, 32)
	password := "secret:@/%?#\nline"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Proxy-Authorization") != "Basic "+base64.StdEncoding.EncodeToString([]byte("user:@/:"+password)) {
			w.WriteHeader(407)
			return
		}
		traffic <- r.URL.String()
		if r.URL.Path == "/wait" {
			<-r.Context().Done()
			return
		}
		if r.URL.Path == "/large" {
			w.Header().Set("Content-Length", "100000")
			w.WriteHeader(200)
			return
		}
		fmt.Fprint(w, "sample")
	}))
	defer server.Close()
	host, rawPort, _ := net.SplitHostPort(strings.TrimPrefix(server.URL, "http://"))
	port, _ := strconv.Atoi(rawPort)
	input := Input{Name: "Authenticated", Type: "http", Host: host, Port: &port, Username: "user:@/", PasswordMode: "replace", Password: &password, Enabled: true}
	created, err := s.Write(ctx, request(1), "", 0, input)
	if err != nil {
		t.Fatal(err)
	}
	proxy := decode(t, created)
	t.Setenv("NO_PROXY", "*")
	t.Setenv("http_proxy", "http://127.0.0.1:1")
	quality := CheckInput{Revision: 1, Mode: "quality", Targets: []string{"http://target.invalid/sample"}}
	submitted, err := s.SubmitCheck(ctx, request(2), q, proxy.ID, quality)
	if err != nil {
		t.Fatal(err)
	}
	completed := awaitCheck(t, s, q, submitted.Job.ID, "succeeded")
	var result CheckResult
	if err = json.Unmarshal(completed.Job.Result, &result); err != nil || len(result.Items) != 3 || requests.Load() != 3 {
		t.Fatal(result, err)
	}
	for _, item := range result.Items {
		if !item.Complete || item.HTTPStatus != 200 || item.Bytes != 6 {
			t.Fatal("sampling", item)
		}
	}
	data, _ := json.Marshal(completed)
	if strings.Contains(string(data), password) || strings.Contains(string(data), "cipher") || strings.Contains(string(data), "username") {
		t.Fatal("private response metadata")
	}
	if _, err := s.GetCheck(ctx, q, "other", submitted.Job.ID); !errors.Is(err, operations.ErrNotFound) {
		t.Fatal("cross-principal", err)
	}
	input.PasswordMode, input.Password = "keep", nil
	updated, err := s.Write(ctx, request(3), proxy.ID, 1, input)
	if err != nil {
		t.Fatal(err)
	}
	proxy = decode(t, updated)
	if replay, err := s.SubmitCheck(ctx, request(2), q, proxy.ID, quality); err != nil || replay.Job.ID != submitted.Job.ID || replay.Job.Status != "succeeded" {
		t.Fatal("original replay", err)
	}
	if _, err = s.RetryCheck(ctx, request(4), q, completed.Job.ID, strings.Repeat("a", 64), 2); !errors.Is(err, operations.ErrStale) {
		t.Fatal("retry version not bound", err)
	}
	retry, err := s.RetryCheck(ctx, request(4), q, completed.Job.ID, completed.Job.Version, 2)
	if err != nil {
		t.Fatal(err)
	}
	retried := awaitCheck(t, s, q, retry.Job.ID, "succeeded")
	if retried.RetryOf != completed.Job.ID || retried.Snapshot.Revision != 2 {
		t.Fatal("retry snapshot", retried)
	}
	input.PasswordMode, input.Password = "replace", &password
	draft := DraftInput{CheckInput: CheckInput{Mode: "test", Targets: []string{"http://target.invalid/sample"}}, Configuration: input}
	drafted, err := s.SubmitDraft(ctx, request(5), q, draft)
	if err != nil {
		t.Fatal(err)
	}
	draftCheck := awaitCheck(t, s, q, drafted.Job.ID, "succeeded")
	var raw string
	if err := db.DB.QueryRow("SELECT input_json FROM jobs WHERE id=?", drafted.Job.ID).Scan(&raw); err != nil || strings.Contains(raw, "secret:@") {
		t.Fatal("plaintext draft", err)
	}
	var spec checkSpec
	json.Unmarshal([]byte(raw), &spec)
	if plain, err := db.OpenSecret("proxy_checks", drafted.Job.ID, "password", spec.Cipher); err != nil || string(plain) != password {
		t.Fatal("draft binding", err)
	}
	if _, err := db.OpenSecret("proxy_checks", retried.Job.ID, "password", spec.Cipher); err == nil {
		t.Fatal("cross-job cipher accepted")
	}
	draftRetry, err := s.RetryCheck(ctx, request(6), q, draftCheck.Job.ID, draftCheck.Job.Version, 0)
	if err != nil {
		t.Fatal(err)
	}
	awaitCheck(t, s, q, draftRetry.Job.ID, "succeeded")
	large, err := s.SubmitCheck(ctx, request(7), q, proxy.ID, CheckInput{Revision: 2, Mode: "test", Targets: []string{"http://target.invalid/large"}})
	if err != nil {
		t.Fatal(err)
	}
	limited := awaitCheck(t, s, q, large.Job.ID, "failed")
	json.Unmarshal(limited.Job.Result, &result)
	if len(result.Items) != 1 || result.Items[0].Code != "sample_limit" || result.Items[0].Complete {
		t.Fatal("sample boundary", result)
	}
	waiting, err := s.SubmitCheck(ctx, request(8), q, proxy.ID, CheckInput{Revision: 2, Mode: "test", Targets: []string{"http://target.invalid/wait"}})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.After(10 * time.Second)
	for found := false; !found; {
		select {
		case value := <-traffic:
			found = strings.HasSuffix(value, "/wait")
		case <-deadline:
			t.Fatal("waiting probe did not start")
		}
	}
	current := awaitCheck(t, s, q, waiting.Job.ID, "running")
	if _, err = q.Cancel(ctx, request(9), current.Job.ID, current.Job.Version); err != nil {
		t.Fatal(err)
	}
	awaitCheck(t, s, q, waiting.Job.ID, "cancelled")
	blocking := request(10)
	blocking.Intent = operations.Intent{Kind: "test.block", ResourceType: "job"}
	if _, err = q.Submit(ctx, blocking); err != nil {
		t.Fatal(err)
	}
	<-block
	changed, err := s.SubmitCheck(ctx, request(11), q, proxy.ID, CheckInput{Revision: 2, Mode: "test", Targets: []string{"http://target.invalid/sample"}})
	if err != nil {
		t.Fatal(err)
	}
	input.PasswordMode, input.Password = "clear", nil
	if _, err = s.Write(ctx, request(12), proxy.ID, 2, input); err != nil {
		t.Fatal(err)
	}
	before := requests.Load()
	close(release)
	rejected := awaitCheck(t, s, q, changed.Job.ID, "failed")
	if rejected.Job.Code != "proxy_changed" || requests.Load() != before {
		t.Fatal("tested new proxy revision", rejected.Job.Code)
	}
	if _, err = s.SubmitCheck(ctx, request(13), q, proxy.ID, quality); !errors.Is(err, ErrStale) {
		t.Fatal("stale admission", err)
	}
	if _, err = ops.ByRequest(ctx, "admin", request(13).RequestID); !errors.Is(err, operations.ErrNotFound) {
		t.Fatal("rejected admission persisted", err)
	}
	for _, target := range []string{"file:///tmp/secret", "http://user:pass@host/", "http://host/?secret=value", "http://host:99999/"} {
		if _, err := cleanCheck(CheckInput{Targets: []string{target}}); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid target", target, err)
		}
	}
}

func TestProbeUsesSOCKSWireAndGitHubPrefix(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl unavailable")
	}
	for _, typ := range []string{"socks4", "socks5", "socks5h"} {
		t.Run(typ, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			wire := make(chan error, 1)
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					wire <- err
					return
				}
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(10 * time.Second))
				r := bufio.NewReader(conn)
				if typ == "socks4" {
					header := make([]byte, 8)
					if _, err = io.ReadFull(r, header); err == nil && (header[0] != 4 || header[1] != 1) {
						err = fmt.Errorf("invalid socks4 header")
					}
					if err == nil {
						var user string
						user, err = r.ReadString(0)
						if user != "user\x00" {
							err = fmt.Errorf("socks4 username")
						}
					}
					if err == nil {
						_, err = conn.Write([]byte{0, 90, 0, 80, 127, 0, 0, 1})
					}
				} else {
					header := make([]byte, 2)
					_, err = io.ReadFull(r, header)
					if err == nil {
						methods := make([]byte, int(header[1]))
						_, err = io.ReadFull(r, methods)
					}
					if err == nil {
						_, err = conn.Write([]byte{5, 2})
					}
					if err == nil {
						_, err = io.ReadFull(r, header)
					}
					if err == nil {
						user := make([]byte, int(header[1]))
						_, err = io.ReadFull(r, user)
						if string(user) != "user" {
							err = fmt.Errorf("socks5 username")
						}
					}
					if err == nil {
						size, e := r.ReadByte()
						err = e
						if err == nil {
							password := make([]byte, int(size))
							_, err = io.ReadFull(r, password)
							if string(password) != "password" {
								err = fmt.Errorf("socks5 password")
							}
						}
					}
					if err == nil {
						_, err = conn.Write([]byte{1, 0})
					}
					address := make([]byte, 4)
					if err == nil {
						_, err = io.ReadFull(r, address)
					}
					if err == nil {
						count := 4
						if address[3] == 3 {
							size, e := r.ReadByte()
							err = e
							count = int(size)
						} else if address[3] == 4 {
							count = 16
						}
						target := make([]byte, count+2)
						if err == nil {
							_, err = io.ReadFull(r, target)
						}
						if typ == "socks5h" && address[3] != 3 {
							err = fmt.Errorf("SOCKS5h did not delegate DNS")
						}
					}
					if err == nil {
						_, err = conn.Write([]byte{5, 0, 0, 1, 127, 0, 0, 1, 0, 80})
					}
				}
				if err == nil {
					_, err = http.ReadRequest(r)
				}
				if err == nil {
					_, err = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 4\r\nConnection: close\r\n\r\nwire")
				}
				wire <- err
			}()
			port := listener.Addr().(*net.TCPAddr).Port
			target := "http://127.0.0.1/sample"
			if typ == "socks5h" {
				target = "http://unresolvable.invalid/sample"
			}
			probe, err := runProbe(context.Background(), Proxy{Type: typ, Host: "127.0.0.1", Port: &port, Username: "user", Enabled: true}, "password", target, 1, "test")
			if err != nil || !probe.Complete || probe.Bytes != 4 {
				listener.Close()
				t.Fatal("SOCKS probe", probe, err)
			}
			if err = <-wire; err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Run("https", func(t *testing.T) {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Proxy-Authorization") != "Basic "+base64.StdEncoding.EncodeToString([]byte("user:password")) {
				w.WriteHeader(407)
				return
			}
			io.WriteString(w, "tls")
		}))
		defer server.Close()
		bundle := filepath.Join(t.TempDir(), "ca.pem")
		if err := os.WriteFile(bundle, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("CURL_CA_BUNDLE", bundle)
		t.Setenv("SSL_CERT_FILE", bundle)
		port := server.Listener.Addr().(*net.TCPAddr).Port
		probe, err := runProbe(context.Background(), Proxy{Type: "https", Host: "127.0.0.1", Port: &port, Username: "user", Enabled: true}, "password", "http://target.invalid/sample", 1, "test")
		if err != nil || !probe.Complete || probe.Bytes != 3 {
			t.Fatal("HTTPS proxy", probe, err)
		}
	})
	t.Run("github", func(t *testing.T) {
		if _, err := exec.LookPath("git"); err != nil {
			t.Skip("git unavailable")
		}
		seen := make(chan string, 4)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seen <- r.URL.Path
			if strings.Contains(r.URL.Path, "info/refs") {
				w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
				io.WriteString(w, "001e# service=git-upload-pack\n00000000")
				return
			}
			io.WriteString(w, "resource")
		}))
		defer server.Close()
		proxy := Proxy{Type: "github", URL: server.URL, Enabled: true}
		for _, target := range []string{"https://github.com/owner/index.json", "https://github.com/owner/repo.git"} {
			probe, err := runProbe(context.Background(), proxy, "", target, 1, "test")
			if err != nil || !probe.Complete {
				t.Fatal("prefix", probe, err)
			}
			select {
			case value := <-seen:
				if !strings.HasPrefix(value, "/https://github.com/owner/") {
					t.Fatal("prefix not used", value)
				}
			case <-time.After(time.Second):
				t.Fatal("no prefix request")
			}
		}
	})
	t.Run("github-targets", func(t *testing.T) {
		for _, target := range []string{"http://github.com/owner/repo.git", "https://raw.githubusercontent.com/owner/repo.git", "https://github.com:443/owner/repo.git"} {
			if _, err := targets(CheckInput{Mode: "test", Targets: []string{target}}, "github"); !errors.Is(err, ErrInvalid) {
				t.Fatal("unrewritable Git target", target, err)
			}
			probe, err := runProbe(context.Background(), Proxy{Type: "github", URL: "http://127.0.0.1:1", Enabled: true}, "", target, 1, "test")
			if err != nil || probe.Code != "target_invalid" || probe.Reachable {
				t.Fatal("Git target could bypass prefix", probe, err)
			}
		}
	})
}

func TestCheckCipherPreventsUnboundKeyReplacement(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	db, err := store.Open(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	id := "job_" + strings.Repeat("a", 32)
	cipher, err := db.SealSecret("proxy_checks", id, "password", []byte("draft-only-secret"))
	if err != nil {
		t.Fatal(err)
	}
	input, _ := json.Marshal(map[string]any{"cipher": cipher})
	if _, err = db.DB.Exec("INSERT INTO jobs(id,kind,resource_type,status,version,created_at,updated_at,principal,input_json) VALUES(?, 'proxies.check','proxy_check','unknown',?,?,?,'admin',?)", id, strings.Repeat("b", 64), "2026-12-13T00:00:00Z", "2026-12-13T00:00:00Z", string(input)); err != nil {
		t.Fatal(err)
	}
	if _, err = db.DB.Exec("DELETE FROM encryption_metadata"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if err = os.Remove(filepath.Join(root, "secrets", "instance.key")); err != nil {
		t.Fatal(err)
	}
	if replacement, err := store.Open(ctx, root); !errors.Is(err, store.ErrSecretKey) {
		if replacement != nil {
			replacement.Close()
		}
		t.Fatal("draft ciphertext permitted replacement key", err)
	}
	if _, err = os.Stat(filepath.Join(root, "secrets", "instance.key")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("key recreated", err)
	}
}
