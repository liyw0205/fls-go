package store

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestSchemaFiveOperationUpgradePreservesOriginalEvidenceAndSecrets(t *testing.T) {
	root := t.TempDir()
	old := versionStoreTest(t, root, 5)
	key, version := strings.Repeat("a", 32), strings.Repeat("b", 64)
	result := `{"revision":7,"exact":9007199254740993}`
	at := "2026-12-09T10:00:00Z"
	execTest(t, old.DB, `INSERT INTO operations(id,principal,idempotency_key,kind,resource_type,resource_id,intent_hash,state,result_json,version,created_at,updated_at)
VALUES('op_old','admin',?,'settings.update','settings','panel',?,'succeeded',?,?,?,?)`, key, version, result, version, at, at)
	execTest(t, old.DB, "INSERT INTO operation_events VALUES('op_old',1,'complete','succeeded','{}',?)", at)
	execTest(t, old.DB, "INSERT INTO auth_admin VALUES(1,?,7,1700000000)", strings.Repeat("x", 100))
	execTest(t, old.DB, "INSERT INTO auth_sessions VALUES(?,1,7,'cookie',?,1700000000,2000000000)", make([]byte, 32), strings.Repeat("c", 64))
	cipher, err := old.SealSecret("auth_totp", "admin", "secret", []byte("synthetic-retained-secret"))
	if err != nil {
		t.Fatal(err)
	}
	execTest(t, old.DB, "INSERT INTO auth_totp VALUES(1,?,12345)", cipher)
	var digest []byte
	if err := old.DB.QueryRow("SELECT key_digest FROM encryption_metadata").Scan(&digest); err != nil {
		t.Fatal(err)
	}
	old.Close()
	s := openTest(t, root)
	var gotKey, state, gotResult, gotVersion, resource, created, updated, code, message string
	if err := s.DB.QueryRow("SELECT idempotency_key,state,result_json,version,resource_id,created_at,updated_at,code,message FROM operations WHERE id='op_old'").Scan(&gotKey, &state, &gotResult, &gotVersion, &resource, &created, &updated, &code, &message); err != nil || gotKey != key || state != "succeeded" || gotResult != result || gotVersion != version || resource != "panel" || created != at || updated != at || code != "" || message != "" {
		t.Fatal("upgrade changed original receipt", err)
	}
	var request, operation, principal string
	var original, count int
	if err := s.DB.QueryRow("SELECT principal,request_id,operation_id,original FROM operation_requests").Scan(&principal, &request, &operation, &original); err != nil || principal != "admin" || request != key || operation != "op_old" || original != 1 {
		t.Fatal("legacy original request not backfilled", err)
	}
	if err := s.DB.QueryRow("SELECT count(*) FROM operation_events WHERE operation_id='op_old' AND seq=1 AND phase='complete' AND state='succeeded' AND diagnostic_json='{}' AND created_at=?", at).Scan(&count); err != nil || count != 1 {
		t.Fatal("upgrade changed original event", err)
	}
	var hash, csrf string
	var revision int
	if err := s.DB.QueryRow("SELECT credential_hash,revision FROM auth_admin").Scan(&hash, &revision); err != nil || hash != strings.Repeat("x", 100) || revision != 7 {
		t.Fatal("upgrade changed credential", err)
	}
	if err := s.DB.QueryRow("SELECT csrf_token FROM auth_sessions").Scan(&csrf); err != nil || csrf != strings.Repeat("c", 64) {
		t.Fatal("upgrade changed session", err)
	}
	var after []byte
	if err := s.DB.QueryRow("SELECT key_digest FROM encryption_metadata").Scan(&after); err != nil || !bytes.Equal(after, digest) {
		t.Fatal("upgrade changed encryption key", err)
	}
	if err := s.DB.QueryRow("SELECT secret_cipher FROM auth_totp").Scan(&after); err != nil || !bytes.Equal(after, cipher) {
		t.Fatal("upgrade changed secret ciphertext", err)
	}
	plain, err := s.OpenSecret("auth_totp", "admin", "secret", after)
	if err != nil || string(plain) != "synthetic-retained-secret" {
		t.Fatal("retained secret cannot be opened", err)
	}
	for _, query := range []string{
		"UPDATE operation_requests SET original=0",
		"DELETE FROM operation_requests",
		"DELETE FROM operations",
		"INSERT INTO operation_requests VALUES('other','" + strings.Repeat("d", 32) + "','op_old',0,'" + at + "')",
		"INSERT INTO operation_requests VALUES('admin','" + strings.Repeat("d", 32) + "','op_old',1,'" + at + "')",
	} {
		if _, err := s.DB.ExecContext(context.Background(), query); err == nil {
			t.Fatal("original request constraint missing", query)
		}
	}
}
