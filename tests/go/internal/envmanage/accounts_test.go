package envmanage

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"fls-go/internal/operations"
)

func TestAccountJSONRoundTripAndConflicts(t *testing.T) {
	f := newEnvFixture(t)
	input := ImportInput{Items: []ImportItem{{Key: "A", Value: "default-value"}, {Key: "A", Slot: 2, Position: new(15), Enabled: new(false), Value: "extra-value"}}}
	preview, err := f.svc.PreviewImport(f.ctx, input)
	if err != nil || preview.Created != 2 || preview.Items[1].Slot != 2 {
		t.Fatal(preview, err)
	}
	input.PreviewHash = preview.PreviewHash
	if _, err := f.svc.Import(f.ctx, f.request("environment.import", "import", 0), input); err != nil {
		t.Fatal(err)
	}
	record, err := f.svc.RecordAccountsExport(f.ctx, f.request("environment.export", "export", 0), "", true)
	var result struct {
		ScopeHash string `json:"scope_hash"`
		Accounts  bool   `json:"accounts"`
	}
	if err != nil || json.Unmarshal(record.Result, &result) != nil || !result.Accounts || strings.Contains(string(record.Result), "extra-value") {
		t.Fatal("receipt", err)
	}
	if _, err := f.svc.ExportRecorded(f.ctx, "", true, result.ScopeHash); !errors.Is(err, ErrStale) {
		t.Fatal("wrong format", err)
	}
	accounts, err := f.svc.ExportAccounts(f.ctx, "", true, result.ScopeHash)
	if err != nil || strings.Contains(FormatAccounts(accounts, false), "extra-value") {
		t.Fatal("account template leaked", err)
	}
	var imported []ImportItem
	if err := json.Unmarshal([]byte(FormatAccounts(accounts, true)), &imported); err != nil || len(imported) != 2 || imported[1].Slot != 2 || imported[1].Value != "extra-value" || *imported[1].Enabled || *imported[1].Position != 15 {
		t.Fatal("roundtrip", err)
	}
	imported[1].Value = "replacement"
	if _, err := f.svc.Import(f.ctx, f.request("environment.import", "import", 0), ImportInput{Conflict: "overwrite", Items: imported[1:]}); err != nil {
		t.Fatal(err)
	}
	after, err := f.svc.ExportAccounts(f.ctx, "", true, "")
	if err != nil || after[0].Value != "default-value" || after[1].Value != "replacement" {
		t.Fatal("overwrite touched another account", err)
	}
}

func TestAccountIdentityOrderAndLegacyIsolation(t *testing.T) {
	f := newEnvFixture(t)
	if _, err := f.svc.Write(f.ctx, f.request("environment.create", "A", 0), "A", Input{Value: "first-secret"}); err != nil {
		t.Fatal(err)
	}
	req := f.request("environment.account.create", "A", 0)
	input := AccountInput{Key: "A", Value: strPtr("second-secret")}
	receipt, err := f.svc.CreateAccount(f.ctx, req, input)
	if err != nil || strings.Contains(string(receipt.Result), "second-secret") {
		t.Fatal("account create", err)
	}
	if replay, err := f.svc.CreateAccount(f.ctx, req, input); err != nil || replay.ID != receipt.ID {
		t.Fatal("create replay", err)
	}
	rows, err := f.svc.ListAccounts(f.ctx)
	if err != nil || len(rows) != 2 || rows[0].Slot != 0 || rows[1].Slot != 1 || !rows[1].Enabled {
		t.Fatal(rows, err)
	}
	if legacy, err := f.svc.List(f.ctx); err != nil || len(legacy) != 1 || legacy[0].ID != rows[0].ID {
		t.Fatal("legacy list", legacy, err)
	}
	if _, err := f.svc.Write(f.ctx, f.request("environment.update", "A", 1), "A", Input{Value: "replacement", Revision: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.UpdateAccount(f.ctx, f.request("environment.account.update", rows[0].ID, 2), rows[0].ID, AccountInput{Revision: 2, Position: new(10)}); err != nil {
		t.Fatal(err)
	}
	update := f.request("environment.account.update", rows[1].ID, 1)
	if _, err := f.svc.UpdateAccount(f.ctx, update, rows[1].ID, AccountInput{Revision: 1, Enabled: new(false)}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.UpdateAccount(f.ctx, update, rows[1].ID, AccountInput{Revision: 1, Enabled: new(true)}); !errors.Is(err, operations.ErrConflict) {
		t.Fatal("changed retry", err)
	}
	rows, err = f.svc.ListAccounts(f.ctx)
	if err != nil || rows[0].Slot != 1 || rows[0].Enabled || rows[1].Position != 10 {
		t.Fatal("account order", rows, err)
	}
	if _, err := f.svc.Delete(f.ctx, f.request("environment.delete", "A", 3), "A", 3); err != nil {
		t.Fatal(err)
	}
	if entries, err := f.svc.Export(f.ctx, "", true); err != nil || len(entries) != 0 {
		t.Fatal("legacy export", err)
	}
	entries, err := f.svc.ExportAccounts(f.ctx, "", true, "")
	if err != nil || len(entries) != 1 || entries[0].Value != "second-secret" {
		t.Fatal("lost sibling", err)
	}
	var metadata struct {
		Variable Variable `json:"variable"`
	}
	if err := json.Unmarshal(receipt.Result, &metadata); err != nil || metadata.Variable.ID != rows[0].ID {
		t.Fatal("wrong receipt identity", err)
	}
}
