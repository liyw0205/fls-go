package proxies

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"fls-go/internal/jobs"
	"fls-go/internal/operations"
)

const CheckKind = "proxies.check"

var checkID = regexp.MustCompile(`^job_[a-f0-9]{32}$`)
var checkVersion = regexp.MustCompile(`^[a-f0-9]{64}$`)

type CheckInput struct {
	Mode     string   `json:"mode"`
	Targets  []string `json:"targets"`
	Revision int64    `json:"revision"`
}
type DraftInput struct {
	CheckInput
	Configuration Input  `json:"configuration"`
	BaseProxyID   string `json:"base_proxy_id"`
}
type CheckSnapshot struct {
	Origin      string `json:"origin"`
	ProxyID     string `json:"proxy_id"`
	Revision    int64  `json:"revision"`
	Name        string `json:"name"`
	Type        string `json:"type"`
	Host        string `json:"host"`
	Port        *int   `json:"port"`
	URL         string `json:"url"`
	Enabled     bool   `json:"enabled"`
	PasswordSet bool   `json:"password_set"`
}
type checkSpec struct {
	Snapshot CheckSnapshot `json:"snapshot"`
	Mode     string        `json:"mode"`
	Targets  []string      `json:"targets"`
	RetryOf  string        `json:"retry_of"`
	Username string        `json:"username,omitempty"`
	Cipher   []byte        `json:"cipher,omitempty"`
}
type Probe struct {
	Target     string `json:"target"`
	Attempt    int    `json:"attempt"`
	Mode       string `json:"mode"`
	HTTPStatus int    `json:"http_status"`
	DurationMS int64  `json:"duration_ms"`
	Bytes      int64  `json:"bytes"`
	Reachable  bool   `json:"reachable"`
	Complete   bool   `json:"complete"`
	Code       string `json:"code"`
}
type CheckResult struct {
	Snapshot CheckSnapshot `json:"snapshot"`
	Mode     string        `json:"mode"`
	RetryOf  string        `json:"retry_of"`
	Items    []Probe       `json:"items"`
}
type Check struct {
	Job      jobs.Job      `json:"job"`
	Snapshot CheckSnapshot `json:"snapshot"`
	Mode     string        `json:"mode"`
	Targets  []string      `json:"targets"`
	RetryOf  string        `json:"retry_of"`
}
type CheckPage struct {
	Items    []Check `json:"items"`
	Page     int     `json:"page"`
	PageSize int     `json:"page_size"`
	Total    int     `json:"total"`
}

func cleanCheck(input CheckInput) (CheckInput, error) {
	if input.Mode == "" {
		input.Mode = "test"
	}
	if input.Mode != "test" && input.Mode != "quality" || len(input.Targets) > 3 {
		return CheckInput{}, ErrInvalid
	}
	result := make([]string, 0, len(input.Targets))
	seen := map[string]bool{}
	for _, raw := range input.Targets {
		u, err := url.Parse(raw)
		if err != nil || !text(raw, 2000, true) || strings.ContainsAny(raw, "\\?#") || u.Scheme != "http" && u.Scheme != "https" || u.User != nil || u.Opaque != "" || u.Hostname() == "" || u.ForceQuery {
			return CheckInput{}, ErrInvalid
		}
		if net.ParseIP(u.Hostname()) == nil && (!hostname.MatchString(u.Hostname()) || strings.Contains(u.Hostname(), "..")) {
			return CheckInput{}, ErrInvalid
		}
		if u.Port() != "" {
			port, err := strconv.Atoi(u.Port())
			if err != nil || port < 1 || port > 65535 {
				return CheckInput{}, ErrInvalid
			}
		}
		u.Host = strings.ToLower(u.Host)
		value := u.String()
		if seen[value] {
			return CheckInput{}, ErrInvalid
		}
		seen[value] = true
		result = append(result, value)
	}
	input.Targets = result
	return input, nil
}

func targets(input CheckInput, typ string) ([]string, error) {
	if len(input.Targets) == 0 {
		input.Targets = []string{"https://www.baidu.com/"}
		if input.Mode == "quality" {
			input.Targets = append(input.Targets, "https://github.com/", "https://raw.githubusercontent.com/")
		}
		if typ == "github" {
			input.Targets = []string{"https://github.com/liyw0205/fls-go/releases/download/v0.1.0-dev.49/SHA256SUMS"}
			if input.Mode == "quality" {
				input.Targets = append(input.Targets, "https://github.com/liyw0205/fls-scripts.git")
			}
		}
	}
	if typ == "github" {
		for _, value := range input.Targets {
			u, _ := url.Parse(value)
			if strings.HasSuffix(u.Path, ".git") && (u.Scheme != "https" || u.Host != "github.com") {
				return nil, ErrInvalid
			}
			switch strings.ToLower(u.Hostname()) {
			case "github.com", "raw.githubusercontent.com", "objects.githubusercontent.com":
			default:
				return nil, ErrInvalid
			}
			if u.Port() != "" && u.Port() != "443" && u.Port() != "80" {
				return nil, ErrInvalid
			}
		}
	}
	return input.Targets, nil
}

func snapshot(proxy Proxy, origin string) CheckSnapshot {
	return CheckSnapshot{Origin: origin, ProxyID: proxy.ID, Revision: proxy.Revision, Name: proxy.Name, Type: proxy.Type, Host: proxy.Host, Port: proxy.Port, URL: proxy.URL, Enabled: proxy.Enabled, PasswordSet: proxy.PasswordSet}
}

func (s *Service) SubmitCheck(ctx context.Context, request operations.Request, queue *jobs.Service, id string, input CheckInput) (jobs.Submission, error) {
	if !resourceID.MatchString(id) || input.Revision < 1 {
		return jobs.Submission{}, ErrInvalid
	}
	input, err := cleanCheck(input)
	if err != nil {
		return jobs.Submission{}, err
	}
	options, _ := json.Marshal(struct {
		CheckInput
		ProxyID string `json:"proxy_id"`
	}{input, id})
	request.Intent = operations.Intent{Kind: CheckKind, ResourceType: "proxy_check", Revisions: map[string]int64{"proxy": input.Revision}, Options: options}
	return queue.SubmitWithAdmission(ctx, request, func(ctx context.Context, tx *sql.Tx, jobID string) (json.RawMessage, *string, error) {
		proxy, _, err := load(ctx, tx, id)
		if err != nil {
			return nil, nil, err
		}
		if proxy.Revision != input.Revision {
			return nil, nil, ErrStale
		}
		urls, err := targets(input, proxy.Type)
		if err != nil {
			return nil, nil, err
		}
		data, err := json.Marshal(checkSpec{Snapshot: snapshot(proxy, "saved"), Mode: input.Mode, Targets: urls})
		return data, &id, err
	})
}

func (s *Service) SubmitDraft(ctx context.Context, request operations.Request, queue *jobs.Service, input DraftInput) (jobs.Submission, error) {
	check, err := cleanCheck(input.CheckInput)
	if err != nil {
		return jobs.Submission{}, err
	}
	configuration, err := normalize(input.Configuration)
	if err != nil || input.BaseProxyID != "" && (!resourceID.MatchString(input.BaseProxyID) || input.Revision < 1) || input.BaseProxyID == "" && input.Revision != 0 {
		return jobs.Submission{}, ErrInvalid
	}
	input.Configuration, input.CheckInput = configuration, check
	urls, err := targets(check, configuration.Type)
	if err != nil {
		return jobs.Submission{}, err
	}
	options, _ := json.Marshal(input)
	request.Intent = operations.Intent{Kind: CheckKind, ResourceType: "proxy_check", Options: options}
	return queue.SubmitWithAdmission(ctx, request, func(ctx context.Context, tx *sql.Tx, jobID string) (json.RawMessage, *string, error) {
		password := ""
		if input.BaseProxyID != "" {
			base, cipher, err := load(ctx, tx, input.BaseProxyID)
			if err != nil {
				return nil, nil, err
			}
			if base.Revision != input.Revision {
				return nil, nil, ErrStale
			}
			if configuration.PasswordMode == "keep" && len(cipher) > 0 {
				plain, err := s.database.OpenSecret("proxies", base.ID, "password", cipher)
				if err != nil {
					return nil, nil, operations.ErrCorrupt
				}
				password = string(plain)
			}
		}
		if configuration.PasswordMode == "replace" {
			password = *configuration.Password
		}
		if configuration.Type == "github" {
			password = ""
		}
		proxy := Proxy{Name: configuration.Name, Type: configuration.Type, Host: configuration.Host, Port: configuration.Port, URL: configuration.URL, Enabled: configuration.Enabled, PasswordSet: password != ""}
		spec := checkSpec{Snapshot: snapshot(proxy, "draft"), Mode: check.Mode, Targets: urls, Username: configuration.Username}
		if password != "" {
			spec.Cipher, err = s.database.SealSecret("proxy_checks", jobID, "password", []byte(password))
			if err != nil {
				return nil, nil, err
			}
		}
		data, err := json.Marshal(spec)
		return data, nil, err
	})
}

func decodeSpec(job jobs.Job) (checkSpec, error) {
	var spec checkSpec
	if job.Kind != CheckKind || job.ResourceType != "proxy_check" || json.Unmarshal(job.Input, &spec) != nil {
		return spec, operations.ErrCorrupt
	}
	input, err := cleanCheck(CheckInput{Mode: spec.Mode, Targets: spec.Targets})
	if err != nil || input.Mode != spec.Mode || len(input.Targets) == 0 || spec.Snapshot.Origin != "saved" && spec.Snapshot.Origin != "draft" {
		return spec, operations.ErrCorrupt
	}
	if _, err := targets(input, spec.Snapshot.Type); err != nil {
		return spec, operations.ErrCorrupt
	}
	if _, err := normalize(Input{Name: spec.Snapshot.Name, Type: spec.Snapshot.Type, Host: spec.Snapshot.Host, Port: spec.Snapshot.Port, URL: spec.Snapshot.URL, Username: spec.Username}); err != nil || spec.Snapshot.Type == "github" && spec.Snapshot.PasswordSet {
		return spec, operations.ErrCorrupt
	}
	if spec.Snapshot.Origin == "saved" && (!resourceID.MatchString(spec.Snapshot.ProxyID) || spec.Snapshot.Revision < 1 || job.ResourceID == nil || *job.ResourceID != spec.Snapshot.ProxyID || len(spec.Cipher) > 0 || spec.Username != "") {
		return spec, operations.ErrCorrupt
	}
	if spec.Snapshot.Origin == "draft" && (spec.Snapshot.ProxyID != "" || spec.Snapshot.Revision != 0 || job.ResourceID != nil || spec.Snapshot.PasswordSet != (len(spec.Cipher) > 0)) {
		return spec, operations.ErrCorrupt
	}
	if spec.RetryOf != "" && !checkID.MatchString(spec.RetryOf) {
		return spec, operations.ErrCorrupt
	}
	return spec, nil
}

func (s *Service) GetCheck(ctx context.Context, queue *jobs.Service, principal, id string) (Check, error) {
	if !checkID.MatchString(id) {
		return Check{}, ErrInvalid
	}
	job, err := queue.Get(ctx, principal, id)
	if err != nil {
		return Check{}, err
	}
	spec, err := decodeSpec(job)
	if err != nil {
		return Check{}, err
	}
	return Check{Job: job, Snapshot: spec.Snapshot, Mode: spec.Mode, Targets: spec.Targets, RetryOf: spec.RetryOf}, nil
}

func (s *Service) ListChecks(ctx context.Context, queue *jobs.Service, principal string, page, size int) (CheckPage, error) {
	result, err := queue.List(ctx, principal, CheckKind, "", page, size)
	if err != nil {
		return CheckPage{}, err
	}
	response := CheckPage{Items: []Check{}, Page: result.Page, PageSize: result.PageSize, Total: result.Total}
	for _, job := range result.Items {
		spec, err := decodeSpec(job)
		if err != nil {
			return CheckPage{}, err
		}
		response.Items = append(response.Items, Check{Job: job, Snapshot: spec.Snapshot, Mode: spec.Mode, Targets: spec.Targets, RetryOf: spec.RetryOf})
	}
	return response, nil
}

func (s *Service) RetryCheck(ctx context.Context, request operations.Request, queue *jobs.Service, id, version string, revision int64) (jobs.Submission, error) {
	if !checkID.MatchString(id) || !checkVersion.MatchString(version) {
		return jobs.Submission{}, ErrInvalid
	}
	options, _ := json.Marshal(map[string]any{"retry_of": id, "proxy_revision": revision})
	request.Intent = operations.Intent{Kind: CheckKind, ResourceType: "proxy_check", Versions: map[string]string{"job": version}, Options: options}
	return queue.SubmitWithAdmission(ctx, request, func(ctx context.Context, tx *sql.Tx, jobID string) (json.RawMessage, *string, error) {
		job, err := queue.GetTx(ctx, tx, request.Principal, id)
		if err != nil {
			return nil, nil, err
		}
		if job.Version != version {
			return nil, nil, operations.ErrStale
		}
		switch job.Status {
		case "succeeded", "failed", "partial", "cancelled", "unknown":
		default:
			return nil, nil, operations.ErrTransition
		}
		spec, err := decodeSpec(job)
		if err != nil {
			return nil, nil, err
		}
		var resourceID *string
		if spec.Snapshot.Origin == "saved" {
			if revision < 1 {
				return nil, nil, ErrInvalid
			}
			proxy, _, err := load(ctx, tx, spec.Snapshot.ProxyID)
			if err != nil {
				return nil, nil, err
			}
			if proxy.Revision != revision {
				return nil, nil, ErrStale
			}
			if _, err := targets(CheckInput{Mode: spec.Mode, Targets: spec.Targets}, proxy.Type); err != nil {
				return nil, nil, err
			}
			spec.Snapshot = snapshot(proxy, "saved")
			resourceID = &spec.Snapshot.ProxyID
		} else {
			if revision != 0 {
				return nil, nil, ErrInvalid
			}
			if len(spec.Cipher) > 0 {
				plain, err := s.database.OpenSecret("proxy_checks", id, "password", spec.Cipher)
				if err != nil {
					return nil, nil, operations.ErrCorrupt
				}
				spec.Cipher, err = s.database.SealSecret("proxy_checks", jobID, "password", plain)
				if err != nil {
					return nil, nil, err
				}
			}
		}
		spec.RetryOf = id
		data, err := json.Marshal(spec)
		return data, resourceID, err
	})
}

func (s *Service) CheckHandler(ctx context.Context, job jobs.Job, progress jobs.Progress) (operations.Change, error) {
	spec, err := decodeSpec(job)
	if err != nil {
		return operations.Change{}, err
	}
	result := CheckResult{Snapshot: spec.Snapshot, Mode: spec.Mode, RetryOf: spec.RetryOf, Items: []Probe{}}
	finish := func(state, code string) (operations.Change, error) {
		data, err := json.Marshal(result)
		return operations.Change{State: state, Code: code, Result: data}, err
	}
	proxy := Proxy{ID: spec.Snapshot.ProxyID, Name: spec.Snapshot.Name, Type: spec.Snapshot.Type, Host: spec.Snapshot.Host, Port: spec.Snapshot.Port, URL: spec.Snapshot.URL, Enabled: spec.Snapshot.Enabled, Revision: spec.Snapshot.Revision, Username: spec.Username}
	password := ""
	if spec.Snapshot.Origin == "saved" {
		tx, err := s.database.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			return operations.Change{}, err
		}
		current, cipher, readErr := load(ctx, tx, proxy.ID)
		if errors.Is(readErr, operations.ErrNotFound) {
			tx.Rollback()
			return finish("failed", "proxy_missing")
		}
		if readErr != nil {
			tx.Rollback()
			return operations.Change{}, readErr
		}
		if current.Revision != proxy.Revision {
			tx.Rollback()
			return finish("failed", "proxy_changed")
		}
		left, _ := json.Marshal(snapshot(current, "saved"))
		right, _ := json.Marshal(spec.Snapshot)
		if string(left) != string(right) {
			tx.Rollback()
			return operations.Change{}, operations.ErrCorrupt
		}
		proxy = current
		if len(cipher) > 0 {
			plain, err := s.database.OpenSecret("proxies", proxy.ID, "password", cipher)
			if err != nil {
				tx.Rollback()
				return finish("failed", "secret_unavailable")
			}
			password = string(plain)
		}
		if err := tx.Commit(); err != nil {
			return operations.Change{}, err
		}
	} else if len(spec.Cipher) > 0 {
		plain, err := s.database.OpenSecret("proxy_checks", job.ID, "password", spec.Cipher)
		if err != nil {
			return finish("failed", "secret_unavailable")
		}
		password = string(plain)
	}
	if !utf8.ValidString(password) || len(password) > 16384 || strings.ContainsRune(password, 0) {
		return finish("failed", "secret_unavailable")
	}
	attempts := 1
	if spec.Mode == "quality" {
		attempts = 3
	}
	succeeded := 0
	for _, target := range spec.Targets {
		for attempt := 1; attempt <= attempts; attempt++ {
			if ctx.Err() != nil {
				return finish("cancelled", "check_cancelled")
			}
			probe, err := runProbe(ctx, proxy, password, target, attempt, spec.Mode)
			if err != nil {
				return operations.Change{}, err
			}
			result.Items = append(result.Items, probe)
			if probe.Complete {
				succeeded++
			}
			data, _ := json.Marshal(result)
			if err := progress(data); err != nil {
				if ctx.Err() != nil {
					return finish("cancelled", "check_cancelled")
				}
				return operations.Change{}, err
			}
		}
	}
	if ctx.Err() != nil {
		return finish("cancelled", "check_cancelled")
	}
	if succeeded == len(result.Items) {
		return finish("succeeded", "")
	}
	if succeeded > 0 {
		return finish("partial", "check_partial")
	}
	return finish("failed", "check_failed")
}
