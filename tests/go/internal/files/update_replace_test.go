package files

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestReplaceUpdateEvidenceRequiresOriginalIdentitiesAndThreeNames(t *testing.T) {
	before := Snapshot{identity: strings.Repeat("a", 64), Version: strings.Repeat("b", 64), Data: []byte("original")}
	after := Snapshot{identity: strings.Repeat("c", 64), Version: strings.Repeat("d", 64), Data: []byte("replacement")}
	record := UpdateRecord{Protocol: replaceProtocol, BeforeIdentity: before.identity, BeforeVersion: before.Version, AfterIdentity: after.identity, AfterVersion: after.Version, ContentSHA256: writeHash(string(after.Data))}
	for _, test := range []struct {
		name              string
		target            Snapshot
		temporary, backup *Snapshot
		state             string
	}{
		{"prepared", before, &after, nil, UpdateNotApplied},
		{"replaced", after, nil, &before, UpdateApplied},
		{"no backup is not proof", after, nil, nil, ""},
		{"missing prepared file", before, nil, nil, ""},
		{"backup before replacement", before, &after, &before, ""},
		{"both new names", after, &after, &before, ""},
		{"old temporary is not backup", after, &before, nil, ""},
		{"unrelated backup", after, nil, &after, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			state, err := replaceState(record, test.target, test.temporary, test.backup)
			if state != test.state || test.state == "" && !errors.Is(err, ErrUpdateUnknown) || test.state != "" && err != nil {
				t.Fatal(state, err)
			}
		})
	}
	for _, field := range []string{"identity", "version", "content"} {
		changed := after
		switch field {
		case "identity":
			changed.identity = strings.Repeat("e", 64)
		case "version":
			changed.Version = strings.Repeat("e", 64)
		case "content":
			changed.Data = []byte("different")
		}
		if _, err := replaceState(record, changed, nil, &before); !errors.Is(err, ErrUpdateUnknown) {
			t.Fatal("changed applied evidence accepted", field, err)
		}
		if _, err := replaceState(record, before, &changed, nil); !errors.Is(err, ErrUpdateUnknown) {
			t.Fatal("changed prepared evidence accepted", field, err)
		}
	}
}

func TestFileUpdateProtocolRetainsLegacyRecordEncoding(t *testing.T) {
	r := UpdateRecord{Path: "content", Temporary: strings.Repeat("a", 64) + ".tmp", BeforeVersion: strings.Repeat("b", 64), AfterVersion: strings.Repeat("c", 64), ParentIdentity: strings.Repeat("d", 64), StageIdentity: strings.Repeat("e", 64), BeforeIdentity: strings.Repeat("f", 64), AfterIdentity: strings.Repeat("a", 64), ContentSHA256: strings.Repeat("b", 64)}
	legacy, err := json.Marshal(r)
	if err != nil || strings.Contains(string(legacy), "protocol") || !validUpdate(r) {
		t.Fatal("legacy record changed", err)
	}
	r.Protocol = replaceProtocol
	if !validUpdate(r) {
		t.Fatal("replacement protocol rejected")
	}
	r.Protocol = "unregistered-protocol"
	if validUpdate(r) {
		t.Fatal("unknown physical protocol accepted")
	}
}
