package files

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRepoRequestValidationRejectsCredentialsAndUnsafeRefs(t *testing.T) {
	for _, value := range []string{
		"https://user:password@example.com/repo.git",
		"https://example.com/repo.git?token=x",
		"https://example.com/repo.git#fragment",
	} {
		if _, _, _, err := validateRepoURL(value); !errors.Is(err, ErrRepoInvalid) {
			t.Fatalf("repository URL %q accepted: %v", value, err)
		}
	}
	for _, value := range []string{"main", "release/2026.1", "feature-name"} {
		if !validRepoRef(value) {
			t.Fatalf("valid repository ref %q rejected", value)
		}
	}
	for _, value := range []string{"-upload", "main..next", "refs//heads/main", "release/.private", "main.lock", "refs/main.lock"} {
		if validRepoRef(value) {
			t.Fatalf("unsafe repository ref %q accepted", value)
		}
	}
}

func TestRepoCleanupRemovesPartialCloneOnlyWhenStageIdentityMatches(t *testing.T) {
	rootPath := t.TempDir()
	if err := os.Mkdir(filepath.Join(rootPath, "scripts"), 0700); err != nil {
		t.Fatal(err)
	}
	name := repoStageName("job_0123456789abcdef0123456789abcdef")
	clone := filepath.Join(rootPath, "scripts", name, repoCloneDir)
	if err := os.MkdirAll(filepath.Join(clone, ".git", "objects"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(clone, ".git", "objects", "partial"), []byte("partial clone"), 0600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(filepath.Join(rootPath, "scripts"))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	stage, err := root.OpenRoot(name)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := rootIdentity(stage)
	if closeErr := stage.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}

	if err := removeOwnedRepoStage(root, name, strings.Repeat("0", len(identity))); !errors.Is(err, ErrRepoUnknown) {
		t.Fatalf("cleanup accepted a mismatched stage identity: %v", err)
	}
	if _, err := root.Lstat(name); err != nil {
		t.Fatalf("mismatched cleanup removed evidence: %v", err)
	}
	if err := removeOwnedRepoStage(root, name, identity); err != nil {
		t.Fatalf("partial clone cleanup failed: %v", err)
	}
	if _, err := root.Lstat(name); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partial clone stage remains: %v", err)
	}
}

func TestRepoVerifyDoesNotInferNoPublicationAfterPublishEvidence(t *testing.T) {
	dataDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dataDir, "scripts"), 0700); err != nil {
		t.Fatal(err)
	}
	fileService, err := Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer fileService.Close()
	parent, err := fileService.importParent("repo", false)
	if err != nil {
		t.Fatal(err)
	}
	parentID, err := rootIdentity(parent)
	if closeErr := parent.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
	service := &RepoService{files: fileService, dataDir: dataDir}
	input := RepoInput{
		Path: "repo", SourceHost: "example.com", SourceSHA256: strings.Repeat("a", 64),
		StageName: repoStageName("job_0123456789abcdef0123456789abcdef"), ParentID: parentID,
	}
	if _, err := service.verifyRepo(t.Context(), input, strings.Repeat("b", 64), "", ""); err != nil {
		t.Fatalf("absent target and unpublished stage should prove not applied: %v", err)
	}
	if _, err := service.verifyRepo(t.Context(), input, strings.Repeat("b", 64), strings.Repeat("c", 64), strings.Repeat("d", 40)); !errors.Is(err, ErrRepoUnknown) {
		t.Fatalf("missing target erased prior publish evidence: %v", err)
	}
}
