package manager

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"fls-go/internal/releasearchive"
)

const (
	githubAPI = "https://api.github.com"
	githubWeb = "https://github.com"
)

var repositoryPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

type onlineRelease struct {
	TagName    string `json:"tag_name"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
	Assets     []struct {
		Name  string `json:"name"`
		Size  int64  `json:"size"`
		State string `json:"state"`
	} `json:"assets"`
}

func validRepository(value string) bool {
	if len(value) > 201 || !repositoryPattern.MatchString(value) {
		return false
	}
	for _, part := range strings.Split(value, "/") {
		if part == "." || part == ".." {
			return false
		}
	}
	return true
}

func prepareOnlineOptions(options Options, host string) (Options, func(), error) {
	return prepareOnlineOptionsWith(options, host, githubClient(), githubAPI, githubWeb)
}

func githubClient() *http.Client {
	return &http.Client{
		Timeout: 3 * time.Minute,
		CheckRedirect: func(request *http.Request, via []*http.Request) error {
			if len(via) >= 5 || request.URL.Scheme != "https" || request.URL.User != nil || request.URL.Port() != "" && request.URL.Port() != "443" {
				return errors.New("release redirect is not allowed")
			}
			switch strings.ToLower(request.URL.Hostname()) {
			case "github.com", "release-assets.githubusercontent.com", "objects.githubusercontent.com":
				return nil
			default:
				return errors.New("release redirect host is not allowed")
			}
		},
	}
}

func prepareOnlineOptionsWith(options Options, host string, client *http.Client, apiBase, webBase string) (Options, func(), error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	channel := options.Channel
	if channel == "" {
		channel = "stable"
	}
	release, err := findOnlineRelease(ctx, client, apiBase, options.Repo, options.Version, channel)
	if err != nil {
		return options, nil, err
	}
	version := strings.TrimPrefix(release.TagName, "v")
	target, extension, err := releaseTarget(host)
	if err != nil {
		return options, nil, err
	}
	archiveName := "fls-go_" + version + "_" + target + "." + extension
	archiveSize, archiveOK := uploadedAssetSize(release, archiveName, releasearchive.MaxArchive)
	sumsSize, sumsOK := uploadedAssetSize(release, "SHA256SUMS", 1<<20)
	if !archiveOK || !sumsOK {
		return options, nil, errors.New("selected release is missing a complete platform archive or SHA256SUMS")
	}
	archiveURL := webBase + "/" + options.Repo + "/releases/download/" + url.PathEscape(release.TagName) + "/" + url.PathEscape(archiveName)
	sumsURL := webBase + "/" + options.Repo + "/releases/download/" + url.PathEscape(release.TagName) + "/SHA256SUMS"
	archive, err := downloadReleaseFile(ctx, client, archiveURL, releasearchive.MaxArchive)
	if err != nil {
		return options, nil, fmt.Errorf("download release archive: %w", err)
	}
	if int64(len(archive)) != archiveSize {
		return options, nil, errors.New("release archive size differs from its published metadata")
	}
	sums, err := downloadReleaseFile(ctx, client, sumsURL, 1<<20)
	if err != nil {
		return options, nil, fmt.Errorf("download release checksums: %w", err)
	}
	if int64(len(sums)) != sumsSize {
		return options, nil, errors.New("release checksum size differs from its published metadata")
	}

	directory, err := os.MkdirTemp("", "fls-go-release-")
	if err != nil {
		return options, nil, err
	}
	if err := os.Chmod(directory, 0700); err != nil {
		_ = os.RemoveAll(directory)
		return options, nil, err
	}
	archivePath := filepath.Join(directory, archiveName)
	sumsPath := filepath.Join(directory, "SHA256SUMS")
	if err := writePrivateFile(archivePath, archive); err != nil {
		_ = os.RemoveAll(directory)
		return options, nil, err
	}
	if err := writePrivateFile(sumsPath, sums); err != nil {
		_ = os.RemoveAll(directory)
		return options, nil, err
	}
	options.Archive = archivePath
	options.Checksums = sumsPath
	options.Repo, options.Version, options.Channel = "", "", ""
	return options, func() { _ = os.RemoveAll(directory) }, nil
}

func findOnlineRelease(ctx context.Context, client *http.Client, apiBase, repository, version, channel string) (onlineRelease, error) {
	if !validRepository(repository) {
		return onlineRelease{}, errors.New("repository must be a GitHub owner/repository")
	}
	if channel != "stable" && channel != "prerelease" {
		return onlineRelease{}, errors.New("release channel must be stable or prerelease")
	}
	if version != "" {
		release, err := getRelease(ctx, client, apiBase+"/repos/"+repository+"/releases/tags/"+url.PathEscape("v"+version))
		if err != nil {
			return onlineRelease{}, err
		}
		if err := validateRelease(release, version, channel); err != nil {
			return onlineRelease{}, err
		}
		return release, nil
	}

	var selected onlineRelease
	selectedVersion := ""
	for page := 1; page <= 20; page++ {
		endpoint := fmt.Sprintf("%s/repos/%s/releases?per_page=100&page=%d", apiBase, repository, page)
		var releases []onlineRelease
		if err := getJSON(ctx, client, endpoint, 8<<20, &releases); err != nil {
			return onlineRelease{}, err
		}
		for _, release := range releases {
			if release.Draft {
				continue
			}
			candidate := strings.TrimPrefix(release.TagName, "v")
			if validateRelease(release, candidate, channel) != nil {
				continue
			}
			if selectedVersion == "" || newerVersion(candidate, selectedVersion) {
				selected, selectedVersion = release, candidate
			}
		}
		if len(releases) < 100 {
			break
		}
		if page == 20 {
			return onlineRelease{}, errors.New("release history exceeds the bounded search window")
		}
	}
	if selectedVersion == "" {
		return onlineRelease{}, errors.New("no matching public release was found")
	}
	return selected, nil
}

func validateRelease(release onlineRelease, version, channel string) error {
	if release.Draft || len(version) > 80 || !versionPattern.MatchString(version) || release.TagName != "v"+version {
		return errors.New("release tag is invalid")
	}
	match := versionPattern.FindStringSubmatch(version)
	prerelease := match[5] != ""
	if prerelease != release.Prerelease || (channel == "stable") == prerelease {
		return errors.New("release does not match the requested channel")
	}
	return nil
}

func releaseTarget(host string) (string, string, error) {
	switch {
	case strings.HasPrefix(host, "windows_"):
		return host, "zip", nil
	case host == "android_arm64":
		return "termux_arm64", "tar.gz", nil
	case strings.HasPrefix(host, "linux_"):
		return host, "tar.gz", nil
	default:
		return "", "", fail(4, "unsupported", "online releases are unavailable for this platform")
	}
}

func uploadedAssetSize(release onlineRelease, name string, maximum int64) (int64, bool) {
	count := 0
	var size int64
	for _, asset := range release.Assets {
		if asset.Name != name {
			continue
		}
		count++
		if asset.State != "uploaded" || asset.Size <= 0 || asset.Size > maximum {
			return 0, false
		}
		size = asset.Size
	}
	return size, count == 1
}

func getRelease(ctx context.Context, client *http.Client, endpoint string) (onlineRelease, error) {
	var release onlineRelease
	if err := getJSON(ctx, client, endpoint, 8<<20, &release); err != nil {
		return onlineRelease{}, err
	}
	return release, nil
}

func getJSON(ctx context.Context, client *http.Client, endpoint string, maximum int64, target any) error {
	data, err := requestBytes(ctx, client, endpoint, maximum)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(target); err != nil {
		return errors.New("release service returned invalid JSON")
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("release service returned trailing JSON data")
	}
	return nil
}

func downloadReleaseFile(ctx context.Context, client *http.Client, endpoint string, maximum int64) ([]byte, error) {
	return requestBytes(ctx, client, endpoint, maximum)
}

func requestBytes(ctx context.Context, client *http.Client, endpoint string, maximum int64) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("User-Agent", "fls-goctl")
	request.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("release service returned HTTP %d", response.StatusCode)
	}
	if response.ContentLength > maximum {
		return nil, errors.New("release response exceeds size limit")
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maximum+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maximum {
		return nil, errors.New("release response exceeds size limit")
	}
	return data, nil
}

func writePrivateFile(path string, data []byte) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(data)
	syncErr := file.Sync()
	closeErr := file.Close()
	return errors.Join(writeErr, syncErr, closeErr)
}
