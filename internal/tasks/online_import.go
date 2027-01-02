package tasks

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"fls-go/internal/operations"
	"fls-go/internal/taskcommand"
)

const onlineImportKind = "online_scripts.tasks.import"

var ErrOnlineVersion = errors.New("online script version changed")

func (s *Service) ImportOnline(ctx context.Context, request operations.Request, scriptID, version string, metadata, taskJSON []byte, indexes []int, enabled bool) (operations.Receipt, error) {
	if !onlineScriptID(scriptID) || !digestString(version) || len(metadata)+len(taskJSON) > operations.MaxJSON || len(indexes) == 0 || len(indexes) > 100 {
		return operations.Receipt{}, ErrInvalid
	}
	indexes = append([]int(nil), indexes...)
	sort.Ints(indexes)
	for i, index := range indexes {
		if index < 1 || i > 0 && indexes[i-1] == index {
			return operations.Receipt{}, ErrInvalid
		}
	}
	options, err := json.Marshal(struct {
		Version string `json:"version"`
		Indexes []int  `json:"indexes"`
		Enabled bool   `json:"enabled"`
	}{version, indexes, enabled})
	if err != nil {
		return operations.Receipt{}, err
	}
	request.Intent = operations.Intent{
		Kind: onlineImportKind, ResourceType: "online_script", ResourceID: scriptID,
		Versions: map[string]string{"script": version}, Options: options,
	}
	changed := false
	receipt, err := s.withTaskChange(func(_ func(context.Context, *sql.Tx, string, string) error) (operations.Receipt, error) {
		return s.ops.Execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
			var currentVersion, currentMetadata, currentTasks string
			if err := tx.QueryRowContext(ctx, "SELECT version,cache_json,tasks_json FROM online_scripts WHERE id=?", scriptID).Scan(&currentVersion, &currentMetadata, &currentTasks); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return operations.Change{}, operations.ErrNotFound
				}
				return operations.Change{}, err
			}
			if currentVersion != version || !bytes.Equal([]byte(currentMetadata), metadata) || !bytes.Equal([]byte(currentTasks), taskJSON) || onlineDigest(metadata, taskJSON) != version {
				return operations.Change{}, ErrOnlineVersion
			}
			var definitions []OnlineTask
			if json.Unmarshal(taskJSON, &definitions) != nil || definitions == nil || len(definitions) > 100 {
				return operations.Change{}, operations.ErrCorrupt
			}
			selected := make(map[int]bool, len(indexes))
			for _, index := range indexes {
				if index > len(definitions) {
					return operations.Change{}, ErrInvalid
				}
				selected[index] = true
			}
			items := make([]map[string]string, 0, len(indexes))
			imported, skipped := 0, 0
			now := s.currentTime().UTC().Format(time.RFC3339Nano)
			for i, definition := range definitions {
				index := i + 1
				if !selected[index] {
					continue
				}
				input := Input{Name: definition.Name, Remark: definition.Remark, Command: definition.Command, Cron: definition.Cron, Notify: Notify{Mode: "none", IDs: []string{}}, RandomDelay: Delay{Mode: "none"}, Retry: Retry{Attempts: 0, IntervalSeconds: 60}}
				if definition.ConfigPath != "" {
					configPath := definition.ConfigPath
					input.ConfigPath = &configPath
				}
				active := enabled
				input.Enabled = &active
				if len(definition.Variables) > 0 {
					patch := make(map[string]*string, len(definition.Variables))
					for key, value := range definition.Variables {
						stored := value
						patch[key] = &stored
					}
					input.Env = &patch
				}
				input, err = normalize(input)
				if err != nil {
					return operations.Change{}, ErrInvalid
				}
				if err := taskcommand.CheckPlatform(input.Command); err != nil {
					skipped++
					items = append(items, map[string]string{"name": input.Name, "state": "runtime_unsupported"})
					continue
				}
				id, err := newID()
				if err != nil {
					return operations.Change{}, err
				}
				stableKey := fmt.Sprintf("%s:%d:%s", scriptID, index, input.Name)
				result, err := tx.ExecContext(ctx, `INSERT INTO tasks(id,name,remark,command,cron,config_path,collection_id,proxy_id,enabled,pinned,notify_json,delay_json,retry_json,online_script_id,online_task_key,created_at,updated_at)
VALUES(?,?,?,?,?, ?,NULL,NULL,?,0,'{"mode":"none","ids":[]}','{"mode":"none","seconds":0}','{"attempts":0,"interval_seconds":60}',?,?,?,?)
ON CONFLICT(online_script_id,online_task_key) DO NOTHING`, id, input.Name, input.Remark, input.Command, input.Cron, input.ConfigPath, enabled, scriptID, stableKey, now, now)
				if err != nil {
					return operations.Change{}, err
				}
				count, err := result.RowsAffected()
				if err != nil {
					return operations.Change{}, err
				}
				if count == 0 {
					skipped++
					items = append(items, map[string]string{"name": input.Name, "state": "already_imported"})
					continue
				}
				if err := s.env(ctx, tx, id, input.Env); err != nil {
					return operations.Change{}, err
				}
				changed = true
				imported++
				items = append(items, map[string]string{"name": input.Name, "task_id": id, "state": "imported"})
			}
			result, _ := json.Marshal(map[string]any{"script_id": scriptID, "version": version, "imported": imported, "skipped": skipped, "enabled": enabled, "tasks": items})
			return operations.Change{Result: result}, nil
		})
	})
	if err == nil && changed && s.scheduler != nil {
		s.scheduler.RequestReload()
	}
	return receipt, err
}

func onlineScriptID(value string) bool {
	if value == "" || len(value) > 200 || !utf8.ValidString(value) || !((value[0] >= 'a' && value[0] <= 'z') || (value[0] >= 'A' && value[0] <= 'Z') || value[0] >= '0' && value[0] <= '9') {
		return false
	}
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._-", r)) {
			return false
		}
	}
	return true
}

func digestString(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' && r < 'a' || r > 'f' {
			return false
		}
	}
	return true
}

func onlineDigest(metadata, tasks []byte) string {
	value := make([]byte, 0, len(metadata)+len(tasks))
	value = append(value, metadata...)
	value = append(value, tasks...)
	hash := sha256.Sum256(value)
	return hex.EncodeToString(hash[:])
}
