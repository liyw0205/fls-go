package envmanage

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"fls-go/internal/operations"
	"fls-go/internal/store"
)

type envFixture struct {
	t   *testing.T
	ctx context.Context
	db  *store.Store
	ops *operations.Service
	svc *Service
	seq int
}

func newEnvFixture(t *testing.T) *envFixture {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ops := operations.New(db)
	return &envFixture{t: t, ctx: ctx, db: db, ops: ops, svc: New(db, ops)}
}

func (f *envFixture) request(kind, resource string, revision int64) operations.Request {
	f.seq++
	return operations.Request{
		Principal: "principal-1",
		RequestID: fmt.Sprintf("%032x", f.seq),
		Key:       fmt.Sprintf("%032x", f.seq+100000),
		Intent:    operations.Intent{Kind: kind, ResourceType: "environment", ResourceID: resource, Revisions: map[string]int64{"environment": revision}},
	}
}

func TestParseEnvTextQuotesCommentsAndErrors(t *testing.T) {
	text := "# full line comment\n" +
		"export PLAIN = hello # inline comment\n" +
		"RAW='a # not comment \\n \"quoted\"' # trailing\n" +
		"DOUBLE=\"line1\\nline2\\t\\\"q\\\\x\"\n" +
		"MULTI=\"first\nsecond\"\n" +
		"AT=prefix@host#kept\n" +
		"EMPTY=\n"
	items, err := ParseEnvText(text)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"PLAIN":  "hello",
		"RAW":    `a # not comment \n "quoted"`,
		"DOUBLE": "line1\nline2\t\"q\\x",
		"MULTI":  "first\nsecond",
		"AT":     "prefix@host#kept",
		"EMPTY":  "",
	}
	if len(items) != len(want) {
		t.Fatal("wrong item count", len(items))
	}
	for _, item := range items {
		if want[item.Key] != item.Value {
			t.Fatalf("key %s: got %q want %q", item.Key, item.Value, want[item.Key])
		}
	}
	for _, bad := range []string{"NO_EQUALS\n", "1BAD=x\n", "DUP=1\nDUP=2\n", "UNCLOSED=\"oops\n", "UNCLOSED='oops\n"} {
		if _, err := ParseEnvText(bad); err == nil || !strings.Contains(err.Error(), "line ") {
			t.Fatal("expected line-numbered parse error", bad, err)
		}
	}
	rendered := FormatEnv(items, true)
	reparsed, err := ParseEnvText(rendered)
	if err != nil || len(reparsed) != len(items) {
		t.Fatal("formatted env does not round-trip", err, rendered)
	}
	for i, item := range reparsed {
		if item.Key != items[i].Key || item.Value != items[i].Value {
			t.Fatal("round-trip mismatch", item, items[i])
		}
	}
	template := FormatEnv(items, false)
	if strings.Contains(template, "hello") || !strings.Contains(template, "PLAIN=\n") {
		t.Fatal("template leaked values", template)
	}
}

func TestImportSkipOverwriteReceiptAndRunnerRead(t *testing.T) {
	f := newEnvFixture(t)
	group, err := f.svc.CreateGroup(f.ctx, f.request("environment.group.create", "group", 0), GroupInput{Name: "core", Prefix: "APP_", Remark: "main"})
	if err != nil {
		t.Fatal(err)
	}
	var groupResult struct {
		Group Group `json:"group"`
	}
	if err := json.Unmarshal(group.Result, &groupResult); err != nil {
		t.Fatal(err)
	}
	groupID := groupResult.Group.ID
	first := `APP_SECRET = "s3cr3t" # do not log
APP_EMPTY=
`
	receipt, err := f.svc.Import(f.ctx, f.request("environment.import", "import", 0), ImportInput{Text: first, GroupID: &groupID})
	if err != nil {
		t.Fatal(err)
	}
	if receipt.Kind != "environment.import" || strings.Contains(string(receipt.Result), "s3cr3t") {
		t.Fatal("import receipt leaked value or wrong kind", string(receipt.Result))
	}
	var imported ImportResult
	if err := json.Unmarshal(receipt.Result, &imported); err != nil || imported.Created != 2 || len(imported.Items) != 2 {
		t.Fatal("unexpected import result", err, string(receipt.Result))
	}
	var cipher []byte
	if err := f.db.DB.QueryRow("SELECT value_cipher FROM environment WHERE key='APP_SECRET'").Scan(&cipher); err != nil {
		t.Fatal(err)
	}
	plain, err := f.db.OpenSecret("environment", "APP_SECRET", "value", cipher)
	if err != nil || string(plain) != "s3cr3t" {
		t.Fatal("imported secret cannot be read by runner context", err)
	}
	var storedGroup string
	if err := f.db.DB.QueryRow("SELECT group_id FROM environment WHERE key='APP_SECRET'").Scan(&storedGroup); err != nil || storedGroup != groupID {
		t.Fatal("group assignment missing", storedGroup, err)
	}
	// Skip keeps existing value and revision.
	skip, err := f.svc.Import(f.ctx, f.request("environment.import", "import", 0), ImportInput{Items: []ImportItem{{Key: "APP_SECRET", Value: "other"}}, Conflict: "skip"})
	if err != nil {
		t.Fatal(err)
	}
	var skipResult ImportResult
	if err := json.Unmarshal(skip.Result, &skipResult); err != nil || skipResult.Skipped != 1 || skipResult.Items[0].Revision != imported.Items[0].Revision {
		t.Fatal("skip conflict unexpected", string(skip.Result))
	}
	// Overwrite increments revision from database state.
	overwrite, err := f.svc.Import(f.ctx, f.request("environment.import", "import", 0), ImportInput{Items: []ImportItem{{Key: "APP_SECRET", Value: "new-secret"}}, Conflict: "overwrite"})
	if err != nil {
		t.Fatal(err)
	}
	var overwriteResult ImportResult
	if err := json.Unmarshal(overwrite.Result, &overwriteResult); err != nil || overwriteResult.Updated != 1 || overwriteResult.Items[0].Revision != imported.Items[0].Revision+1 {
		t.Fatal("overwrite conflict unexpected", string(overwrite.Result))
	}
	items, err := f.svc.Export(f.ctx, groupID, true)
	if err != nil || len(items) != 2 {
		t.Fatal("export failed", err)
	}
	for _, item := range items {
		if item.Key == "APP_SECRET" && item.Value != "new-secret" {
			t.Fatal("export did not decrypt current value", item.Value)
		}
	}
	template, err := f.svc.Export(f.ctx, groupID, false)
	if err != nil || len(template) != 2 || template[0].Value != "" {
		t.Fatal("template export should omit values", err, template)
	}
	record, err := f.svc.RecordExport(f.ctx, f.request("environment.export", "export", 0), groupID, true)
	if err != nil || strings.Contains(string(record.Result), "new-secret") {
		t.Fatal("export receipt leaked plaintext", err, string(record.Result))
	}
	// Deleting the group clears group_id while retaining variables.
	del, err := f.svc.DeleteGroup(f.ctx, f.request("environment.group.delete", groupID, 1), groupID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(del.Result), "variables_retained") {
		t.Fatal("group delete receipt missing retained flag", string(del.Result))
	}
	var nullable sql.NullString
	if err := f.db.DB.QueryRow("SELECT group_id FROM environment WHERE key='APP_SECRET'").Scan(&nullable); err != nil || nullable.Valid {
		t.Fatal("group_id was not cleared on group delete", err, nullable)
	}
	items, err = f.svc.Export(f.ctx, groupID, true)
	if err != nil || len(items) != 0 {
		t.Fatal("deleted group should have no scoped variables", err)
	}
}

func TestEnvironmentCapacityAndGroupCRUD(t *testing.T) {
	f := newEnvFixture(t)
	create, err := f.svc.CreateGroup(f.ctx, f.request("environment.group.create", "group", 0), GroupInput{Name: "svc"})
	if err != nil {
		t.Fatal(err)
	}
	var created struct {
		Group Group `json:"group"`
	}
	if err := json.Unmarshal(create.Result, &created); err != nil {
		t.Fatal(err)
	}
	id := created.Group.ID
	if _, err := f.svc.CreateGroup(f.ctx, f.request("environment.group.create", "group", 0), GroupInput{Name: "svc"}); err == nil {
		t.Fatal("duplicate group name should conflict")
	}
	updated, err := f.svc.UpdateGroup(f.ctx, f.request("environment.group.update", id, 1), id, GroupInput{Name: "svc2", Revision: 1})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(updated.Result), `"name":"svc2"`) {
		t.Fatal("group update not applied", string(updated.Result))
	}
	if _, err := f.svc.UpdateGroup(f.ctx, f.request("environment.group.update", id, 1), id, GroupInput{Name: "svc3", Revision: 1}); err == nil {
		t.Fatal("stale group revision should conflict")
	}
	items := make([]ImportItem, 0, 2000)
	for i := 0; i < 2000; i++ {
		items = append(items, ImportItem{Key: "V_" + strings.Repeat("X", 3) + "_" + string(rune('A'+i%26)) + string(rune('A'+(i/26)%26)) + string(rune('A'+(i/676)%26)), Value: "v"})
	}
	// Use unique numbered keys to avoid collisions.
	items = items[:0]
	for i := 0; i < 2000; i++ {
		items = append(items, ImportItem{Key: "V" + itoa(i), Value: "v"})
	}
	receipt, err := f.svc.Import(f.ctx, f.request("environment.import", "import", 0), ImportInput{Items: items})
	if err != nil {
		t.Fatal(err)
	}
	var result ImportResult
	if err := json.Unmarshal(receipt.Result, &result); err != nil || result.Created != 2000 {
		t.Fatal("2000 variables should import", err, result.Created)
	}
	listed, err := f.svc.List(f.ctx)
	if err != nil || len(listed) != 2000 {
		t.Fatal("2000 variables should list", err, len(listed))
	}
	if _, err := f.svc.Write(f.ctx, f.request("environment.create", "V2001", 0), "V2001", Input{Value: "x"}); err != operations.ErrCapacity {
		t.Fatal("capacity limit should reject 2001st variable", err)
	}
}

func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	digits := make([]byte, 0, 8)
	for value > 0 {
		digits = append([]byte{byte('0' + value%10)}, digits...)
		value /= 10
	}
	return string(digits)
}
