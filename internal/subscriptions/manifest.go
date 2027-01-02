package subscriptions

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"fls-go/internal/dependencies"
	"fls-go/internal/jobs"
	"fls-go/internal/operations"
)

const ManifestKind = dependencies.ManifestKind

var (
	ErrManifestChanged   = errors.New("manifest or runtime changed")
	ErrManifestInstalled = errors.New("manifest already installed")
	ErrInstallActive     = dependencies.ErrInstallActive
)

type manifestInstaller = dependencies.Service

type ManifestInput struct {
	Path        string `json:"path"`
	Digest      string `json:"digest"`
	Environment string `json:"environment"`
	Confirmed   bool   `json:"confirmed"`
}

type manifestRequest struct {
	SubscriptionID string `json:"subscription_id"`
	ManifestInput
}

type ManifestPage struct {
	Environment string     `json:"environment"`
	Items       []Manifest `json:"items"`
}

type Manifest struct {
	Path      string       `json:"path"`
	Digest    string       `json:"digest"`
	Runtime   string       `json:"runtime"`
	Packages  []string     `json:"packages"`
	Issue     string       `json:"issue"`
	Installed bool         `json:"installed"`
	Changed   bool         `json:"changed"`
	Job       *ManifestJob `json:"job"`
}

type ManifestJob struct {
	ID              string          `json:"id"`
	Status          string          `json:"status"`
	Version         string          `json:"version"`
	Code            string          `json:"code"`
	Message         string          `json:"message"`
	RequestID       string          `json:"request_id"`
	Digest          string          `json:"digest"`
	CancelRequested bool            `json:"cancel_requested"`
	Progress        json.RawMessage `json:"progress"`
}

func (s *Service) RegisterManifests(d *dependencies.Service) error {
	if d == nil || s.queue == nil {
		return ErrInvalid
	}
	if err := s.queue.Register(ManifestKind, s.installManifest); err != nil {
		return err
	}
	if err := s.queue.RegisterReconciler(ManifestKind, d.Reconcile); err != nil {
		return err
	}
	s.manifests = d
	return nil
}

var manifestPaths = []string{"requirements.txt", "package.json", "scripts/requirements.txt", "scripts/package.json"}

func (s *Service) readManifest(sub Subscription, path string) (Manifest, dependencies.ManifestPlan, error) {
	var plan dependencies.ManifestPlan
	m := Manifest{Path: path, Runtime: "python", Packages: []string{}}
	switch path {
	case "package.json", "scripts/package.json":
		m.Runtime = "node"
	case "requirements.txt", "scripts/requirements.txt":
	default:
		return m, plan, ErrInvalid
	}
	root, err := os.OpenRoot(filepath.Join(s.dataDir, "scripts"))
	if err != nil {
		return m, plan, err
	}
	defer root.Close()
	base := filepath.FromSlash(sub.TargetDir)
	for dir := filepath.Dir(filepath.Join(base, filepath.FromSlash(path))); dir != "."; dir = filepath.Dir(dir) {
		info, err := root.Lstat(dir)
		if err != nil {
			return m, plan, err
		}
		if !info.IsDir() {
			return m, plan, os.ErrNotExist
		}
	}
	read := func(name string, limit int64) ([]byte, error) {
		name = filepath.Join(base, filepath.FromSlash(name))
		info, err := root.Lstat(name)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, os.ErrNotExist
		}
		f, err := root.Open(name)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		return io.ReadAll(io.LimitReader(f, limit+1))
	}
	marker, err := read(subscriptionMarker, 128)
	if err != nil || strings.TrimSpace(string(marker)) != sub.ID {
		return m, plan, os.ErrNotExist
	}
	const limit = 1 << 20
	data, err := read(path, limit)
	if err != nil {
		return m, plan, err
	}
	if len(data) > limit {
		m.Issue = "too_large"
		return m, plan, nil
	}
	hash := sha256.New()
	io.WriteString(hash, sub.TargetDir+"\x00"+path+"\x00")
	hash.Write(data)
	m.Digest = hex.EncodeToString(hash.Sum(nil))
	plan = dependencies.ParseManifest(m.Runtime, data)
	m.Packages, m.Issue = plan.Packages, plan.Issue
	return m, plan, nil
}

func (s *Service) Manifests(ctx context.Context, principal, id string) (ManifestPage, error) {
	page := ManifestPage{Items: []Manifest{}}
	if principal == "" || s.manifests == nil {
		return page, ErrInvalid
	}
	sub, err := s.Get(ctx, id)
	if err != nil {
		return page, err
	}
	page.Environment = s.manifests.Environment()
	for _, path := range manifestPaths {
		m, _, err := s.readManifest(sub, path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return page, err
		}
		var previous string
		err = s.db.DB.QueryRowContext(ctx, `SELECT digest FROM subscription_manifest_installs WHERE subscription_id=? AND path=? AND environment=?`, id, path, page.Environment).Scan(&previous)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return page, err
		}
		m.Installed = previous != "" && previous == m.Digest
		m.Changed = previous != "" && !m.Installed
		var j ManifestJob
		var progress []byte
		err = s.db.DB.QueryRowContext(ctx, `SELECT j.id,j.status,j.version,j.code,j.message,coalesce(r.request_id,''),json_extract(j.input_json,'$.digest'),j.cancel_requested,j.progress_json
		FROM jobs j LEFT JOIN operation_requests r ON r.operation_id=j.operation_id AND r.principal=j.principal AND r.original=1
		WHERE j.kind=? AND j.principal=? AND j.resource_id=? AND json_extract(j.input_json,'$.path')=? AND json_extract(j.input_json,'$.environment')=?
		ORDER BY j.created_at DESC,j.id DESC LIMIT 1`, ManifestKind, principal, id, path, page.Environment).Scan(&j.ID, &j.Status, &j.Version, &j.Code, &j.Message, &j.RequestID, &j.Digest, &j.CancelRequested, &progress)
		if err == nil {
			j.Progress = progress
			m.Job = &j
		} else if !errors.Is(err, sql.ErrNoRows) {
			return page, err
		}
		page.Items = append(page.Items, m)
	}
	return page, nil
}

func (s *Service) confirmedManifest(sub Subscription, in ManifestInput) (dependencies.ManifestPlan, error) {
	m, plan, err := s.readManifest(sub, in.Path)
	if errors.Is(err, os.ErrNotExist) {
		return plan, ErrManifestChanged
	}
	if err != nil {
		return plan, err
	}
	if !in.Confirmed || m.Issue != "" {
		return plan, ErrInvalid
	}
	if m.Digest != in.Digest || s.manifests.Environment() != in.Environment {
		return plan, ErrManifestChanged
	}
	return plan, nil
}

func (s *Service) SubmitManifest(ctx context.Context, request operations.Request, id string, in ManifestInput) (jobs.Submission, error) {
	if !in.Confirmed || !idPattern.MatchString(id) || s.queue == nil || s.manifests == nil || !operations.ValidRequestID(request.RequestID) {
		return jobs.Submission{}, ErrInvalid
	}
	if request.Key == "" {
		request.Key = request.RequestID
	}
	data, _ := json.Marshal(manifestRequest{SubscriptionID: id, ManifestInput: in})
	request.Intent = operations.Intent{Kind: ManifestKind, ResourceType: "subscription", Options: data}
	return s.queue.SubmitWithAdmission(ctx, request, func(ctx context.Context, tx *sql.Tx, _ string) (json.RawMessage, *string, error) {
		sub, err := s.loadTx(ctx, tx, id)
		if err != nil {
			return nil, nil, err
		}
		if err := dependencies.CheckInstallIdle(ctx, tx); err != nil {
			return nil, nil, err
		}
		if err := checkIdle(ctx, tx, id); err != nil {
			return nil, nil, err
		}
		if _, err := s.confirmedManifest(sub, in); err != nil {
			return nil, nil, err
		}
		var installed bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM subscription_manifest_installs WHERE subscription_id=? AND path=? AND environment=? AND digest=?)`, id, in.Path, in.Environment, in.Digest).Scan(&installed); err != nil {
			return nil, nil, err
		}
		if installed {
			return nil, nil, ErrManifestInstalled
		}
		return data, &id, nil
	})
}

func (s *Service) installManifest(ctx context.Context, job jobs.Job, progress jobs.Progress) (operations.Change, error) {
	var input manifestRequest
	if json.Unmarshal(job.Input, &input) != nil || job.ResourceID == nil || *job.ResourceID != input.SubscriptionID || job.ResourceType != "subscription" {
		return operations.Change{State: "failed", Code: "invalid_install_input", Message: "依赖安装请求无效"}, nil
	}
	sub, err := s.Get(ctx, input.SubscriptionID)
	if err != nil {
		return operations.Change{}, err
	}
	plan, err := s.confirmedManifest(sub, input.ManifestInput)
	if err != nil {
		return operations.Change{State: "failed", Code: "manifest_changed", Message: "清单或运行环境已变化，请重新确认"}, nil
	}
	target := filepath.Dir(filepath.Join(sub.TargetDir, filepath.FromSlash(input.Path)))
	return s.manifests.InstallManifest(ctx, job, progress, plan, input.Environment, target, input.Path)
}
