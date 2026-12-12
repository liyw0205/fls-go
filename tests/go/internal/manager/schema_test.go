package manager

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"fls-go/internal/schema"
)

func TestReadOnlyDatabaseSchemaGate(t *testing.T) {
	for _, version := range []int{0, 1, 2, 3, 4, 5, 6, 7, -1} {
		for _, journal := range []string{"", "panel.sqlite-journal", "panel.sqlite-wal", "panel.sqlite-shm"} {
			root := t.TempDir()
			header := make([]byte, 100)
			copy(header, "SQLite format 3\x00")
			binary.BigEndian.PutUint32(header[60:64], uint32(version))
			path := filepath.Join(root, "data/panel.sqlite")
			writeTestFile(t, path, header, 0600)
			if journal != "" {
				writeTestFile(t, filepath.Join(root, "data", journal), []byte("pending database state"), 0600)
			}
			err := checkDatabaseSchema(root, schema.Range{Min: 0, Max: 2})
			valid := version >= 0 && version <= 2 && journal == ""
			if (err == nil) != valid {
				t.Fatalf("version=%d journal=%q: %v", version, journal, err)
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(after, header) {
				t.Fatal("schema gate changed the database", err)
			}
		}
	}
	for _, value := range [][]byte{nil, []byte("broken database"), make([]byte, 100)} {
		root := t.TempDir()
		writeTestFile(t, filepath.Join(root, "data/panel.sqlite"), value, 0600)
		if err := checkDatabaseSchema(root, schema.Current()); err == nil {
			t.Fatal("accepted malformed database")
		}
	}
	root := t.TempDir()
	missing := filepath.Join(root, "missing")
	if err := checkDatabaseSchema(missing, schema.Range{Max: 2}); err != nil {
		t.Fatal("rejected fresh data-dir", err)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatal("inspection created data-dir", err)
	}
	if err := checkDatabaseSchema(missing, schema.Range{Min: 1, Max: 2}); err == nil {
		t.Fatal("accepted incompatible fresh data-dir")
	}
}
