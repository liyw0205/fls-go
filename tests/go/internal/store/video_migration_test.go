package store

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestSchemaTenUpgradePreservesAccountAndTasks(t *testing.T) {
	root := t.TempDir()
	old := versionStoreTest(t, root, 9)
	execTest(t, old.DB, "INSERT INTO auth_admin(singleton,credential_hash,revision,created_at,credentials_version,username) VALUES(1,?,7,1700000000,2,'admin')", strings.Repeat("x", 100))
	execTest(t, old.DB, "INSERT INTO tasks(id,name,command,created_at,updated_at) VALUES('retained-task','Retained','printf retained','2026-12-11T00:00:00Z','2026-12-11T00:00:00Z')")
	old.Close()
	s := openTest(t, root)
	var revision, version int
	var name, command string
	if err := s.DB.QueryRow("SELECT username,revision,credentials_version FROM auth_admin").Scan(&name, &revision, &version); err != nil || name != "admin" || revision != 7 || version != 2 {
		t.Fatal("account changed", err)
	}
	if err := s.DB.QueryRow("SELECT command FROM tasks WHERE id='retained-task'").Scan(&command); err != nil || command != "printf retained" {
		t.Fatal("task changed", err)
	}
	var notification, bots string
	if err := s.DB.QueryRow("SELECT notification_state,bots_state FROM onboarding_state").Scan(&notification, &bots); err != nil || notification != "not_required" || bots != "not_required" {
		t.Fatal("existing account was forced through onboarding", notification, bots, err)
	}
	id := "fav_" + strings.Repeat("a", 32)
	execTest(t, s.DB, "INSERT INTO video_favorites(id,principal,source_id,url,title,created_at,updated_at) VALUES(?,'admin','missav','https://example.invalid/synthetic','Retained favorite','2026-12-11T00:00:00Z','2026-12-11T00:00:00Z')", id)
	for _, query := range []string{"UPDATE video_favorites SET revision=0", "UPDATE video_favorites SET source_id='other'", "UPDATE video_favorites SET id='invalid'", "UPDATE video_favorites SET title=''"} {
		if _, err := s.DB.Exec(query); err == nil {
			t.Fatal("invalid state accepted", query)
		}
	}
}

func TestSchemaTwentyFivePreservesOnboardingStatesAndEvidenceConstraints(t *testing.T) {
	for _, status := range []string{"pending", "skipped", "not_required"} {
		t.Run(status, func(t *testing.T) {
			root := t.TempDir()
			old := versionStoreTest(t, root, 24)
			execTest(t, old.DB, "UPDATE onboarding_state SET notification_state=?,bots_state=?,revision=7,updated_at='2026-12-13T00:00:00Z'", status, status)
			old.Close()
			s := openTest(t, root)
			var notification, bots, updated string
			var revision int
			var count int
			if err := s.DB.QueryRow("SELECT notification_state,bots_state,revision,updated_at FROM onboarding_state").Scan(&notification, &bots, &revision, &updated); err != nil || notification != status || bots != status || revision != 7 || updated != "2026-12-13T00:00:00Z" {
				t.Fatal("upgrade changed original steps", notification, bots, revision, updated, err)
			}
			if err := s.DB.QueryRow("SELECT count(*) FROM onboarding_state WHERE notification_channel_id IS NOT NULL OR notification_job_id IS NOT NULL").Scan(&count); err != nil || count != 0 {
				t.Fatal("upgrade invented configuration", err)
			}
			for _, query := range []string{
				"UPDATE onboarding_state SET notification_state='configured'",
				"UPDATE onboarding_state SET bots_state='configured'",
				"UPDATE onboarding_state SET notification_channel_id='channel'",
			} {
				if _, err := s.DB.Exec(query); err == nil {
					t.Fatal("invalid evidence accepted", query)
				}
			}
			entries, err := filepath.Glob(filepath.Join(root, "data", "migration-checkpoints", "*", "manifest.json"))
			if err != nil || len(entries) != 1 {
				t.Fatal("upgrade lost checkpoint", entries, err)
			}
		})
	}
}
