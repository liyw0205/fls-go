package serviceproxy

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"fls-go/internal/store"
)

func TestBuiltinAcceleratorBindingsAndDirectFallback(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	m := New(db)
	saved, err := m.Save(ctx, Bindings{"panel_update": "builtin:gh-proxy", "online_scripts": "builtin:ghproxy-net", "bots": "", "unknown_scope": "builtin:ghfast"})
	if err != nil {
		t.Fatal(err)
	}
	if len(saved) != 2 || saved["panel_update"] != "builtin:gh-proxy" || saved["online_scripts"] != "builtin:ghproxy-net" {
		t.Fatalf("unexpected bindings: %+v", saved)
	}
	prefix, err := m.GitPrefix(ctx, "panel_update")
	if err != nil || prefix != "https://gh-proxy.com/" {
		t.Fatalf("GitPrefix got %q err %v", prefix, err)
	}
	prefix, err = m.GitPrefix(ctx, "online_scripts")
	if err != nil || prefix != "https://ghproxy.net/" {
		t.Fatalf("online GitPrefix got %q err %v", prefix, err)
	}
	// Built-in URL prefix accelerators do not install an HTTP CONNECT proxy.
	client, err := m.HTTPClient(ctx, "panel_update", 0)
	if err != nil {
		t.Fatal(err)
	}
	if tr, ok := client.Transport.(*http.Transport); ok && tr.Proxy != nil {
		t.Fatal("builtin accelerator must not set HTTP proxy transport")
	}
	if _, err := m.Save(ctx, Bindings{"bots": "builtin:gh-proxy"}); err == nil {
		t.Fatal("bots scope must reject URL accelerator bindings")
	}
	if _, err := m.Save(ctx, Bindings{"panel_update": "builtin:unknown"}); err == nil {
		t.Fatal("unknown builtin accelerator accepted")
	}
	saved, err = m.Save(ctx, Bindings{"panel_update": ""})
	if err != nil || len(saved) != 0 {
		t.Fatalf("direct binding failed: %+v %v", saved, err)
	}
	prefix, err = m.GitPrefix(ctx, "panel_update")
	if err != nil || prefix != "" {
		t.Fatalf("direct GitPrefix should be empty, got %q", prefix)
	}
}

func TestLegacyCustomGithubProxyIsNotRewritten(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	m := New(db)
	legacyID := "proxy_00000000000000000000b001"
	_, err = db.DB.ExecContext(ctx, `INSERT INTO proxies(id,name,type,host,port,username,password_cipher,url,enabled,revision,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
		legacyID, "自定义旧源", "github", "", nil, "", nil, "https://mirror.example/custom", true, 1, "2026-12-01T00:00:00Z", "2026-12-01T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	saved, err := m.Save(ctx, Bindings{"panel_update": legacyID})
	if err != nil {
		t.Fatal(err)
	}
	if saved["panel_update"] != legacyID {
		t.Fatalf("custom legacy binding was rewritten: %+v", saved)
	}
	prefix, err := m.GitPrefix(ctx, "panel_update")
	if err != nil || prefix != "https://mirror.example/custom/" {
		t.Fatalf("custom legacy prefix got %q err %v", prefix, err)
	}
}

func TestSaveOtherScopeWithStaleBindings(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	m := New(db)
	for _, stale := range []string{"proxy_" + "11111111111111111111111111111111", "builtin:removed", "old-invalid-id"} {
		t.Run(stale, func(t *testing.T) {
			settings, _ := json.Marshal(map[string]any{SettingKey: Bindings{"bots": stale}, "unrelated": true})
			if _, err := db.DB.ExecContext(ctx, "UPDATE settings SET value_json=? WHERE singleton=1", string(settings)); err != nil {
				t.Fatal(err)
			}
			saved, err := m.Save(ctx, Bindings{"bots": stale, "panel_update": "builtin:gh-proxy"})
			if err != nil || saved["panel_update"] != "builtin:gh-proxy" {
				t.Fatalf("stale other scope blocked save: %+v %v", saved, err)
			}
			if saved["bots"] != stale {
				t.Fatalf("unchanged stale binding should remain visible for fallback warning: %+v", saved)
			}
			var raw string
			if err := db.DB.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE singleton=1").Scan(&raw); err != nil {
				t.Fatal(err)
			}
			var all map[string]any
			if json.Unmarshal([]byte(raw), &all) != nil || all["unrelated"] != true {
				t.Fatalf("unrelated settings lost: %s", raw)
			}
		})
	}
}

func TestUnavailableBindingProvidesDirectHTTPClient(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	settings, _ := json.Marshal(map[string]any{SettingKey: Bindings{"panel_update": "proxy_11111111111111111111111111111111"}})
	if _, err := db.DB.ExecContext(ctx, "UPDATE settings SET value_json=? WHERE singleton=1", string(settings)); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer server.Close()
	client, err := New(db).HTTPClient(ctx, "panel_update", time.Second)
	if err != nil || client == nil {
		t.Fatalf("unavailable optional proxy blocked direct client: %v", err)
	}
	response, err := client.Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("direct request failed: %d", response.StatusCode)
	}
}

func TestLegacyBuiltinBindingsMigrateWithoutOverwritingCustomRows(t *testing.T) {
	for _, test := range []struct {
		name, address string
		enabled       bool
		want          string
	}{
		{"missing", "", false, "builtin:gh-proxy"},
		{"matching", "https://gh-proxy.com", true, "builtin:gh-proxy"},
		{"disabled", "https://gh-proxy.com", false, "proxy_00000000000000000000b001"},
		{"custom", "https://custom.example/prefix", true, "proxy_00000000000000000000b001"},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			db, err := store.Open(ctx, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			id := "proxy_00000000000000000000b001"
			if test.address != "" {
				_, err := db.DB.Exec(`INSERT INTO proxies(id,name,type,host,port,username,password_cipher,url,enabled,revision,created_at,updated_at) VALUES(?,'old','github','',NULL,'',NULL,?, ?,1,?,?)`, id, test.address, test.enabled, "2026-12-01T00:00:00Z", "2026-12-01T00:00:00Z")
				if err != nil {
					t.Fatal(err)
				}
			}
			raw, _ := json.Marshal(map[string]any{SettingKey: Bindings{"panel_update": id}})
			if _, err := db.DB.Exec("UPDATE settings SET value_json=? WHERE singleton=1", string(raw)); err != nil {
				t.Fatal(err)
			}
			m := New(db)
			bindings, err := m.Read(ctx)
			if err != nil || bindings["panel_update"] != test.want {
				t.Fatalf("migration: %+v %v", bindings, err)
			}
			saved, err := m.Save(ctx, Bindings{"panel_update": id, "online_scripts": "builtin:ghproxy-net"})
			if err != nil || saved["panel_update"] != test.want {
				t.Fatalf("migration save: %+v %v", saved, err)
			}
		})
	}
}

func TestAllBuiltinSourcesRemainPrefixesAndNewInvalidBindingsAreRejected(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	m := New(db)
	for _, source := range BuiltinSourceList() {
		if _, err := m.Save(ctx, Bindings{"panel_update": source.ID, "online_scripts": source.ID}); err != nil {
			t.Fatal(err)
		}
		for _, scope := range []string{"panel_update", "online_scripts"} {
			prefix, err := m.GitPrefix(ctx, scope)
			if err != nil || prefix != source.Base {
				t.Fatalf("%s prefix %q %v", source.ID, prefix, err)
			}
			client, err := m.HTTPClient(ctx, scope, time.Second)
			if err != nil || client.Transport.(*http.Transport).Proxy != nil {
				t.Fatalf("%s became network proxy", source.ID)
			}
		}
	}
	for _, binding := range []Bindings{
		{"bots": "builtin:gh-proxy"},
		{"auth_telegram": "builtin:ghproxy-net"},
		{"panel_update": "builtin:unknown"},
		{"online_scripts": "bad-id"},
		{"online_scripts": "proxy_99999999999999999999999999999999"},
	} {
		if _, err := m.Save(ctx, binding); err == nil {
			t.Fatalf("new invalid binding accepted: %+v", binding)
		}
	}
}
