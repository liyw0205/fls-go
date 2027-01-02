package onlinescripts

import (
	"encoding/json"
	"sort"
	"time"
)

type TaskSummary struct {
	Name         string   `json:"name"`
	Cron         string   `json:"cron"`
	Command      string   `json:"command"`
	Remark       string   `json:"remark"`
	ConfigPath   string   `json:"config_path"`
	VariableKeys []string `json:"variable_keys"`
}

type Script struct {
	ID      string `json:"id"`
	Version string `json:"version"`
	Name    string `json:"name"`
	Type    string `json:"type"`
	// Category 是脚本源给出的分类名（如「签到」「网盘」），始终输出；
	// 空字符串表示源没有提供分类，界面归入「未分类」。
	Category  string        `json:"category"`
	LinkName  string        `json:"link_name"`
	Install   string        `json:"install"`
	DocLink   string        `json:"doc_link"`
	TaskCount int           `json:"task_count"`
	Tasks     []TaskSummary `json:"tasks"`
}

// ScriptCategory 是目录内一个分类的计数，Name 为空表示未分类。
type ScriptCategory struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

type Source struct {
	ID           string         `json:"id"`
	URL          string         `json:"url"`
	Version      string         `json:"version"`
	SyncStatus   string         `json:"sync_status"`
	SyncMessage  string         `json:"sync_message"`
	LastSyncedAt *time.Time     `json:"last_synced_at"`
	Presets      []PresetSource `json:"presets,omitempty"`
}

type Catalog struct {
	Source Source   `json:"source"`
	Items  []Script `json:"items"`
	// Categories 汇总当前搜索条件下目录里的分类，供前端分类筛选使用。
	Categories []ScriptCategory `json:"categories"`
	Page       int              `json:"page"`
	PageSize   int              `json:"page_size"`
	Total      int              `json:"total"`
}

type taskDefinition struct {
	Name       string          `json:"name"`
	Cron       string          `json:"cron"`
	Command    string          `json:"command"`
	Remark     string          `json:"remark"`
	ConfigPath string          `json:"config_path"`
	Enabled    *bool           `json:"enabled,omitempty"`
	Variables  json.RawMessage `json:"var,omitempty"`
}

type sourceItem struct {
	ID        string           `json:"id"`
	Version   string           `json:"-"`
	Name      string           `json:"name"`
	Type      string           `json:"type"`
	Category  string           `json:"category,omitempty"`
	Link      string           `json:"link"`
	LinkName  string           `json:"link_name"`
	Install   string           `json:"install"`
	DocLink   string           `json:"doc_link"`
	TaskLink  string           `json:"task_link"`
	Tasks     []taskDefinition `json:"task_cron,omitempty"`
	CreatedAt string           `json:"created_at,omitempty"`
	UpdatedAt string           `json:"updated_at,omitempty"`
}

type sourceItemWire struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Type      string          `json:"type"`
	Category  string          `json:"category"`
	Link      string          `json:"link"`
	LinkName  string          `json:"link_name"`
	Install   string          `json:"install"`
	DocLink   string          `json:"doc_link"`
	TaskLink  string          `json:"task_link"`
	TaskCron  json.RawMessage `json:"task_cron"`
	CreatedAt string          `json:"created_at"`
	UpdatedAt string          `json:"updated_at"`
}

func (item sourceItem) public() Script {
	tasks := make([]TaskSummary, 0, len(item.Tasks))
	for _, task := range item.Tasks {
		var variables map[string]json.RawMessage
		_ = json.Unmarshal(task.Variables, &variables)
		keys := make([]string, 0, len(variables))
		for key := range variables {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		tasks = append(tasks, TaskSummary{
			Name: task.Name, Cron: task.Cron, Command: task.Command, Remark: task.Remark,
			ConfigPath: task.ConfigPath, VariableKeys: keys,
		})
	}
	if tasks == nil {
		tasks = []TaskSummary{}
	}
	return Script{ID: item.ID, Version: item.Version, Name: item.Name, Type: item.Type, Category: item.Category, LinkName: item.LinkName, Install: item.Install, DocLink: item.DocLink, TaskCount: len(tasks), Tasks: tasks}
}
