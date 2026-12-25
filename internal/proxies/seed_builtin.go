package proxies

import (
	"context"
	"encoding/json"
	"time"
)

const builtinSeedSettingKey = "builtin_github_proxies_seeded"

// builtinGitHubProxies are default GitHub URL-prefix accelerators managed directly
// in Proxy Management so users can edit or delete them like any other proxy.
// Only verified working GitHub release download accelerators are included by default.
var builtinGitHubProxies = []struct{ ID, Name, URL string }{
	{"proxy_00000000000000000000b003", "GitHub 加速 · ghproxy.net", "https://ghproxy.net"},
	{"proxy_00000000000000000000b001", "GitHub 加速 · gh-proxy.com", "https://gh-proxy.com"},
	{"proxy_00000000000000000000b004", "GitHub 加速 · ghproxy.icu", "https://ghproxy.icu"},
}

// EnsureBuiltinSeeds inserts the built-in GitHub accelerators once per instance.
// Existing instances that were seeded with the legacy broken ghfast.top entry have
// just that broken default removed once; user-deleted working seeds never come back.
func (s *Service) EnsureBuiltinSeeds(ctx context.Context) {
	tx, err := s.database.DB.BeginTx(ctx, nil)
	if err != nil {
		return
	}
	defer tx.Rollback()

	var rev int64
	var raw string
	if err := tx.QueryRowContext(ctx, "SELECT revision,value_json FROM settings WHERE singleton=1").Scan(&rev, &raw); err != nil {
		return
	}
	all := map[string]any{}
	_ = json.Unmarshal([]byte(raw), &all)
	changed := false
	if seeded, ok := all[builtinSeedSettingKey].(bool); !ok || !seeded {
		now := time.Now().UTC().Format(time.RFC3339Nano)
		for _, item := range builtinGitHubProxies {
			_, _ = tx.ExecContext(ctx, `INSERT OR IGNORE INTO proxies(id,name,type,host,port,username,password_cipher,url,enabled,revision,created_at,updated_at) VALUES(?,?,'github','',NULL,'',NULL,?,1,1,?,?)`,
				item.ID, item.Name, item.URL, now, now)
		}
		all[builtinSeedSettingKey] = true
		changed = true
	}
	if cleaned, ok := all["builtin_github_proxies_cleaned_v2"].(bool); !ok || !cleaned {
		// Remove only the legacy built-in ghfast.top row that never had any tasks bound.
		_, _ = tx.ExecContext(ctx, `DELETE FROM proxies WHERE id='proxy_00000000000000000000b002' AND type='github' AND revision=1 AND NOT EXISTS (SELECT 1 FROM tasks WHERE tasks.proxy_id=proxies.id)`)
		all["builtin_github_proxies_cleaned_v2"] = true
		changed = true
	}
	if !changed {
		return
	}
	data, err := json.Marshal(all)
	if err != nil {
		return
	}
	if _, err := tx.ExecContext(ctx, "UPDATE settings SET value_json=?, revision=? WHERE singleton=1", string(data), rev+1); err != nil {
		return
	}
	_ = tx.Commit()
}
