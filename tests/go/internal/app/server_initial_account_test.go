package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"fls-go/internal/auth"
)

func TestFirstStartGeneratesInitialAccountAndForcesPasswordChangeOnPublicBind(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan string, 1)
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Config{Listen: "0.0.0.0:0", DataDir: dir}, slog.New(slog.NewJSONHandler(addressLog{ready}, nil)))
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	var address string
	select {
	case address = <-ready:
	case <-time.After(10 * time.Second):
		t.Fatal("startup timeout")
	}
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		t.Fatal(err)
	}
	origin := "http://127.0.0.1:" + port

	raw, err := os.ReadFile(filepath.Join(dir, auth.InitialCredentialsFileName))
	if err != nil {
		t.Fatal("expected initial credentials file:", err)
	}
	info, _ := os.Stat(filepath.Join(dir, auth.InitialCredentialsFileName))
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("initial credentials file mode = %v, want 0600", info.Mode().Perm())
	}
	var saved struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.Unmarshal(raw, &saved); err != nil || saved.Username != "admin" || !auth.ValidPassword(saved.Password) {
		t.Fatalf("invalid saved credentials: %s", raw)
	}

	// Login from a non-loopback simulated request without using /auth/setup.
	client := &http.Client{Timeout: 10 * time.Second}
	loginReq, _ := http.NewRequest("POST", origin+"/api/v1/auth/login", strings.NewReader(`{"username":"`+saved.Username+`","password":"`+saved.Password+`","mode":"bearer","remember":false}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginReq.Header.Set("Origin", origin)
	resp, err := client.Do(loginReq)
	if err != nil {
		t.Fatal(err)
	}
	bodyBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login with generated password failed: status=%d body=%s", resp.StatusCode, bodyBytes)
	}
	var loginBody struct {
		Data struct {
			Session auth.Session `json:"session"`
		} `json:"data"`
	}
	if err := json.Unmarshal(bodyBytes, &loginBody); err != nil {
		t.Fatal(err)
	}
	if !loginBody.Data.Session.MustChangePassword {
		t.Fatal("expected must_change_password=true on generated initial password")
	}

	// Read account revision via authenticated endpoint and rotate password.

	// Use cookie session for CSRF-protected password rotation.
	jar := &cookieJar{values: map[string]string{}}
	cookieClient := &http.Client{Timeout: 10 * time.Second, Jar: jar}
	req, _ := http.NewRequest("POST", origin+"/api/v1/auth/login", strings.NewReader(`{"username":"admin","password":"`+saved.Password+`","mode":"cookie","remember":false}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", origin)
	r2, err := cookieClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	r2body, _ := io.ReadAll(r2.Body)
	r2.Body.Close()
	var cookieLogin struct {
		Data struct {
			Session auth.Session `json:"session"`
		} `json:"data"`
	}
	if err := json.Unmarshal(r2body, &cookieLogin); err != nil || r2.StatusCode != http.StatusOK {
		t.Fatalf("cookie login failed: %d %s", r2.StatusCode, r2body)
	}
	csrf := cookieLogin.Data.Session.CSRFToken

	getJSON := func(path string) (int, []byte) {
		req, _ := http.NewRequest("GET", origin+path, nil)
		req.Header.Set("Origin", origin)
		resp, err := cookieClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, b
	}
	_, stateBytes := getJSON("/api/v1/settings/auth")
	var stateBody struct {
		Data struct {
			Revision int64 `json:"revision"`
		} `json:"data"`
	}
	if err := json.Unmarshal(stateBytes, &stateBody); err != nil || stateBody.Data.Revision == 0 {
		t.Fatalf("read auth state failed: %s", stateBytes)
	}
	newPass := "NewFlsPassword2026"
	rotateBody := fmt.Sprintf(`{"current_password":%q,"new_password":%q,"revision":%d}`, saved.Password, newPass, stateBody.Data.Revision)
	req, _ = http.NewRequest("POST", origin+"/api/v1/settings/password", strings.NewReader(rotateBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", origin)
	req.Header.Set("X-CSRF-Token", csrf)
	rr, err := cookieClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	rb, _ := io.ReadAll(rr.Body)
	rr.Body.Close()
	if rr.StatusCode != http.StatusOK {
		t.Fatalf("password rotation failed: %d %s", rr.StatusCode, rb)
	}
	stOld, _ := getJSON("/api/v1/auth/session")
	if stOld != http.StatusUnauthorized {
		t.Fatalf("expected old session revoked after rotation, got %d", stOld)
	}
	r3, _ := http.NewRequest("POST", origin+"/api/v1/auth/login", strings.NewReader(`{"username":"admin","password":"`+newPass+`","mode":"bearer","remember":false}`))
	r3.Header.Set("Content-Type", "application/json")
	r3.Header.Set("Origin", origin)
	rr3, err := client.Do(r3)
	if err != nil {
		t.Fatal(err)
	}
	b3, _ := io.ReadAll(rr3.Body)
	rr3.Body.Close()
	if rr3.StatusCode != http.StatusOK || strings.Contains(string(b3), `"must_change_password":true`) {
		t.Fatalf("login with new password failed or still asks for password change: %d %s", rr3.StatusCode, b3)
	}
	if _, err := os.Stat(filepath.Join(dir, auth.InitialCredentialsFileName)); !os.IsNotExist(err) {
		t.Fatal("initial credentials file was not removed after password rotation")
	}
}

func tokenUnusedPlaceholder() string { return "" }

type cookieJar struct {
	values map[string]string
	mu     sync.Mutex
}

func (j *cookieJar) SetCookies(u *url.URL, cookies []*http.Cookie) {
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, c := range cookies {
		if c.MaxAge < 0 {
			delete(j.values, c.Name)
		} else {
			j.values[c.Name] = c.Value
		}
	}
}
func (j *cookieJar) Cookies(u *url.URL) []*http.Cookie {
	j.mu.Lock()
	defer j.mu.Unlock()
	var out []*http.Cookie
	for k, v := range j.values {
		out = append(out, &http.Cookie{Name: k, Value: v})
	}
	return out
}
