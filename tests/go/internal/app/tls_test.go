package app

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/net/http2"
)

type testCert struct {
	CertPath string
	KeyPath  string
	Pool     *x509.CertPool
}

// writeTLSTestCert writes a self-signed certificate for 127.0.0.1 plus its key.
// notBefore/notAfter set the validity window and keyMode the key file permissions.
func writeTLSTestCert(t *testing.T, notBefore, notAfter time.Time, keyMode os.FileMode) testCert {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		t.Fatal(err)
	}
	template := x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "fls-go test"},
		NotBefore:             notBefore,
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	directory := t.TempDir()
	certPath := filepath.Join(directory, "panel.crt")
	keyPath := filepath.Join(directory, "panel.key")
	if err := os.WriteFile(certPath, certPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, keyPEM, keyMode); err != nil {
		t.Fatal(err)
	}
	// The umask may strip bits from the requested mode; the fixture needs exact permissions.
	if err := os.Chmod(keyPath, keyMode); err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(certPEM) {
		t.Fatal("pool rejected certificate")
	}
	return testCert{CertPath: certPath, KeyPath: keyPath, Pool: pool}
}

func newTLSTestCert(t *testing.T, notBefore, notAfter time.Time) testCert {
	t.Helper()
	return writeTLSTestCert(t, notBefore, notAfter, 0o600)
}

func unixModesEnforced() bool {
	return runtime.GOOS == "linux" || runtime.GOOS == "android"
}

func TestTLSConfigMaterial(t *testing.T) {
	if loaded, err := (Config{}).tlsConfig(); loaded != nil || err != nil {
		t.Fatalf("no TLS material must stay plain HTTP: %v %v", loaded, err)
	}

	valid := time.Now().Add(-time.Hour)
	good := newTLSTestCert(t, valid, valid.Add(48*time.Hour))
	loaded, err := (Config{TLSCert: good.CertPath, TLSKey: good.KeyPath}).tlsConfig()
	if err != nil || loaded == nil {
		t.Fatalf("valid pair rejected: %v", err)
	}
	if loaded.MinVersion != tls.VersionTLS12 || len(loaded.Certificates) != 1 {
		t.Fatalf("unexpected TLS settings: %+v", loaded)
	}
	if len(loaded.NextProtos) != 2 || loaded.NextProtos[0] != "h2" || loaded.NextProtos[1] != "http/1.1" {
		t.Fatalf("unexpected ALPN: %v", loaded.NextProtos)
	}

	expired := newTLSTestCert(t, valid.Add(-24*time.Hour), valid)
	if _, err := (Config{TLSCert: expired.CertPath, TLSKey: expired.KeyPath}).tlsConfig(); err == nil {
		t.Fatal("expired certificate accepted")
	}
	pending := newTLSTestCert(t, time.Now().Add(time.Hour), time.Now().Add(2*time.Hour))
	if _, err := (Config{TLSCert: pending.CertPath, TLSKey: pending.KeyPath}).tlsConfig(); err == nil {
		t.Fatal("not-yet-valid certificate accepted")
	}

	mismatch := newTLSTestCert(t, valid, valid.Add(48*time.Hour))
	if _, err := (Config{TLSCert: good.CertPath, TLSKey: mismatch.KeyPath}).tlsConfig(); err == nil {
		t.Fatal("mismatched certificate/key pair accepted")
	}
	if _, err := (Config{TLSCert: good.CertPath, TLSKey: filepath.Join(filepath.Dir(good.KeyPath), "missing.key")}).tlsConfig(); err == nil {
		t.Fatal("missing key accepted")
	}

	if unixModesEnforced() {
		world := writeTLSTestCert(t, valid, valid.Add(48*time.Hour), 0o644)
		if _, err := (Config{TLSCert: world.CertPath, TLSKey: world.KeyPath}).tlsConfig(); err == nil {
			t.Fatal("group/other-readable key accepted")
		}
		strict := writeTLSTestCert(t, valid, valid.Add(48*time.Hour), 0o400)
		if _, err := (Config{TLSCert: strict.CertPath, TLSKey: strict.KeyPath}).tlsConfig(); err != nil {
			t.Fatalf("0400 key rejected: %v", err)
		}
		if os.Getuid() == 0 {
			foreign := newTLSTestCert(t, valid, valid.Add(48*time.Hour))
			if err := os.Chown(foreign.KeyPath, 65534, -1); err != nil {
				t.Skipf("cannot chown in this environment: %v", err)
			}
			if err := os.Chmod(foreign.KeyPath, 0o600); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(foreign.KeyPath)
			if err != nil {
				t.Fatal(err)
			}
			if stat, ok := info.Sys().(*syscall.Stat_t); ok && int(stat.Uid) == os.Getuid() {
				t.Skip("chown to another uid is not effective in this environment")
			}
			if _, err := (Config{TLSCert: foreign.CertPath, TLSKey: foreign.KeyPath}).tlsConfig(); err == nil {
				t.Fatal("key owned by another uid accepted")
			}
		}
	}
}

func TestTLSFlagsPairing(t *testing.T) {
	root := t.TempDir()
	t.Setenv("FLS_GO_DATA_DIR", root)
	t.Setenv("FLS_GO_LISTEN", "")
	cert := newTLSTestCert(t, time.Now().Add(-time.Hour), time.Now().Add(24*time.Hour))
	if _, err := ParseConfig([]string{"--tls-cert", cert.CertPath}); err == nil {
		t.Fatal("--tls-cert without --tls-key accepted")
	}
	if _, err := ParseConfig([]string{"--tls-key", cert.KeyPath}); err == nil {
		t.Fatal("--tls-key without --tls-cert accepted")
	}
	cfg, err := ParseConfig([]string{"--tls-cert", cert.CertPath, "--tls-key", cert.KeyPath})
	if err != nil || cfg.TLSCert != cert.CertPath || cfg.TLSKey != cert.KeyPath {
		t.Fatalf("paired flags lost: %+v %v", cfg, err)
	}
}

func TestServeHTTPS(t *testing.T) {
	if !unixModesEnforced() {
		t.Skip("certificate fixture targets the supported unix servers")
	}
	cert := newTLSTestCert(t, time.Now().Add(-time.Hour), time.Now().Add(24*time.Hour))
	directory := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan string, 1)
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Config{ManualSetup: true, Listen: "127.0.0.1:0", DataDir: directory, TLSCert: cert.CertPath, TLSKey: cert.KeyPath}, slog.New(slog.NewJSONHandler(addressLog{ready}, nil)))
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
	case err := <-done:
		t.Fatalf("startup failed: %v", err)
	case <-time.After(15 * time.Second):
		t.Fatal("startup timeout")
	}

	transport := &http.Transport{Proxy: nil, TLSClientConfig: &tls.Config{RootCAs: cert.Pool}}
	// Go 1.24 removed the implicit client-side HTTP/2 wiring as well.
	if err := http2.ConfigureTransport(transport); err != nil {
		t.Fatal(err)
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Timeout: 10 * time.Second, Transport: transport}
	health, err := client.Get("https://" + address + "/api/v1/health")
	if err != nil {
		t.Fatalf("HTTPS health failed: %v", err)
	}
	body, _ := io.ReadAll(health.Body)
	health.Body.Close()
	if health.StatusCode != 200 || health.ProtoMajor != 2 {
		t.Fatalf("expected HTTP/2 health, got %s %d: %s", health.Proto, health.StatusCode, body)
	}

	// The same port refuses plain HTTP with Go's canonical 400; TLS termination really happened.
	plain := &http.Client{Timeout: 5 * time.Second}
	response, err := plain.Get("http://" + address + "/api/v1/health")
	if err == nil {
		defer response.Body.Close()
	}
	if err == nil && response.StatusCode != http.StatusBadRequest {
		t.Fatalf("plain HTTP on a TLS listener returned %d", response.StatusCode)
	}

	classicTransport := &http.Transport{Proxy: nil, TLSClientConfig: &tls.Config{RootCAs: cert.Pool, NextProtos: []string{"http/1.1"}}}
	defer classicTransport.CloseIdleConnections()
	classic := &http.Client{Timeout: 10 * time.Second, Transport: classicTransport}
	rootResponse, err := classic.Get("https://" + address + "/")
	if err != nil {
		t.Fatal(err)
	}
	rootResponse.Body.Close()
	if rootResponse.ProtoMajor != 1 || rootResponse.ProtoMinor != 1 {
		t.Fatalf("negotiated %s on an http/1.1-only client", rootResponse.Proto)
	}

	post := func(c *http.Client, path, payload string) (*http.Response, error) {
		request, err := http.NewRequest("POST", "https://"+address+path, strings.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Origin", "https://"+address)
		return c.Do(request)
	}
	setup, err := post(client, "/api/v1/auth/setup", `{"username":"admin","password":"12345678"}`)
	if err != nil {
		t.Fatal(err)
	}
	setup.Body.Close()
	if setup.StatusCode != http.StatusCreated {
		t.Fatalf("setup over TLS: %d", setup.StatusCode)
	}
	login, err := post(client, "/api/v1/auth/login", `{"username":"admin","password":"12345678","mode":"cookie"}`)
	if err != nil {
		t.Fatal(err)
	}
	login.Body.Close()
	if login.StatusCode != http.StatusOK {
		t.Fatalf("login over TLS: %d", login.StatusCode)
	}
	sessionCookie := false
	for _, cookie := range login.Cookies() {
		if cookie.Name != "fls_session" {
			continue
		}
		sessionCookie = true
		if !cookie.Secure || !cookie.HttpOnly {
			t.Fatalf("TLS session cookie lost flags: %v", cookie)
		}
	}
	if !sessionCookie {
		t.Fatalf("no session cookie in %v", login.Cookies())
	}
}
