package envmanage

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"fls-go/internal/operations"
)

func TestPreviewImportIsReadOnlyAndUsesTheApplyRules(t *testing.T) {
	f := newEnvFixture(t)
	if _, err := f.svc.Write(f.ctx, f.request("environment.create", "A", 0), "A", Input{Value: "original"}); err != nil {
		t.Fatal(err)
	}
	input := ImportInput{Text: "# comment\r\nB='private\nnext'\n\nexport A=changed\n"}
	preview, err := f.svc.PreviewImport(f.ctx, input)
	if err != nil || preview.Created != 1 || preview.Skipped != 1 || len(preview.Items) != 2 || preview.Items[0].Line != 2 || preview.Items[1].Line != 5 || !preview.Items[1].Conflict {
		t.Fatalf("incorrect preview: %+v %v", preview, err)
	}
	data, _ := json.Marshal(preview)
	if strings.Contains(string(data), "private") || strings.Contains(string(data), "changed") {
		t.Fatal("preview exposed a value")
	}
	input.Conflict = "overwrite"
	preview, err = f.svc.PreviewImport(f.ctx, input)
	if err != nil || preview.Updated != 1 || preview.Skipped != 0 {
		t.Fatal("overwrite preview", err)
	}
	if rows, err := f.svc.Export(f.ctx, "", true); err != nil || len(rows) != 1 || rows[0].Value != "original" {
		t.Fatal("preview changed existing data", err)
	}
	if len(preview.PreviewHash) != 64 {
		t.Fatal("missing preview hash")
	}
	input.PreviewHash = preview.PreviewHash
	receipt, err := f.svc.Import(f.ctx, f.request("environment.import", "import", 0), input)
	if err != nil {
		t.Fatal(err)
	}
	var actual ImportResult
	if err := json.Unmarshal(receipt.Result, &actual); err != nil || actual.Updated != 1 || actual.Created != 1 || len(actual.Items) != 2 || actual.Items[1].Revision != preview.Items[1].Revision {
		t.Fatalf("apply differs from preview: %+v %v", actual, err)
	}
	if _, err := f.svc.Import(f.ctx, f.request("environment.import", "import", 0), input); !errors.Is(err, ErrStale) {
		t.Fatal("accepted stale preview", err)
	}
	for _, invalid := range []ImportInput{{Text: "# comment\nA=x\nA=private"}, {Text: "A=x\n\nB='private"}, {Items: []ImportItem{{Key: "A"}, {Key: "B"}, {Key: "B", Value: "private"}}}} {
		p, err := f.svc.PreviewImport(f.ctx, invalid)
		if err != nil || p.ErrorLine != 3 || p.ErrorCode == "" || len(p.Items) != 0 {
			t.Fatalf("preview invalid input: %+v %v", p, err)
		}
		if _, err := f.svc.Import(f.ctx, f.request("environment.import", "import", 0), invalid); !errors.Is(err, ErrInvalid) {
			t.Fatal("accepted invalid input", err)
		}
	}
}

func TestBatchScopedExportAndRecreatedKeys(t *testing.T) {
	f := newEnvFixture(t)
	if _, err := f.svc.CreateGroup(f.ctx, f.request("environment.group.create", "group", 0), GroupInput{Name: "target"}); err != nil {
		t.Fatal(err)
	}
	groups, err := f.svc.ListGroups(f.ctx)
	if err != nil || len(groups) != 1 {
		t.Fatal(err)
	}
	id := groups[0].ID
	if _, err := f.svc.Import(f.ctx, f.request("environment.import", "import", 0), ImportInput{Text: "A=private\nB=second\nC=kept"}); err != nil {
		t.Fatal(err)
	}
	rows, err := f.svc.List(f.ctx)
	if err != nil || len(rows) != 3 || rows[0].ID == rows[1].ID || rows[0].ID == "" {
		t.Fatal("missing stable IDs", err)
	}
	move := BatchInput{Action: "move", GroupID: &id, Items: []BatchItem{{ID: rows[0].ID, Revision: 1}, {ID: rows[1].ID, Revision: 2}}}
	req := f.request("environment.batch.move", "batch", 0)
	if _, err := f.svc.Batch(f.ctx, req, move); !errors.Is(err, ErrStale) {
		t.Fatal("accepted stale batch", err)
	}
	if group, err := f.svc.Export(f.ctx, id, true); err != nil || len(group) != 0 {
		t.Fatal("partial batch", err)
	}
	move.Items[1].Revision = 1
	saved, err := f.svc.Batch(f.ctx, req, move)
	if err != nil {
		t.Fatal(err)
	}
	if replay, err := f.svc.Batch(f.ctx, req, move); err != nil || replay.ID != saved.ID {
		t.Fatal("replay", err)
	}
	move.GroupID = nil
	if _, err := f.svc.Batch(f.ctx, req, move); !errors.Is(err, operations.ErrConflict) {
		t.Fatal("group conflict", err)
	}
	record, err := f.svc.RecordExport(f.ctx, f.request("environment.export", "export", 0), id, true)
	var result struct {
		ScopeHash string `json:"scope_hash"`
	}
	if err != nil || json.Unmarshal(record.Result, &result) != nil || len(result.ScopeHash) != 64 {
		t.Fatal("missing scope hash", err)
	}
	if group, err := f.svc.ExportRecorded(f.ctx, id, true, result.ScopeHash); err != nil || len(group) != 2 || group[0].Value != "private" || group[1].Value != "second" {
		t.Fatal("move lost values", err)
	}
	if _, err := f.svc.ExportRecorded(f.ctx, id, false, result.ScopeHash); !errors.Is(err, ErrStale) {
		t.Fatal("wrong format", err)
	}
	if _, err := f.svc.ExportRecorded(f.ctx, "", true, result.ScopeHash); !errors.Is(err, ErrStale) {
		t.Fatal("wrong scope", err)
	}
	remove := BatchInput{Action: "delete", Items: []BatchItem{{ID: rows[0].ID, Revision: 2}, {ID: rows[1].ID, Revision: 2}}}
	if _, err := f.svc.Batch(f.ctx, f.request("environment.batch.delete", "batch", 0), remove); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.ExportRecorded(f.ctx, id, true, result.ScopeHash); !errors.Is(err, ErrStale) {
		t.Fatal("changed rows", err)
	}
	if _, err := f.svc.Write(f.ctx, f.request("environment.create", "A", 0), "A", Input{Value: "new"}); err != nil {
		t.Fatal(err)
	}
	current, err := f.svc.List(f.ctx)
	if err != nil || len(current) != 2 || current[0].ID == rows[0].ID || current[0].Revision != 3 || current[1].Key != "C" {
		t.Fatal("recreated key lost generation", current, err)
	}
}

func TestRequestReplayBindsGroupAndImportContents(t *testing.T) {
	f := newEnvFixture(t)
	req := f.request("environment.group.create", "group", 0)
	input := GroupInput{Name: "app", Prefix: "API_"}
	group, err := f.svc.CreateGroup(f.ctx, req, input)
	if err != nil {
		t.Fatal(err)
	}
	if replay, err := f.svc.CreateGroup(f.ctx, req, input); err != nil || replay.ID != group.ID {
		t.Errorf("group creation replay: %v", err)
	}
	input.Prefix = "NEW_"
	if _, err := f.svc.CreateGroup(f.ctx, req, input); !errors.Is(err, operations.ErrConflict) {
		t.Errorf("changed prefix: %v", err)
	}
	var created struct {
		Group Group `json:"group"`
	}
	if err := json.Unmarshal(group.Result, &created); err != nil {
		t.Fatal(err)
	}
	id := created.Group.ID
	input.Revision = 1
	update := f.request("environment.group.update", id, 1)
	if _, err := f.svc.UpdateGroup(f.ctx, update, id, input); err != nil {
		t.Fatal(err)
	}
	input.Remark = "changed"
	if _, err := f.svc.UpdateGroup(f.ctx, update, id, input); !errors.Is(err, operations.ErrConflict) {
		t.Errorf("changed group remark: %v", err)
	}
	write := f.request("environment.create", "A", 0)
	if _, err := f.svc.Write(f.ctx, write, "A", Input{Value: "private"}); err != nil {
		t.Fatal(err)
	}
	for _, groupID := range []string{"", id} {
		if _, err := f.svc.Write(f.ctx, write, "A", Input{Value: "private", SetGroup: true, GroupID: groupID}); !errors.Is(err, operations.ErrConflict) {
			t.Errorf("changed group selection: %v", err)
		}
	}
	importReq := f.request("environment.import", "import", 0)
	first := ImportInput{Text: "B=private"}
	saved, err := f.svc.Import(f.ctx, importReq, first)
	if err != nil {
		t.Fatal(err)
	}
	if replay, err := f.svc.Import(f.ctx, importReq, first); err != nil || replay.ID != saved.ID || strings.Contains(string(replay.Result), "private") {
		t.Fatalf("replay: %v", err)
	}
	for _, changed := range []ImportInput{{Text: "B=other"}, {Items: []ImportItem{{Key: "C", Value: "private"}}}, {Text: first.Text, GroupID: &id}} {
		if _, err := f.svc.Import(f.ctx, importReq, changed); !errors.Is(err, operations.ErrConflict) {
			t.Errorf("changed import: %v", err)
		}
	}
}
