package manager

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (roundTrip roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return roundTrip(request)
}

func TestOnlineReleaseSelectionDownloadsAndVerifiesPackage(t *testing.T) {
	f := buildFixtures(t)
	archive, err := os.ReadFile(f.archive)
	if err != nil {
		t.Fatal(err)
	}
	sums, err := os.ReadFile(f.sums)
	if err != nil {
		t.Fatal(err)
	}
	archiveName := filepath.Base(f.archive)
	release := map[string]any{
		"tag_name":   f.second.Manifest.Tag,
		"draft":      false,
		"prerelease": true,
		"assets": []map[string]any{
			{"name": archiveName, "size": len(archive), "state": "uploaded"},
			{"name": "SHA256SUMS", "size": len(sums), "state": "uploaded"},
		},
	}
	releaseJSON, err := json.Marshal([]any{release})
	if err != nil {
		t.Fatal(err)
	}
	responses := map[string][]byte{
		"https://api.github.com/repos/fixture/fls-go/releases?per_page=100&page=1":                         releaseJSON,
		"https://github.com/fixture/fls-go/releases/download/" + f.second.Manifest.Tag + "/" + archiveName: archive,
		"https://github.com/fixture/fls-go/releases/download/" + f.second.Manifest.Tag + "/SHA256SUMS":     sums,
	}
	client := githubClient()
	client.Transport = roundTripFunc(func(request *http.Request) (*http.Response, error) {
		body, ok := responses[request.URL.String()]
		if !ok {
			return nil, os.ErrNotExist
		}
		return &http.Response{
			StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(body)),
			ContentLength: int64(len(body)), Request: request,
		}, nil
	})

	options := Options{Action: "update", Repo: "fixture/fls-go", Channel: "prerelease", NoStart: true, Yes: true}
	resolved, cleanup, err := prepareOnlineOptionsWith(options, f.host, client, githubAPI, githubWeb)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if resolved.Repo != "" || resolved.Channel != "" || resolved.Version != "" {
		t.Fatalf("online selectors leaked into offline transaction: %+v", resolved)
	}
	info, err := os.Stat(filepath.Dir(resolved.Archive))
	if err != nil || info.Mode().Perm()&0077 != 0 {
		t.Fatalf("download directory is not private: mode=%v err=%v", info, err)
	}
	pkg, err := loadPackage(resolved, f.host)
	if err != nil || pkg.Manifest.Version != f.second.Manifest.Version {
		t.Fatalf("downloaded package did not pass normal package validation: %v", err)
	}

	corrupt := append([]byte(nil), archive...)
	corrupt[len(corrupt)/2] ^= 0xff
	responses["https://github.com/fixture/fls-go/releases/download/"+f.second.Manifest.Tag+"/"+archiveName] = corrupt
	resolved, cleanup, err = prepareOnlineOptionsWith(options, f.host, client, githubAPI, githubWeb)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if _, err := loadPackage(resolved, f.host); err == nil {
		t.Fatal("modified online archive passed the published SHA256SUMS")
	}
}

func TestOnlineReleaseRequiresChannelAndRedirectBounds(t *testing.T) {
	release := onlineRelease{TagName: "v1.2.3-dev.1", Prerelease: true}
	if err := validateRelease(release, "1.2.3-dev.1", "stable"); err == nil {
		t.Fatal("accepted a prerelease under the stable channel")
	}
	if err := validateRelease(release, "1.2.3-dev.1", "prerelease"); err != nil {
		t.Fatal("rejected a prerelease under the prerelease channel:", err)
	}
	if !validRepository("fixture/fls-go") || validRepository("https://github.com/fixture/fls-go") || validRepository("fixture/../fls-go") {
		t.Fatal("repository validation accepted a non-owner/repository input")
	}
	checkRedirect := githubClient().CheckRedirect
	for _, raw := range []string{"https://github.com/fixture/fls-go", "https://release-assets.githubusercontent.com:443/download/asset"} {
		parsed, _ := url.Parse(raw)
		if err := checkRedirect(&http.Request{URL: parsed}, nil); err != nil {
			t.Fatalf("rejected allowed release redirect %q: %v", raw, err)
		}
	}
	for _, raw := range []string{"http://github.com/fixture/fls-go", "https://github.com:444/fixture/fls-go", "https://attacker.invalid/asset"} {
		parsed, _ := url.Parse(raw)
		if err := checkRedirect(&http.Request{URL: parsed}, nil); err == nil {
			t.Fatalf("accepted unsafe release redirect %q", raw)
		}
	}
}
