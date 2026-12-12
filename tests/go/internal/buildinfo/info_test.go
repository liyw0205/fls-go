package buildinfo

import (
	"encoding/hex"
	"testing"

	"fls-go/internal/schema"
)

func TestCurrent(t *testing.T) {
	info := Current()
	if info.Version == "" || info.Commit == "" || info.Platform == "" {
		t.Fatalf("missing version metadata: %+v", info)
	}
	if info.SchemaMin != schema.Current().Min || info.SchemaMax != schema.Current().Max {
		t.Fatal("version metadata differs from database compatibility")
	}
	if digest, err := hex.DecodeString(info.WebSHA256); err != nil || len(digest) != 32 {
		t.Fatalf("invalid embedded web digest: %s", info.WebSHA256)
	}
}
