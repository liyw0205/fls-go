package bots

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"fls-go/internal/jobs"
	"fls-go/internal/notify"
	"fls-go/internal/operations"
	"fls-go/internal/runner"
)

var (
	errTaskNotFound  = errors.New("task not found")
	errTaskAmbiguous = errors.New("task name is ambiguous")
)

type commandTask struct {
	ID       string
	Name     string
	Enabled  bool
	Pinned   bool
	Revision int64
}

type botAction struct {
	kind  string
	task  commandTask
	runID string
	value bool
}

func commandHelp() string {
	return strings.Join([]string{
		"FLS Go",
		"/help 帮助",
		"/status 状态",
		"/tasks [page] 任务列表",
		"/task <ID或名称> 任务详情",
		"/run <ID或名称> 运行任务",
		"/runs [page] 运行记录",
		"/stop <运行 ID> 停止运行",
		"/enable <ID或名称> 启用任务",
		"/disable <ID或名称> 停用任务",
		"/pin <ID或名称> 置顶任务",
		"/unpin <ID或名称> 取消置顶",
		"/bind <绑定码> 绑定身份",
		"/llm <内容> 使用自然语言（也可以直接发送消息）",
		"也可以直接发送自然语言指令（需配置 LLM 和管理员身份）",
	}, "\n")
}

func (s *Service) CommandHandler(ctx context.Context, job jobs.Job, _ jobs.Progress) (operations.Change, error) {
	var spec command
	if job.Kind != s.commandKind() || job.ResourceType != "bot_command" || job.ResourceID == nil || *job.ResourceID != s.kind || json.Unmarshal(job.Input, &spec) != nil || spec.Revision < 1 || spec.Epoch < 1 || s.kind == "telegram" && spec.UpdateID < 1 || s.kind != "telegram" && !validMessageID(spec.MessageID) || s.kind == "qq" && !sameQQScene(spec.UserID, spec.ChatID) || s.kind == "onebot-v11" && !sameOneBotScene(spec.UserID, spec.ChatID) || !validIdentityFor(s.kind, spec.UserID, true) || !validIdentityFor(s.kind, spec.ChatID, false) || !validCommandName(spec.Name) || spec.Page < 0 || spec.Page > 1000000 || len([]rune(spec.Argument)) > 4096 || len([]rune(spec.Text)) > 4096 || !utf8.ValidString(spec.Argument) || !utf8.ValidString(spec.Text) || strings.ContainsRune(spec.Argument, 0) || strings.ContainsRune(spec.Text, 0) || spec.Name == "llm" && spec.Text == "" && spec.Argument == "" {
		return operations.Change{}, operations.ErrCorrupt
	}
	if spec.Name == "llm" {
		return s.handleLLM(ctx, job, spec)
	}
	s.control.Lock()
	locked := true
	defer func() {
		if locked {
			s.control.Unlock()
		}
	}()
	s.mu.Lock()
	active, revision := s.active, s.activeRevision
	s.mu.Unlock()
	if active == nil || active.Err() != nil || revision != spec.Revision {
		return operations.Change{State: "failed", Phase: "reply", Code: "bot_stopped"}, nil
	}
	tx, err := s.db.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return operations.Change{}, err
	}
	defer tx.Rollback()
	state, token, err := s.load(ctx, tx)
	if err != nil {
		return operations.Change{}, err
	}
	if !state.Enabled || state.Revision != spec.Revision || state.Epoch != spec.Epoch {
		return operations.Change{State: "failed", Phase: "reply", Code: "bot_changed"}, nil
	}
	var bound int
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM bot_bindings WHERE kind=? AND epoch=? AND principal=? AND user_id=? AND chat_id=?", s.kind, spec.Epoch, job.Principal, spec.UserID, spec.ChatID).Scan(&bound); err != nil {
		return operations.Change{}, err
	}
	if bound != 1 || !allowed(state.Configuration, spec.UserID, spec.ChatID) || !isAdmin(state.Configuration, spec.UserID) {
		return operations.Change{State: "failed", Phase: "reply", Code: "bot_identity_revoked"}, nil
	}
	text := commandHelp()
	var action *botAction
	switch spec.Name {
	case "bind":
		text = "FLS Go identity bound."
	case "status":
		var tasks, runs int
		if err = tx.QueryRowContext(ctx, "SELECT (SELECT count(*) FROM tasks),(SELECT count(*) FROM run_submissions WHERE principal=?)+(SELECT count(*) FROM legacy_run_owners WHERE principal=?)", job.Principal, job.Principal).Scan(&tasks, &runs); err != nil {
			return operations.Change{}, err
		}
		text = fmt.Sprintf("FLS Go\nTasks: %d\nRuns: %d", tasks, runs)
	case "tasks":
		if spec.Page < 1 {
			return operations.Change{}, operations.ErrCorrupt
		}
		var total int
		if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM tasks").Scan(&total); err != nil {
			return operations.Change{}, err
		}
		rows, err := tx.QueryContext(ctx, "SELECT id,name,enabled FROM tasks ORDER BY id LIMIT 10 OFFSET ?", (spec.Page-1)*10)
		if err != nil {
			return operations.Change{}, err
		}
		var out strings.Builder
		fmt.Fprintf(&out, "Tasks: %d; page %d", total, spec.Page)
		for rows.Next() {
			var id, name string
			var enabled bool
			if err := rows.Scan(&id, &name, &enabled); err != nil {
				rows.Close()
				return operations.Change{}, err
			}
			line := fmt.Sprintf("\n%s %s [%t]", id, safeLine(name, 100), enabled)
			if out.Len()+len(line) > 3800 {
				out.WriteString("\n[truncated]")
				break
			}
			out.WriteString(line)
		}
		if err = errors.Join(rows.Err(), rows.Close()); err != nil {
			return operations.Change{}, err
		}
		text = out.String()
	case "task":
		task, err := findCommandTask(ctx, tx, spec.Argument)
		if errors.Is(err, errTaskNotFound) || errors.Is(err, errTaskAmbiguous) {
			text = commandTaskLookupError(err)
			break
		}
		if err != nil {
			return operations.Change{}, err
		}
		var cron, command string
		var remark string
		if err = tx.QueryRowContext(ctx, "SELECT cron,command,remark FROM tasks WHERE id=?", task.ID).Scan(&cron, &command, &remark); err != nil {
			return operations.Change{}, err
		}
		text = fmt.Sprintf("Task %s\nName: %s\nEnabled: %t\nPinned: %t\nCron: %s\nRevision: %d\nCommand: %s", task.ID, safeLine(task.Name, 200), task.Enabled, task.Pinned, safeLine(cron, 300), task.Revision, safeLine(command, 1200))
		if remark != "" {
			text += "\nRemark: " + safeLine(remark, 500)
		}
	case "run", "enable", "disable", "pin", "unpin":
		task, err := findCommandTask(ctx, tx, spec.Argument)
		if errors.Is(err, errTaskNotFound) || errors.Is(err, errTaskAmbiguous) {
			text = commandTaskLookupError(err)
			break
		}
		if err != nil {
			return operations.Change{}, err
		}
		action = &botAction{kind: spec.Name, task: task}
		if spec.Name == "enable" {
			action.value = true
		} else if spec.Name == "disable" {
			action.value = false
		} else if spec.Name == "pin" {
			action.value = true
		} else if spec.Name == "unpin" {
			action.value = false
		}
	case "stop":
		action = &botAction{kind: "stop", runID: spec.Argument}
	case "runs":
		if spec.Page < 1 {
			return operations.Change{}, operations.ErrCorrupt
		}
	case "help":
		text = commandHelp()
	}
	if err = tx.Commit(); err != nil {
		return operations.Change{}, err
	}
	if action != nil {
		text, err = s.performCommandAction(ctx, job, *action)
		if err != nil {
			return operations.Change{}, err
		}
	}
	if spec.Name == "runs" {
		if s.runner == nil {
			text = "运行服务暂不可用。"
		} else {
			page, err := s.runner.List(ctx, job.Principal, runner.Query{}, spec.Page, 10)
			if err != nil {
				text = "读取运行记录失败，请稍后重试。"
			} else {
				var out strings.Builder
				fmt.Fprintf(&out, "Runs: %d; page %d", page.Total, spec.Page)
				for _, run := range page.Items {
					line := fmt.Sprintf("\n%s %s %s", run.ID, run.Status, safeLine(run.TaskName, 80))
					if out.Len()+len(line) > 3800 {
						out.WriteString("\n[truncated]")
						break
					}
					out.WriteString(line)
				}
				text = out.String()
			}
		}
	}
	if !utf8.ValidString(text) || len(text) > 4096 {
		return operations.Change{}, operations.ErrCorrupt
	}
	s.control.Unlock()
	locked = false
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(active, cancel)
	defer stop()
	if s.kind == "qq" {
		return s.replyQQ(ctx, spec, text)
	}
	if s.kind == "onebot-v11" {
		return s.replyOneBot(ctx, spec, text)
	}
	err = s.sender.Send(ctx, notify.Telegram{APIBase: state.APIBase, BotToken: token, ChatID: spec.ChatID}, text)
	change := operations.Change{State: "succeeded", Phase: "reply", Result: json.RawMessage(`{"replied":true}`)}
	if errors.Is(err, notify.ErrUnknown) {
		change.State, change.Code = "unknown", "bot_reply_unknown"
	} else if err != nil {
		change.State, change.Code = "failed", "bot_reply_failed"
	}
	return change, nil
}

func validCommandName(name string) bool {
	switch name {
	case "help", "status", "tasks", "task", "run", "runs", "stop", "enable", "disable", "pin", "unpin", "bind", "llm":
		return true
	}
	return false
}

func safeLine(value string, limit int) string {
	value = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return ' '
		}
		return r
	}, value)
	runes := []rune(value)
	if len(runes) > limit {
		return string(runes[:limit]) + "…"
	}
	return value
}

func commandTaskLookupError(err error) string {
	if errors.Is(err, errTaskAmbiguous) {
		return "找到多个同名任务，请改用任务 ID。"
	}
	return "未找到任务，请发送 /tasks 查看任务 ID。"
}

func findCommandTask(ctx context.Context, tx *sql.Tx, value string) (commandTask, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return commandTask{}, errTaskNotFound
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,name,enabled,pinned,revision FROM tasks WHERE id=? OR lower(name)=lower(?) ORDER BY CASE WHEN id=? THEN 0 ELSE 1 END, id LIMIT 2`, value, value, value)
	if err != nil {
		return commandTask{}, err
	}
	defer rows.Close()
	var result []commandTask
	for rows.Next() {
		var task commandTask
		if err := rows.Scan(&task.ID, &task.Name, &task.Enabled, &task.Pinned, &task.Revision); err != nil {
			return commandTask{}, err
		}
		result = append(result, task)
	}
	if err := rows.Err(); err != nil {
		return commandTask{}, err
	}
	if len(result) == 0 {
		return commandTask{}, errTaskNotFound
	}
	if len(result) > 1 {
		return commandTask{}, errTaskAmbiguous
	}
	return result[0], nil
}

func commandRequest(job jobs.Job, parts ...string) operations.Request {
	hash := sha256.New()
	hash.Write([]byte(job.ID))
	for _, part := range parts {
		hash.Write([]byte{0})
		hash.Write([]byte(part))
	}
	key := hex.EncodeToString(hash.Sum(nil)[:16])
	return operations.Request{Principal: job.Principal, RequestID: key, Key: key}
}

func (s *Service) performCommandAction(ctx context.Context, job jobs.Job, action botAction) (string, error) {
	switch action.kind {
	case "run":
		if s.runner == nil {
			return "运行服务暂不可用。", nil
		}
		submission, err := s.runner.Submit(ctx, commandRequest(job, "run", action.task.ID), action.task.ID, action.task.Revision)
		if err != nil {
			switch {
			case errors.Is(err, runner.ErrStale):
				return "任务已发生变化，请重新查看后再运行。", nil
			case errors.Is(err, runner.ErrQueue), errors.Is(err, runner.ErrBusy):
				return "运行队列暂时繁忙，请稍后重试。", nil
			case errors.Is(err, operations.ErrNotFound):
				return "任务不存在。", nil
			default:
				return "", err
			}
		}
		return fmt.Sprintf("已提交运行\n任务: %s\n运行 ID: %s\n状态: %s", safeLine(action.task.Name, 100), submission.Run.ID, submission.Run.Status), nil
	case "stop":
		if s.runner == nil {
			return "运行服务暂不可用。", nil
		}
		submission, err := s.runner.Stop(ctx, commandRequest(job, "stop", action.runID), action.runID)
		if err != nil {
			if errors.Is(err, operations.ErrNotFound) || errors.Is(err, runner.ErrStopUnavailable) {
				return "运行不存在或不能停止。", nil
			}
			return "", err
		}
		return fmt.Sprintf("已提交停止\n运行 ID: %s\n状态: %s", submission.Run.ID, submission.Run.Status), nil
	case "enable", "disable", "pin", "unpin":
		if s.tasks == nil {
			return "任务服务暂不可用。", nil
		}
		kind, value := "enabled", action.kind == "enable"
		if action.kind == "pin" || action.kind == "unpin" {
			kind, value = "pinned", action.kind == "pin"
		}
		_, err := s.tasks.Flag(ctx, commandRequest(job, action.kind, action.task.ID), action.task.ID, action.task.Revision, kind, value)
		if err != nil {
			switch {
			case errors.Is(err, operations.ErrStale):
				return "任务已发生变化，请重新查看后再操作。", nil
			case errors.Is(err, operations.ErrNotFound):
				return "任务不存在。", nil
			default:
				return "", err
			}
		}
		label := map[string]string{"enable": "已启用", "disable": "已停用", "pin": "已置顶", "unpin": "已取消置顶"}[action.kind]
		return fmt.Sprintf("%s\n任务: %s", label, safeLine(action.task.Name, 100)), nil
	}
	return "", nil
}
