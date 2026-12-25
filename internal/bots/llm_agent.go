package bots

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"fls-go/internal/jobs"
	"fls-go/internal/notify"
	"fls-go/internal/operations"
	"fls-go/internal/runner"
	"fls-go/internal/tasks"
)

const llmMaxRounds = 8

type llmTaskArgs struct {
	ID      string  `json:"id"`
	Name    *string `json:"name"`
	Command *string `json:"command"`
	Cron    *string `json:"cron"`
	Remark  *string `json:"remark"`
	Enabled *bool   `json:"enabled"`
}

type llmListArgs struct {
	Page    int    `json:"page"`
	Query   string `json:"query"`
	TaskID  string `json:"task_id"`
	Enabled *bool  `json:"enabled"`
}

func llmSchema(properties map[string]any, required ...string) json.RawMessage {
	raw, _ := json.Marshal(map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false})
	return raw
}

func llmToolList() []LLMTool {
	tool := func(name, description string, parameters json.RawMessage) LLMTool {
		return LLMTool{Type: "function", Function: LLMToolFunction{Name: name, Description: description, Parameters: parameters}}
	}
	return []LLMTool{
		tool("list_tasks", "分页列出面板中的任务。返回任务 ID、名称、启用状态、cron 和命令摘要。", llmSchema(map[string]any{
			"page": map[string]any{"type": "integer", "description": "页码，从 1 开始"}, "query": map[string]any{"type": "string", "description": "按名称或命令搜索"}, "enabled": map[string]any{"type": "boolean"},
		})),
		tool("get_task", "读取一个任务的完整配置，输入任务 ID。", llmSchema(map[string]any{"id": map[string]any{"type": "string"}}, "id")),
		tool("create_task", "创建一个新的面板任务。必须提供名称、要执行的命令，可选 cron、备注和是否启用。", llmSchema(map[string]any{
			"name": map[string]any{"type": "string"}, "command": map[string]any{"type": "string"}, "cron": map[string]any{"type": "string"}, "remark": map[string]any{"type": "string"}, "enabled": map[string]any{"type": "boolean"},
		}, "name", "command")),
		tool("update_task", "修改一个已有任务。只传需要修改的字段；命令、名称、cron、备注、启用状态均可。", llmSchema(map[string]any{
			"id": map[string]any{"type": "string"}, "name": map[string]any{"type": "string"}, "command": map[string]any{"type": "string"}, "cron": map[string]any{"type": "string"}, "remark": map[string]any{"type": "string"}, "enabled": map[string]any{"type": "boolean"},
		}, "id")),
		tool("delete_task", "删除一个任务。仅在用户明确要求删除且提供了确定任务 ID 时使用。", llmSchema(map[string]any{"id": map[string]any{"type": "string"}}, "id")),
		tool("run_task", "立即运行一个已有任务。", llmSchema(map[string]any{"id": map[string]any{"type": "string"}}, "id")),
		tool("stop_run", "停止一个正在运行或排队的任务运行。", llmSchema(map[string]any{"id": map[string]any{"type": "string", "description": "运行 ID"}}, "id")),
		tool("list_runs", "分页查看运行记录，可按任务 ID 过滤。", llmSchema(map[string]any{"page": map[string]any{"type": "integer"}, "task_id": map[string]any{"type": "string"}})),
		tool("set_task_enabled", "启用或停用一个任务。", llmSchema(map[string]any{"id": map[string]any{"type": "string"}, "enabled": map[string]any{"type": "boolean"}}, "id", "enabled")),
		tool("set_task_pinned", "置顶或取消置顶一个任务。", llmSchema(map[string]any{"id": map[string]any{"type": "string"}, "pinned": map[string]any{"type": "boolean"}}, "id", "pinned")),
		tool("list_python_packages", "查看面板当前已安装的 Python 包。", llmSchema(map[string]any{"query": map[string]any{"type": "string"}})),
		tool("install_python_package", "通过面板依赖管理器安装或卸载 Python 包，例如 requests 或 numpy==2.0.0。", llmSchema(map[string]any{"action": map[string]any{"type": "string", "enum": []string{"install", "uninstall"}}, "name": map[string]any{"type": "string"}}, "action", "name")),
		tool("list_runtimes", "检测脚本运行时（Python、Node.js、PHP 等）的可用状态。", llmSchema(map[string]any{})),
		tool("install_runtime", "通过面板依赖管理器安装脚本运行时，如 python、node、typescript、php。", llmSchema(map[string]any{"name": map[string]any{"type": "string"}}, "name")),
	}
}

func llmSystemPrompt(spec command, at time.Time) string {
	return strings.Join([]string{
		"你是 FLS Go 面板里的机器人助理，只能为已明确绑定的管理员操作面板。",
		"当前平台: " + "机器人" + "。当前管理员用户 ID: " + spec.UserID + "。当前时间: " + at.Format(time.RFC3339) + "。",
		"用中文简洁回答，不要输出内部推理或工具原始 JSON。需要操作面板时必须调用提供的工具，不要编造任务 ID、运行 ID 或执行结果。",
		"如果用户没有明确给出要执行的命令或脚本（例如只说‘把这个加到任务里’但没有附内容），先请用户补充，不要猜测命令。",
		"任务的 cron 使用服务器本地时区的 5 段表达式。用户说‘早上’等模糊时间时，先确认具体时刻，除非用户给出了明确时间。",
		"创建或修改任务前先查任务列表，避免重名或改错任务。用户只要求查看、运行、启用/停用、置顶或停止时，不要修改其他内容。",
		"用户要求根据任务内容安装依赖时，先检测运行时和已安装包，再使用 install_python_package / install_runtime；只安装确实需要的依赖，并在回复中说明安装结果。",
		"删除任务属于破坏性操作，只有用户明确要求并确认任务 ID 后才可调用 delete_task。",
		"非管理员、未绑定用户和群聊里的无关消息不应得到回复或操作。",
	}, "\n")
}

func llmMessageText(message LLMMessage) string {
	switch value := message.Content.(type) {
	case string:
		return value
	case nil:
		return ""
	default:
		encoded, _ := json.Marshal(value)
		return string(encoded)
	}
}

func (s *Service) handleLLM(ctx context.Context, job jobs.Job, spec command) (operations.Change, error) {
	text := spec.Text
	if text == "" {
		text = spec.Argument
	}
	text = strings.TrimSpace(text)
	if text == "" || len([]rune(text)) > 4000 {
		return operations.Change{}, operations.ErrCorrupt
	}
	if s.llm == nil {
		return s.replyLLM(ctx, job, spec, "尚未配置 LLM，请到机器人页面配置 API 地址、Key 和模型。")
	}
	authorized, active, err := s.llmAuthorized(ctx, job, spec)
	if err != nil {
		return operations.Change{}, err
	}
	if !authorized {
		return operations.Change{State: "failed", Phase: "reply", Code: "bot_identity_revoked"}, nil
	}
	requestContext, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(active, cancel)
	defer stop()
	systemPrompt := llmSystemPrompt(spec, time.Now())
	if persona := s.llm.readPersona(ctx); persona != "" {
		systemPrompt = "【人设与说话风格】\n" + persona + "\n\n请在以下安全规则前提下保持这个人设回答：\n" + systemPrompt
	}
	messages := []LLMMessage{{Role: "system", Content: systemPrompt}}
	messages = append(messages, s.conversationHistory(spec)...)
	messages = append(messages, LLMMessage{Role: "user", Content: text})
	tools := llmToolList()
	final := ""
	for round := 0; round < llmMaxRounds; round++ {
		reply, err := s.llm.Complete(requestContext, messages, tools)
		if err != nil {
			if errors.Is(err, ErrLLMNotConfigured) {
				return s.replyLLM(ctx, job, spec, "尚未配置 LLM，请到机器人页面填写 API 地址、模型和 Key。")
			}
			// Do not echo provider bodies: they can include request headers or
			// provider-internal details. A short retry hint is enough.
			return s.replyLLM(ctx, job, spec, "LLM 调用失败，请检查 API 地址、Key、模型名和网络后重试。")
		}
		if len(reply.ToolCalls) == 0 {
			final = llmMessageText(reply)
			break
		}
		messages = append(messages, LLMMessage{Role: "assistant", Content: reply.Content, ToolCalls: reply.ToolCalls})
		for _, call := range reply.ToolCalls {
			authorized, _, err := s.llmAuthorized(requestContext, job, spec)
			if err != nil {
				return operations.Change{}, err
			}
			if !authorized {
				return operations.Change{State: "failed", Phase: "reply", Code: "bot_identity_revoked"}, nil
			}
			result := s.executeLLMTool(requestContext, job, call)
			encoded, err := json.Marshal(result)
			if err != nil {
				encoded = []byte(`{"error":"工具结果无法编码"}`)
			}
			if len(encoded) > 9000 {
				encoded = append(encoded[:8500], []byte(`... (结果过大，已截断)`)...)
			}
			toolCallID := call.ID
			if toolCallID == "" {
				toolCallID = "call_" + strings.Repeat("0", 8)
			}
			messages = append(messages, LLMMessage{Role: "tool", ToolCallID: toolCallID, Name: call.Function.Name, Content: string(encoded)})
		}
	}
	if final == "" {
		final = "处理步骤过多，已停止。请把请求拆分得更具体后重试。"
	}
	if len([]rune(final)) > 4000 {
		final = string([]rune(final)[:4000]) + "…"
	}
	change, err := s.replyLLM(ctx, job, spec, final)
	if err == nil && change.State == "succeeded" {
		s.rememberConversation(spec, text, final)
	}
	return change, err
}

func (s *Service) llmAuthorized(ctx context.Context, job jobs.Job, spec command) (bool, context.Context, error) {
	s.mu.Lock()
	active := s.active
	s.mu.Unlock()
	if active == nil || active.Err() != nil {
		return false, nil, nil
	}
	tx, err := s.db.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return false, nil, err
	}
	defer tx.Rollback()
	state, _, err := s.load(ctx, tx)
	if err != nil {
		return false, nil, err
	}
	if !state.Enabled || state.Revision != spec.Revision || state.Epoch != spec.Epoch || !allowed(state.Configuration, spec.UserID, spec.ChatID) || !isAdmin(state.Configuration, spec.UserID) {
		return false, active, nil
	}
	var bound int
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM bot_bindings WHERE kind=? AND epoch=? AND principal=? AND user_id=? AND chat_id=?", s.kind, spec.Epoch, job.Principal, spec.UserID, spec.ChatID).Scan(&bound); err != nil {
		return false, nil, err
	}
	if bound != 1 {
		return false, active, nil
	}
	if err = tx.Commit(); err != nil {
		return false, nil, err
	}
	return true, active, nil
}

func (s *Service) replyLLM(ctx context.Context, job jobs.Job, spec command, text string) (operations.Change, error) {
	authorized, active, err := s.llmAuthorized(ctx, job, spec)
	if err != nil {
		return operations.Change{}, err
	}
	if !authorized {
		return operations.Change{State: "failed", Phase: "reply", Code: "bot_identity_revoked"}, nil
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
	if err = tx.Commit(); err != nil {
		return operations.Change{}, err
	}
	replyContext, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(active, cancel)
	defer stop()
	if s.kind == "qq" {
		return s.replyQQ(replyContext, spec, text)
	}
	if s.kind == "onebot-v11" {
		return s.replyOneBot(replyContext, spec, text)
	}
	err = s.sender.Send(replyContext, notify.Telegram{APIBase: state.APIBase, BotToken: token, ChatID: spec.ChatID}, text)
	change := operations.Change{State: "succeeded", Phase: "reply", Result: json.RawMessage(`{"replied":true}`)}
	if errors.Is(err, notify.ErrUnknown) {
		change.State, change.Code = "unknown", "bot_reply_unknown"
	} else if err != nil {
		change.State, change.Code = "failed", "bot_reply_failed"
	}
	return change, nil
}

func (s *Service) executeLLMTool(ctx context.Context, job jobs.Job, call LLMToolCall) any {
	name := call.Function.Name
	arguments := strings.TrimSpace(call.Function.Arguments)
	if arguments == "" {
		arguments = "{}"
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(arguments), &raw); err != nil {
		return map[string]any{"error": "参数不是合法 JSON"}
	}
	decode := func(target any) error { return json.Unmarshal([]byte(arguments), target) }
	errorResult := func(err error) any { return map[string]any{"error": err.Error()} }
	switch name {
	case "list_tasks":
		var args llmListArgs
		if err := decode(&args); err != nil {
			return errorResult(err)
		}
		if s.tasks == nil {
			return map[string]any{"error": "任务服务不可用"}
		}
		page := args.Page
		if page < 1 {
			page = 1
		}
		result, err := s.tasks.List(ctx, page, 20, args.Query, "", args.Enabled)
		if err != nil {
			return errorResult(err)
		}
		items := make([]map[string]any, 0, len(result.Items))
		for _, item := range result.Items {
			items = append(items, map[string]any{"id": item.ID, "name": item.Name, "enabled": item.Enabled, "pinned": item.Pinned, "cron": item.Cron, "revision": item.Revision, "command": safeLine(item.Command, 500), "last_run_at": item.LastRunAt})
		}
		return map[string]any{"items": items, "total": result.Total, "page": result.Page}
	case "get_task":
		var args llmTaskArgs
		if err := decode(&args); err != nil || args.ID == "" {
			return map[string]any{"error": "需要任务 ID"}
		}
		if s.tasks == nil {
			return map[string]any{"error": "任务服务不可用"}
		}
		item, err := s.tasks.Get(ctx, args.ID)
		if err != nil {
			return errorResult(err)
		}
		return map[string]any{"task": item}
	case "create_task":
		var args llmTaskArgs
		if err := decode(&args); err != nil || args.Name == nil || args.Command == nil {
			return map[string]any{"error": "需要任务名称和命令"}
		}
		if s.tasks == nil {
			return map[string]any{"error": "任务服务不可用"}
		}
		input := tasks.Input{Name: *args.Name, Command: *args.Command}
		if args.Cron != nil {
			input.Cron = *args.Cron
		}
		if args.Remark != nil {
			input.Remark = *args.Remark
		}
		if args.Enabled != nil {
			input.Enabled = args.Enabled
		}
		receipt, err := s.tasks.Create(ctx, commandRequest(job, "llm", "create_task", call.Function.Arguments), input)
		if err != nil {
			return errorResult(err)
		}
		return operationToolResult(receipt)
	case "update_task":
		var args llmTaskArgs
		if err := decode(&args); err != nil || args.ID == "" {
			return map[string]any{"error": "需要任务 ID"}
		}
		if s.tasks == nil {
			return map[string]any{"error": "任务服务不可用"}
		}
		current, err := s.tasks.Get(ctx, args.ID)
		if err != nil {
			return errorResult(err)
		}
		input := tasks.Input{Name: current.Name, Remark: current.Remark, Command: current.Command, Cron: current.Cron, ConfigPath: current.ConfigPath, CollectionID: current.CollectionID, ProxyID: current.ProxyID, Notify: current.Notify, RandomDelay: current.RandomDelay, Retry: current.Retry}
		if args.Name != nil {
			input.Name = *args.Name
		}
		if args.Command != nil {
			input.Command = *args.Command
		}
		if args.Cron != nil {
			input.Cron = *args.Cron
		}
		if args.Remark != nil {
			input.Remark = *args.Remark
		}
		if args.Enabled != nil {
			input.Enabled = args.Enabled
		}
		receipt, err := s.tasks.Update(ctx, commandRequest(job, "llm", "update_task", call.Function.Arguments), current.ID, current.Revision, input)
		if err != nil {
			return errorResult(err)
		}
		return operationToolResult(receipt)
	case "delete_task":
		var args llmTaskArgs
		if err := decode(&args); err != nil || args.ID == "" {
			return map[string]any{"error": "需要任务 ID"}
		}
		if s.tasks == nil {
			return map[string]any{"error": "任务服务不可用"}
		}
		current, err := s.tasks.Get(ctx, args.ID)
		if err != nil {
			return errorResult(err)
		}
		receipt, err := s.tasks.Delete(ctx, commandRequest(job, "llm", "delete_task", call.Function.Arguments), current.ID, current.Revision)
		if err != nil {
			return errorResult(err)
		}
		return operationToolResult(receipt)
	case "run_task":
		var args llmTaskArgs
		if err := decode(&args); err != nil || args.ID == "" {
			return map[string]any{"error": "需要任务 ID"}
		}
		if s.tasks == nil || s.runner == nil {
			return map[string]any{"error": "运行服务不可用"}
		}
		current, err := s.tasks.Get(ctx, args.ID)
		if err != nil {
			return errorResult(err)
		}
		submission, err := s.runner.Submit(ctx, commandRequest(job, "llm", "run_task", call.Function.Arguments), current.ID, current.Revision)
		if err != nil {
			return errorResult(err)
		}
		return map[string]any{"ok": true, "run_id": submission.Run.ID, "status": submission.Run.Status, "task_id": current.ID}
	case "stop_run":
		var args llmTaskArgs
		if err := decode(&args); err != nil || args.ID == "" {
			return map[string]any{"error": "需要运行 ID"}
		}
		if s.runner == nil {
			return map[string]any{"error": "运行服务不可用"}
		}
		result, err := s.runner.Stop(ctx, commandRequest(job, "llm", "stop_run", call.Function.Arguments), args.ID)
		if err != nil {
			return errorResult(err)
		}
		return map[string]any{"ok": true, "run_id": result.Run.ID, "status": result.Run.Status}
	case "list_runs":
		var args llmListArgs
		if err := decode(&args); err != nil {
			return errorResult(err)
		}
		if s.runner == nil {
			return map[string]any{"error": "运行服务不可用"}
		}
		page := args.Page
		if page < 1 {
			page = 1
		}
		result, err := s.runner.List(ctx, job.Principal, runner.Query{TaskID: args.TaskID}, page, 10)
		if err != nil {
			return errorResult(err)
		}
		items := make([]map[string]any, 0, len(result.Items))
		for _, item := range result.Items {
			items = append(items, map[string]any{"id": item.ID, "task_id": item.TaskID, "task_name": item.TaskName, "status": item.Status, "started_at": item.StartedAt, "ended_at": item.EndedAt, "return_code": item.ReturnCode})
		}
		return map[string]any{"items": items, "total": result.Total, "page": result.Page}
	case "set_task_enabled", "set_task_pinned":
		var args llmTaskArgs
		if err := decode(&args); err != nil || args.ID == "" {
			return map[string]any{"error": "需要任务 ID"}
		}
		if s.tasks == nil {
			return map[string]any{"error": "任务服务不可用"}
		}
		current, err := s.tasks.Get(ctx, args.ID)
		if err != nil {
			return errorResult(err)
		}
		kind, value := "enabled", args.Enabled
		if name == "set_task_pinned" {
			kind, value = "pinned", nil
			// The pinned flag uses a dedicated JSON key in this tool.
			var pinned struct {
				ID     string `json:"id"`
				Pinned *bool  `json:"pinned"`
			}
			if err := decode(&pinned); err != nil || pinned.Pinned == nil {
				return map[string]any{"error": "需要 enabled 或 pinned 状态"}
			}
			value = pinned.Pinned
		}
		if value == nil {
			return map[string]any{"error": "需要 enabled 或 pinned 状态"}
		}
		receipt, err := s.tasks.Flag(ctx, commandRequest(job, "llm", name, call.Function.Arguments), current.ID, current.Revision, kind, *value)
		if err != nil {
			return errorResult(err)
		}
		return operationToolResult(receipt)
	case "list_python_packages":
		if s.dependencies == nil {
			return map[string]any{"error": "依赖服务不可用"}
		}
		var args llmListArgs
		if err := decode(&args); err != nil {
			return errorResult(err)
		}
		result, err := s.dependencies.Packages(ctx, 1, 50, args.Query)
		if err != nil {
			return errorResult(err)
		}
		return result
	case "install_python_package":
		if s.dependencies == nil || s.queue == nil {
			return map[string]any{"error": "依赖服务不可用"}
		}
		var args struct {
			Action string `json:"action"`
			Name   string `json:"name"`
		}
		if err := decode(&args); err != nil {
			return errorResult(err)
		}
		submission, err := s.dependencies.SubmitPackage(ctx, s.queue, commandRequest(job, "llm", "install_python_package", call.Function.Arguments), args.Action, args.Name)
		if err != nil {
			return errorResult(err)
		}
		return map[string]any{"ok": true, "job_id": submission.Job.ID, "status": submission.Job.Status}
	case "list_runtimes":
		if s.dependencies == nil {
			return map[string]any{"error": "依赖服务不可用"}
		}
		runtimes, err := s.dependencies.Runtimes(ctx)
		if err != nil {
			return errorResult(err)
		}
		return map[string]any{"runtimes": runtimes}
	case "install_runtime":
		if s.dependencies == nil || s.queue == nil {
			return map[string]any{"error": "依赖服务不可用"}
		}
		var args struct {
			Name string `json:"name"`
		}
		if err := decode(&args); err != nil {
			return errorResult(err)
		}
		submission, err := s.dependencies.SubmitRuntime(ctx, s.queue, commandRequest(job, "llm", "install_runtime", call.Function.Arguments), args.Name)
		if err != nil {
			return errorResult(err)
		}
		return map[string]any{"ok": true, "job_id": submission.Job.ID, "status": submission.Job.Status}
	default:
		return map[string]any{"error": "不支持的工具: " + name}
	}
}

func operationToolResult(receipt operations.Receipt) any {
	result := map[string]any{"ok": receipt.State == "succeeded", "operation_id": receipt.ID, "state": receipt.State}
	if len(receipt.Result) > 0 {
		var decoded any
		if json.Unmarshal(receipt.Result, &decoded) == nil {
			result["result"] = decoded
		}
	}
	if receipt.State != "succeeded" {
		result["error"] = receipt.Code
	}
	return result
}

// llmNaturalText returns true for messages that should be sent to the
// natural-language agent rather than ignored. Commands are handled elsewhere.
func llmNaturalText(text string) bool {
	trimmed := strings.TrimSpace(text)
	return trimmed != "" && !strings.HasPrefix(trimmed, "/")
}

// naturalLanguageInput returns the message text when the LLM is configured and
// this message is addressed to the bot. The sender must still pass the normal
// allowlist and binding checks before an LLM job is admitted.
func (s *Service) naturalLanguageInput(ctx context.Context, text string, direct bool) string {
	trimmed := strings.TrimSpace(text)
	if !direct || s.llm == nil || !llmNaturalText(trimmed) || len([]rune(trimmed)) > 4000 || !utf8.ValidString(trimmed) || strings.ContainsRune(trimmed, 0) {
		return ""
	}
	settings, err := s.llm.Read(ctx)
	if err != nil || !settings.Configured {
		return ""
	}
	return trimmed
}

func conversationKey(spec command) string {
	return strings.Join([]string{"conversation", strconv.FormatInt(spec.Epoch, 10), spec.UserID, spec.ChatID}, "\x00")
}

func (s *Service) conversationHistory(spec command) []LLMMessage {
	s.conversationMu.Lock()
	defer s.conversationMu.Unlock()
	history := s.conversations[conversationKey(spec)]
	if len(history) == 0 {
		return nil
	}
	copyOf := make([]LLMMessage, len(history))
	copy(copyOf, history)
	return copyOf
}

func (s *Service) rememberConversation(spec command, user, assistant string) {
	s.conversationMu.Lock()
	defer s.conversationMu.Unlock()
	if s.conversations == nil {
		s.conversations = map[string][]LLMMessage{}
	}
	key := conversationKey(spec)
	history := append(s.conversations[key],
		LLMMessage{Role: "user", Content: user},
		LLMMessage{Role: "assistant", Content: assistant},
	)
	if len(history) > 12 {
		history = history[len(history)-12:]
	}
	s.conversations[key] = history
}
