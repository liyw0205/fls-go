package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fls-go/internal/auth"
	"fls-go/internal/platform"
	"fls-go/internal/store"
)

const legacyPassword = "synthetic-old-credential"
const migratedPassword = "新密码密码密码密码"

func legacyDataTest(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	db, err := store.Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	s, err := auth.New(context.Background(), db, root)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.SetupAccount(context.Background(), "old", legacyPassword); err != nil {
		t.Fatal(err)
	}
	if _, err = db.DB.Exec("UPDATE auth_admin SET credentials_version=1,username=NULL"); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	return root
}

func inputFileTest(t *testing.T, content []byte) *os.File {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "private-input")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { file.Close() })
	if _, err = file.Write(content); err != nil {
		t.Fatal(err)
	}
	if _, err = file.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestMigrationCLIUsesPrivateInputAndRetainsData(t *testing.T) {
	root := legacyDataTest(t)
	key, err := os.ReadFile(filepath.Join(root, "secrets/instance.key"))
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(migrationInput{Current: legacyPassword, Username: "Admin.User", Password: migratedPassword, Confirmation: migratedPassword})
	input := inputFileTest(t, data)
	var out, stderr bytes.Buffer
	if code := runAuth(context.Background(), []string{"migrate", "--data-dir", root, "--input-stdin"}, input, &out, &stderr); code != 0 {
		t.Fatal(code, stderr.String())
	}
	if strings.Contains(out.String()+stderr.String(), legacyPassword) || strings.Contains(out.String()+stderr.String(), migratedPassword) {
		t.Fatal("CLI printed credentials")
	}
	after, err := os.ReadFile(filepath.Join(root, "secrets/instance.key"))
	if err != nil || !bytes.Equal(key, after) {
		t.Fatal("migration replaced key", err)
	}
	db, err := store.Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s, err := auth.New(context.Background(), db, root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.LoginAccount(context.Background(), "Admin.User", migratedPassword, false, "bearer"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Login(context.Background(), legacyPassword, false, "bearer"); !errors.Is(err, auth.ErrUnauthenticated) {
		t.Fatal("old credentials survived", err)
	}
}

func TestMigrationCLIRejectsInvalidInputAndActiveInstance(t *testing.T) {
	root := legacyDataTest(t)
	valid, _ := json.Marshal(migrationInput{Current: legacyPassword, Username: "admin", Password: migratedPassword, Confirmation: migratedPassword})
	lock, err := platform.AcquireLock(filepath.Join(root, "instance.lock"))
	if err != nil {
		t.Fatal(err)
	}
	var out, stderr bytes.Buffer
	if code := runAuth(context.Background(), []string{"migrate", "--data-dir", root, "--input-stdin"}, inputFileTest(t, valid), &out, &stderr); code != 6 {
		t.Fatal("active instance accepted", code, stderr.String())
	}
	lock.Close()
	for _, data := range [][]byte{[]byte(`{}`), []byte(`{"password":"x","extra":true}`), append(append([]byte{}, valid...), []byte(` {}`)...), bytes.Repeat([]byte("x"), 16*1024+1)} {
		if code := runAuth(context.Background(), []string{"migrate", "--data-dir", root, "--input-stdin"}, inputFileTest(t, data), &out, &stderr); code != 1 {
			t.Fatal("invalid input accepted", code)
		}
	}
	db, err := store.Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s, err := auth.New(context.Background(), db, root)
	if err != nil {
		t.Fatal(err)
	}
	status, err := s.Status(context.Background())
	if err != nil || !status.MigrationRequired {
		t.Fatal("failed migration changed account", err)
	}
	for _, args := range [][]string{{}, {"reset"}, {"migrate", "--password", "secret"}, {"migrate", "--data-dir"}, {"migrate", "--input-stdin", "--input-stdin"}, {"migrate"}} {
		if code := runAuth(context.Background(), args, inputFileTest(t, nil), &out, &stderr); code != 2 {
			t.Fatal("invalid CLI accepted", args, code)
		}
	}
}
