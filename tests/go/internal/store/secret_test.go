package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestInstanceKeyIsPrivateAndStable(t *testing.T) {
	root := t.TempDir()
	s := openTest(t, root)
	path := filepath.Join(root, "secrets", "instance.key")
	key, err := os.ReadFile(path)
	if err != nil || len(key) != 32 {
		t.Fatalf("missing private instance key: %d %v", len(key), err)
	}
	digest := sha256.Sum256(key)
	var stored []byte
	if err := s.DB.QueryRow("SELECT key_digest FROM encryption_metadata").Scan(&stored); err != nil || !bytes.Equal(stored, digest[:]) {
		t.Fatal("key fingerprint not bound to database", err)
	}
	s.Close()
	s = openTest(t, root)
	other, err := os.ReadFile(path)
	if err != nil || string(other) != string(key) {
		t.Fatal("regenerated instance key", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err := Open(context.Background(), root); !errors.Is(err, ErrSecretKey) {
		t.Fatal("silently recreated a bound instance key")
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatal("missing key was replaced", err)
	}
}

func TestSecretRoundTripAndNonce(t *testing.T) {
	s := openTest(t, t.TempDir())
	for _, resource := range []string{"environment", "task_env", "proxies", "notification_channels"} {
		for _, size := range []int{0, 1, MaxSecretSize} {
			t.Run(fmt.Sprintf("%s/%d", resource, size), func(t *testing.T) {
				plain := bytes.Repeat([]byte{0xa5}, size)
				first, err := s.SealSecret(resource, "identity", "field", plain)
				if err != nil || len(first) != size+29 {
					t.Fatalf("seal: %d %v", len(first), err)
				}
				second, err := s.SealSecret(resource, "identity", "field", plain)
				if err != nil || bytes.Equal(first, second) {
					t.Fatal("nonce reused", err)
				}
				decoded, err := s.OpenSecret(resource, "identity", "field", first)
				if err != nil || !bytes.Equal(decoded, plain) {
					t.Fatal("round trip failed", err)
				}
			})
		}
	}
	if _, err := s.SealSecret("environment", "id", "value", make([]byte, MaxSecretSize+1)); !errors.Is(err, ErrSecret) {
		t.Fatal("accepted oversized plaintext", err)
	}
}

func TestSecretRejectsTamperingAndContextChanges(t *testing.T) {
	s := openTest(t, t.TempDir())
	other := openTest(t, t.TempDir())
	ciphertext, err := s.SealSecret("task_env", "task:key", "value", []byte("synthetic secret"))
	if err != nil {
		t.Fatal(err)
	}
	for _, index := range []int{0, 1, 13, len(ciphertext) - 1} {
		changed := bytes.Clone(ciphertext)
		changed[index] ^= 0xff
		if value, err := s.OpenSecret("task_env", "task:key", "value", changed); !errors.Is(err, ErrSecret) || value != nil {
			t.Fatal("accepted tampered ciphertext", index, err)
		}
	}
	for _, invalid := range [][]byte{nil, {1}, ciphertext[:len(ciphertext)-1], make([]byte, MaxSecretSize+30)} {
		if _, err := s.OpenSecret("task_env", "task:key", "value", invalid); !errors.Is(err, ErrSecret) {
			t.Fatal("accepted malformed ciphertext", err)
		}
	}
	for _, parts := range [][3]string{{"environment", "task:key", "value"}, {"task_env", "different", "value"}, {"task_env", "task:key", "different"}, {"invalid", "task:key", "value"}, {"task_env", "", "value"}, {"task_env", "task:key", ""}, {"task_env", "\x00", "value"}, {"task_env", "\xff", "value"}} {
		if _, err := s.OpenSecret(parts[0], parts[1], parts[2], ciphertext); !errors.Is(err, ErrSecret) {
			t.Fatal("accepted changed context", parts, err)
		}
	}
	if _, err := other.OpenSecret("task_env", "task:key", "value", ciphertext); !errors.Is(err, ErrSecret) {
		t.Fatal("accepted another instance's secret", err)
	}
	a, _ := s.SealSecret("task_env", "a:b", "c", []byte("secret"))
	if _, err := s.OpenSecret("task_env", "a", "b:c", a); !errors.Is(err, ErrSecret) {
		t.Fatal("ambiguous AAD encoding", err)
	}
	var uninitialized Store
	if _, err := uninitialized.SealSecret("environment", "id", "value", nil); !errors.Is(err, ErrSecret) {
		t.Fatal("sealed without a key", err)
	}
}

func TestSecretConcurrentUse(t *testing.T) {
	s := openTest(t, t.TempDir())
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Go(func() {
			for j := 0; j < 25; j++ {
				id := fmt.Sprintf("%d:%d", i, j)
				ciphertext, err := s.SealSecret("environment", id, "value", []byte(id))
				if err != nil {
					t.Error(err)
					return
				}
				decoded, err := s.OpenSecret("environment", id, "value", ciphertext)
				if err != nil || string(decoded) != id {
					t.Error("concurrent round trip failed", err)
					return
				}
			}
		})
	}
	wg.Wait()
}

func secretRow(t *testing.T, s *Store) ([]byte, []byte) {
	t.Helper()
	plain := []byte("synthetic-secret-not-for-publication-0123456789")
	ciphertext, err := s.SealSecret("environment", "TEST_SECRET", "value", plain)
	if err != nil {
		t.Fatal(err)
	}
	execTest(t, s.DB, "INSERT INTO environment(key,value_cipher,updated_at) VALUES('TEST_SECRET',?,?)", ciphertext, testTime)
	return plain, ciphertext
}

func TestSecretPersistsWithoutPlaintext(t *testing.T) {
	root := t.TempDir()
	s := openTest(t, root)
	plain, ciphertext := secretRow(t, s)
	s.Close()
	file, err := os.ReadFile(filepath.Join(root, "data", "panel.sqlite"))
	if err != nil || bytes.Contains(file, plain) || !bytes.Contains(file, ciphertext) {
		t.Fatal("database does not contain only ciphertext", err)
	}
	s = openTest(t, root)
	var stored []byte
	if err := s.DB.QueryRow("SELECT value_cipher FROM environment").Scan(&stored); err != nil || !bytes.Equal(stored, ciphertext) {
		t.Fatal("ciphertext changed on restart", err)
	}
	decoded, err := s.OpenSecret("environment", "TEST_SECRET", "value", stored)
	if err != nil || !bytes.Equal(decoded, plain) {
		t.Fatal("secret lost on restart", err)
	}
}

func TestSecretColumnsRequireVersionedCiphertext(t *testing.T) {
	s := openTest(t, t.TempDir())
	taskTest(t, s.DB, "task")
	execTest(t, s.DB, "INSERT INTO proxies(id,name,type,host,port,created_at,updated_at) VALUES('proxy','Proxy','http','127.0.0.1',8080,?,?)", testTime, testTime)
	execTest(t, s.DB, "INSERT INTO notification_channels(id,name,channel,created_at,updated_at) VALUES('channel','Channel','webhook',?,?)", testTime, testTime)
	for _, query := range []string{
		"INSERT INTO environment(key,value_cipher,updated_at) VALUES('TEST',?,'now')",
		"INSERT INTO task_env(task_id,key,value_cipher) VALUES('task','TEST',?)",
		"UPDATE proxies SET password_cipher=?",
		"UPDATE notification_channels SET secrets_cipher=?",
	} {
		for _, value := range []any{"plaintext", []byte{}, []byte{1}, bytes.Repeat([]byte{0}, 29), bytes.Repeat([]byte{1}, MaxSecretSize+30)} {
			if _, err := s.DB.Exec(query, value); err == nil {
				t.Fatal("accepted an invalid secret column", query)
			}
		}
		ciphertext, err := s.SealSecret("environment", "TEST", "value", nil)
		if err != nil {
			t.Fatal(err)
		}
		execTest(t, s.DB, query, ciphertext)
	}
	execTest(t, s.DB, "DELETE FROM tasks WHERE id='task'")
	var count int
	if err := s.DB.QueryRow("SELECT count(*) FROM task_env").Scan(&count); err != nil || count != 0 {
		t.Fatal("task deletion retained its secrets", err)
	}
}

func TestBadOrLostKeyNeverChangesCiphertext(t *testing.T) {
	for _, kind := range []string{"event", "delivery"} {
		t.Run("unbound-"+kind+"-only", func(t *testing.T) {
			root := t.TempDir()
			s := openTest(t, root)
			cipher, err := s.SealSecret("notification_events", "event", "message", []byte(`{"title":"Private","content":"business"}`))
			if err != nil {
				t.Fatal(err)
			}
			if kind == "event" {
				execTest(t, s.DB, "INSERT INTO runs(id,task_name,command,source,status,created_at) VALUES('run','Task','echo','manual','unknown',?)", testTime)
				execTest(t, s.DB, "INSERT INTO notification_events VALUES('event','admin','run','channel','{}',?,NULL,?)", cipher, testTime)
			} else {
				execTest(t, s.DB, `INSERT INTO jobs(id,kind,resource_type,status,version,created_at,updated_at,principal,input_json) VALUES('job','notifications.event','notification_delivery','unknown',?,?,?,'admin','{"cipher":"private"}')`, fmt.Sprintf("%064x", 1), testTime, testTime)
			}
			execTest(t, s.DB, "DELETE FROM encryption_metadata")
			s.Close()
			key := filepath.Join(root, "secrets", "instance.key")
			if err := os.Remove(key); err != nil {
				t.Fatal(err)
			}
			if _, err := Open(context.Background(), root); !errors.Is(err, ErrSecretKey) {
				t.Fatal("recreated key over notification ciphertext", err)
			}
			if _, err := os.Stat(key); !os.IsNotExist(err) {
				t.Fatal("replaced lost key", err)
			}
		})
	}
	for _, mode := range []string{"missing", "missing-directory", "empty", "short", "long", "different", "unbound-with-ciphertext"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			s := openTest(t, root)
			_, ciphertext := secretRow(t, s)
			if mode == "unbound-with-ciphertext" {
				execTest(t, s.DB, "DELETE FROM encryption_metadata")
			}
			s.Close()
			path := filepath.Join(root, "secrets", "instance.key")
			var err error
			switch mode {
			case "missing":
				err = os.Remove(path)
			case "missing-directory":
				err = os.Rename(filepath.Dir(path), filepath.Join(root, "saved-secrets"))
			case "empty", "short", "long", "different":
				size := map[string]int{"empty": 0, "short": 31, "long": 33, "different": 32}[mode]
				err = os.WriteFile(path, bytes.Repeat([]byte{0x42}, size), 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			before, beforeErr := os.ReadFile(path)
			if _, err := Open(context.Background(), root); !errors.Is(err, ErrSecretKey) {
				t.Fatal("accepted unrecoverable encryption key", err)
			}
			after, afterErr := os.ReadFile(path)
			if !bytes.Equal(before, after) || errors.Is(beforeErr, os.ErrNotExist) != errors.Is(afterErr, os.ErrNotExist) {
				t.Fatal("failure replaced the key")
			}
			db, err := sql.Open("sqlite", filepath.Join(root, "data", "panel.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			var stored []byte
			if err := db.QueryRow("SELECT value_cipher FROM environment").Scan(&stored); err != nil || !bytes.Equal(stored, ciphertext) {
				t.Fatal("failure changed original ciphertext", err)
			}
		})
	}
}

func TestSecretLinksAndSpecialFilesRejected(t *testing.T) {
	for _, mode := range []string{"symlink-key", "hardlink-key", "directory-key", "symlink-directory", "file-directory"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			s := openTest(t, root)
			s.Close()
			path := filepath.Join(root, "secrets", "instance.key")
			var err error
			switch mode {
			case "symlink-key", "hardlink-key":
				saved := filepath.Join(root, "saved-key")
				if err = os.Rename(path, saved); err == nil {
					if mode == "symlink-key" {
						err = os.Symlink(saved, path)
					} else {
						err = os.Link(saved, path)
					}
				}
			case "directory-key":
				if err = os.Remove(path); err == nil {
					err = os.Mkdir(path, 0700)
				}
			case "symlink-directory", "file-directory":
				if err = os.Rename(filepath.Dir(path), filepath.Join(root, "saved-secrets")); err == nil {
					if mode == "symlink-directory" {
						err = os.Symlink(filepath.Join(root, "saved-secrets"), filepath.Dir(path))
					} else {
						err = os.WriteFile(filepath.Dir(path), []byte("not a directory"), 0600)
					}
				}
			}
			if err != nil {
				t.Skipf("filesystem fixture unavailable: %v", err)
			}
			if instance, err := Open(context.Background(), root); err == nil {
				instance.Close()
				t.Fatal("accepted linked or special secret path")
			}
		})
	}
}
