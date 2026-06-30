package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"claude/llm"
)

const (
	pollInterval = 5 * time.Second
	idleTimeout  = 60 * time.Second
)

var dangerousShellTokens = []string{"rm -rf /", "sudo", "shutdown", "reboot"}

var validMessageTypes = map[string]bool{
	"message":                true,
	"broadcast":              true,
	"shutdown_request":       true,
	"shutdown_response":      true,
	"plan_approval_response": true,
}

var claimMu sync.Mutex

type RequestTracker struct {
	mu   sync.Mutex
	data map[string]map[string]any
}

func NewRequestTracker() *RequestTracker {
	return &RequestTracker{data: map[string]map[string]any{}}
}

func (r *RequestTracker) Set(id string, value map[string]any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.data[id] = value
}

func (r *RequestTracker) Get(id string) map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	if value, ok := r.data[id]; ok {
		out := map[string]any{}
		for k, v := range value {
			out[k] = v
		}
		return out
	}
	return nil
}

func (r *RequestTracker) UpdateStatus(id, status string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if value, ok := r.data[id]; ok {
		value["status"] = status
	}
}

type MessageBus struct {
	dir string
	mu  sync.Mutex
}

func NewMessageBus(dir string) *MessageBus {
	_ = os.MkdirAll(dir, 0o755)
	return &MessageBus{dir: dir}
}

func (b *MessageBus) Send(sender, to, content, msgType string, extra map[string]any) string {
	if msgType == "" {
		msgType = "message"
	}
	if !validMessageTypes[msgType] {
		return fmt.Sprintf("Error: Invalid type '%s'. Valid: %v", msgType, validMessageTypesList())
	}
	msg := map[string]any{
		"type":      msgType,
		"from":      sender,
		"content":   content,
		"timestamp": float64(time.Now().UnixNano()) / 1e9,
	}
	for key, value := range extra {
		msg[key] = value
	}
	inboxPath := filepath.Join(b.dir, to+".jsonl")
	data, err := json.Marshal(msg)
	if err != nil {
		return "Error: " + err.Error()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	file, err := os.OpenFile(inboxPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return "Error: " + err.Error()
	}
	defer file.Close()
	if _, err := file.Write(append(data, '\n')); err != nil {
		return "Error: " + err.Error()
	}
	return fmt.Sprintf("Sent %s to %s", msgType, to)
}

func (b *MessageBus) ReadInbox(name string) []map[string]any {
	inboxPath := filepath.Join(b.dir, name+".jsonl")
	b.mu.Lock()
	defer b.mu.Unlock()

	data, err := os.ReadFile(inboxPath)
	if err != nil {
		return []map[string]any{}
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	messages := make([]map[string]any, 0)
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		item := map[string]any{}
		if err := json.Unmarshal([]byte(line), &item); err == nil {
			messages = append(messages, item)
		}
	}
	_ = os.WriteFile(inboxPath, []byte(""), 0o644)
	return messages
}

func (b *MessageBus) ReadInboxJSON(name string) string {
	return mustJSON(b.ReadInbox(name))
}

func (b *MessageBus) Broadcast(sender, content string, teammates []string) string {
	count := 0
	for _, name := range teammates {
		if name == sender {
			continue
		}
		_ = b.Send(sender, name, content, "broadcast", nil)
		count++
	}
	return fmt.Sprintf("Broadcast to %d teammates", count)
}

type Teammate struct {
	Name   string `json:"name"`
	Role   string `json:"role"`
	Status string `json:"status"`
}

type TeamConfig struct {
	TeamName string     `json:"team_name"`
	Members  []Teammate `json:"members"`
}

type TeammateManager struct {
	dir        string
	configPath string
	config     TeamConfig
	threads    map[string]bool
	mu         sync.Mutex
	bus        *MessageBus
}

func NewTeammateManager(dir string, bus *MessageBus) *TeammateManager {
	_ = os.MkdirAll(dir, 0o755)
	manager := &TeammateManager{
		dir:        dir,
		configPath: filepath.Join(dir, "config.json"),
		threads:    map[string]bool{},
		bus:        bus,
	}
	manager.config = manager.loadConfig()
	return manager
}

func (t *TeammateManager) loadConfig() TeamConfig {
	data, err := os.ReadFile(t.configPath)
	if err != nil {
		return TeamConfig{TeamName: "default", Members: []Teammate{}}
	}
	var cfg TeamConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return TeamConfig{TeamName: "default", Members: []Teammate{}}
	}
	if cfg.TeamName == "" {
		cfg.TeamName = "default"
	}
	return cfg
}

func (t *TeammateManager) saveConfig() {
	data, _ := json.MarshalIndent(t.config, "", "  ")
	_ = os.WriteFile(t.configPath, data, 0o644)
}

func (t *TeammateManager) findMember(name string) *Teammate {
	for i := range t.config.Members {
		if t.config.Members[i].Name == name {
			return &t.config.Members[i]
		}
	}
	return nil
}

func (t *TeammateManager) setStatus(name, status string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	member := t.findMember(name)
	if member != nil {
		member.Status = status
		t.saveConfig()
	}
}

func (t *TeammateManager) Spawn(name, role, prompt string) string {
	t.mu.Lock()
	member := t.findMember(name)
	if member != nil {
		if member.Status != "idle" && member.Status != "shutdown" {
			t.mu.Unlock()
			return fmt.Sprintf("Error: '%s' is currently %s", name, member.Status)
		}
		member.Status = "working"
		member.Role = role
	} else {
		t.config.Members = append(t.config.Members, Teammate{Name: name, Role: role, Status: "working"})
	}
	t.saveConfig()
	t.threads[name] = true
	t.mu.Unlock()

	go t.loop(name, role, prompt)
	return fmt.Sprintf("Spawned '%s' (role: %s)", name, role)
}

func (t *TeammateManager) loop(name, role, prompt string) {
	client, err := llm.NewClient(llm.ConfigFromEnv())
	if err != nil {
		t.setStatus(name, "idle")
		return
	}

	teamName := t.config.TeamName
	sysPrompt := fmt.Sprintf("You are '%s', role: %s, team: %s, at %s. Use idle tool when you have no more work. You will auto-claim new tasks.", name, role, teamName, workdir())
	messages := []llm.Message{llm.UserText(prompt)}
	tools := teammateTools()

	for {
		for i := 0; i < 50; i++ {
			inbox := t.bus.ReadInbox(name)
			for _, msg := range inbox {
				if asString(msg["type"]) == "shutdown_request" {
					t.setStatus(name, "shutdown")
					return
				}
				messages = append(messages, llm.UserText(mustJSON(msg)))
			}

			response, err := client.CreateMessage(llm.Request{
				Model:     model,
				System:    sysPrompt,
				Messages:  messages,
				Tools:     tools,
				MaxTokens: 8000,
			})
			if err != nil {
				t.setStatus(name, "idle")
				return
			}
			messages = append(messages, llm.AssistantBlocks(response.Content))
			if response.StopReason != "tool_use" {
				break
			}

			results := make([]llm.ContentBlock, 0)
			idleRequested := false
			for _, block := range response.Content {
				if block.Type != "tool_use" {
					continue
				}
				output := ""
				if block.Name == "idle" {
					idleRequested = true
					output = "Entering idle phase. Will poll for new tasks."
				} else {
					output = t.exec(name, block.Name, block.Input)
				}
				fmt.Printf("  [%s] %s: %s\n", name, block.Name, truncate(output, 120))
				results = append(results, llm.ToolResult(block.ID, output))
			}
			messages = append(messages, llm.UserBlocks(results))
			if idleRequested {
				break
			}
		}

		t.setStatus(name, "idle")
		resume := false
		polls := int(idleTimeout / pollInterval)
		for i := 0; i < polls; i++ {
			time.Sleep(pollInterval)

			inbox := t.bus.ReadInbox(name)
			if len(inbox) > 0 {
				for _, msg := range inbox {
					if asString(msg["type"]) == "shutdown_request" {
						t.setStatus(name, "shutdown")
						return
					}
					messages = append(messages, llm.UserText(mustJSON(msg)))
				}
				resume = true
				break
			}

			unclaimed := scanUnclaimedTasks()
			if len(unclaimed) == 0 {
				continue
			}
			task := unclaimed[0]
			result := claimTask(asInt(task["id"]), name)
			if strings.HasPrefix(result, "Error:") {
				continue
			}
			if len(messages) <= 3 {
				messages = append([]llm.Message{
					makeIdentityBlock(name, role, teamName),
					assistantText(fmt.Sprintf("I am %s. Continuing.", name)),
				}, messages...)
			}
			taskPrompt := fmt.Sprintf("<auto-claimed>Task #%d: %s\n%s</auto-claimed>", asInt(task["id"]), asString(task["subject"]), asString(task["description"]))
			messages = append(messages, llm.UserText(taskPrompt))
			messages = append(messages, assistantText(fmt.Sprintf("Claimed task #%d. Working on it.", asInt(task["id"]))))
			resume = true
			break
		}

		if !resume {
			t.setStatus(name, "shutdown")
			return
		}
		t.setStatus(name, "working")
	}
}

func (t *TeammateManager) exec(sender, toolName string, args map[string]any) string {
	switch toolName {
	case "bash":
		command, _ := args["command"].(string)
		return runBash(command)
	case "read_file":
		path, _ := args["path"].(string)
		return runRead(path, asInt(args["limit"]))
	case "write_file":
		path, _ := args["path"].(string)
		content, _ := args["content"].(string)
		return runWrite(path, content)
	case "edit_file":
		path, _ := args["path"].(string)
		oldText, _ := args["old_text"].(string)
		newText, _ := args["new_text"].(string)
		return runEdit(path, oldText, newText)
	case "send_message":
		to, _ := args["to"].(string)
		content, _ := args["content"].(string)
		msgType, _ := args["msg_type"].(string)
		return t.bus.Send(sender, to, content, msgType, nil)
	case "read_inbox":
		return t.bus.ReadInboxJSON(sender)
	case "shutdown_response":
		reqID, _ := args["request_id"].(string)
		approve, _ := args["approve"].(bool)
		reason, _ := args["reason"].(string)
		if shutdownReqs.Get(reqID) != nil {
			if approve {
				shutdownReqs.UpdateStatus(reqID, "approved")
			} else {
				shutdownReqs.UpdateStatus(reqID, "rejected")
			}
		}
		_ = t.bus.Send(sender, "lead", reason, "shutdown_response", map[string]any{
			"request_id": reqID,
			"approve":    approve,
		})
		if approve {
			return "Shutdown approved"
		}
		return "Shutdown rejected"
	case "plan_approval":
		planText, _ := args["plan"].(string)
		reqID := randomID()
		planReqs.Set(reqID, map[string]any{
			"from":   sender,
			"plan":   planText,
			"status": "pending",
		})
		_ = t.bus.Send(sender, "lead", planText, "plan_approval_response", map[string]any{
			"request_id": reqID,
			"plan":       planText,
		})
		return fmt.Sprintf("Plan submitted (request_id=%s). Waiting for approval.", reqID)
	case "claim_task":
		return claimTask(asInt(args["task_id"]), sender)
	default:
		return "Unknown tool: " + toolName
	}
}

func (t *TeammateManager) ListAll() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.config.Members) == 0 {
		return "No teammates."
	}
	lines := []string{fmt.Sprintf("Team: %s", t.config.TeamName)}
	for _, member := range t.config.Members {
		lines = append(lines, fmt.Sprintf("  %s (%s): %s", member.Name, member.Role, member.Status))
	}
	return strings.Join(lines, "\n")
}

func (t *TeammateManager) MemberNames() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	names := make([]string, 0, len(t.config.Members))
	for _, member := range t.config.Members {
		names = append(names, member.Name)
	}
	return names
}

func teammateTools() []llm.Tool {
	return []llm.Tool{
		{
			Name:        "bash",
			Description: "Run a shell command.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"command": map[string]any{"type": "string"},
				},
				"required": []string{"command"},
			},
		},
		{
			Name:        "read_file",
			Description: "Read file contents.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path": map[string]any{"type": "string"},
				},
				"required": []string{"path"},
			},
		},
		{
			Name:        "write_file",
			Description: "Write content to file.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":    map[string]any{"type": "string"},
					"content": map[string]any{"type": "string"},
				},
				"required": []string{"path", "content"},
			},
		},
		{
			Name:        "edit_file",
			Description: "Replace exact text in file.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":     map[string]any{"type": "string"},
					"old_text": map[string]any{"type": "string"},
					"new_text": map[string]any{"type": "string"},
				},
				"required": []string{"path", "old_text", "new_text"},
			},
		},
		{
			Name:        "send_message",
			Description: "Send message to a teammate.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"to":       map[string]any{"type": "string"},
					"content":  map[string]any{"type": "string"},
					"msg_type": map[string]any{"type": "string", "enum": validMessageTypesList()},
				},
				"required": []string{"to", "content"},
			},
		},
		{
			Name:        "read_inbox",
			Description: "Read and drain your inbox.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			Name:        "shutdown_response",
			Description: "Respond to a shutdown request.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"request_id": map[string]any{"type": "string"},
					"approve":    map[string]any{"type": "boolean"},
					"reason":     map[string]any{"type": "string"},
				},
				"required": []string{"request_id", "approve"},
			},
		},
		{
			Name:        "plan_approval",
			Description: "Submit a plan for lead approval.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"plan": map[string]any{"type": "string"},
				},
				"required": []string{"plan"},
			},
		},
		{
			Name:        "idle",
			Description: "Signal that you have no more work. Enters idle polling phase.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			Name:        "claim_task",
			Description: "Claim a task from the task board by ID.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"task_id": map[string]any{"type": "integer"},
				},
				"required": []string{"task_id"},
			},
		},
	}
}

func scanUnclaimedTasks() []map[string]any {
	_ = os.MkdirAll(tasksDir, 0o755)
	files, err := filepath.Glob(filepath.Join(tasksDir, "task_*.json"))
	if err != nil {
		return nil
	}
	unclaimed := make([]map[string]any, 0)
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		task := map[string]any{}
		if err := json.Unmarshal(data, &task); err != nil {
			continue
		}
		if asString(task["status"]) != "pending" {
			continue
		}
		if asString(task["owner"]) != "" {
			continue
		}
		blockedBy, _ := task["blockedBy"].([]any)
		if len(blockedBy) > 0 {
			continue
		}
		unclaimed = append(unclaimed, task)
	}
	return unclaimed
}

func claimTask(taskID int, owner string) string {
	claimMu.Lock()
	defer claimMu.Unlock()

	path := filepath.Join(tasksDir, fmt.Sprintf("task_%d.json", taskID))
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Sprintf("Error: Task %d not found", taskID)
	}
	task := map[string]any{}
	if err := json.Unmarshal(data, &task); err != nil {
		return "Error: " + err.Error()
	}
	if existingOwner := asString(task["owner"]); existingOwner != "" {
		return fmt.Sprintf("Error: Task %d has already been claimed by %s", taskID, existingOwner)
	}
	if status := asString(task["status"]); status != "pending" {
		return fmt.Sprintf("Error: Task %d cannot be claimed because its status is '%s'", taskID, status)
	}
	blockedBy, _ := task["blockedBy"].([]any)
	if len(blockedBy) > 0 {
		return fmt.Sprintf("Error: Task %d is blocked by other task(s) and cannot be claimed yet", taskID)
	}
	task["owner"] = owner
	task["status"] = "in_progress"
	updated, _ := json.MarshalIndent(task, "", "  ")
	if err := os.WriteFile(path, updated, 0o644); err != nil {
		return "Error: " + err.Error()
	}
	return fmt.Sprintf("Claimed task #%d for %s", taskID, owner)
}

func makeIdentityBlock(name, role, teamName string) llm.Message {
	return llm.UserText(fmt.Sprintf("<identity>You are '%s', role: %s, team: %s. Continue your work.</identity>", name, role, teamName))
}

func assistantText(text string) llm.Message {
	return llm.Message{
		Role: "assistant",
		Content: []any{
			llm.ContentBlock{Type: "text", Text: text},
		},
	}
}

func handleShutdownRequest(teammate string) string {
	reqID := randomID()
	shutdownReqs.Set(reqID, map[string]any{
		"target": teammate,
		"status": "pending",
	})
	_ = bus.Send("lead", teammate, "Please shut down gracefully.", "shutdown_request", map[string]any{
		"request_id": reqID,
	})
	return fmt.Sprintf("Shutdown request %s sent to '%s'", reqID, teammate)
}

func handlePlanReview(requestID string, approve bool, feedback string) string {
	req := planReqs.Get(requestID)
	if req == nil {
		return fmt.Sprintf("Error: Unknown plan request_id '%s'", requestID)
	}
	if approve {
		planReqs.UpdateStatus(requestID, "approved")
	} else {
		planReqs.UpdateStatus(requestID, "rejected")
	}
	from, _ := req["from"].(string)
	_ = bus.Send("lead", from, feedback, "plan_approval_response", map[string]any{
		"request_id": requestID,
		"approve":    approve,
		"feedback":   feedback,
	})
	status, _ := planReqs.Get(requestID)["status"].(string)
	return fmt.Sprintf("Plan %s for '%s'", status, from)
}

func checkShutdownStatus(requestID string) string {
	req := shutdownReqs.Get(requestID)
	if req == nil {
		return mustJSON(map[string]any{"error": "not found"})
	}
	return mustJSON(req)
}

func runLeadTool(name string, input map[string]any) string {
	switch name {
	case "bash":
		command, _ := input["command"].(string)
		return runBash(command)
	case "read_file":
		path, _ := input["path"].(string)
		return runRead(path, asInt(input["limit"]))
	case "write_file":
		path, _ := input["path"].(string)
		content, _ := input["content"].(string)
		return runWrite(path, content)
	case "edit_file":
		path, _ := input["path"].(string)
		oldText, _ := input["old_text"].(string)
		newText, _ := input["new_text"].(string)
		return runEdit(path, oldText, newText)
	case "spawn_teammate":
		name, _ := input["name"].(string)
		role, _ := input["role"].(string)
		prompt, _ := input["prompt"].(string)
		return team.Spawn(name, role, prompt)
	case "list_teammates":
		return team.ListAll()
	case "send_message":
		to, _ := input["to"].(string)
		content, _ := input["content"].(string)
		msgType, _ := input["msg_type"].(string)
		return bus.Send("lead", to, content, msgType, nil)
	case "read_inbox":
		return bus.ReadInboxJSON("lead")
	case "broadcast":
		content, _ := input["content"].(string)
		return bus.Broadcast("lead", content, team.MemberNames())
	case "shutdown_request":
		teammate, _ := input["teammate"].(string)
		return handleShutdownRequest(teammate)
	case "shutdown_response":
		requestID, _ := input["request_id"].(string)
		return checkShutdownStatus(requestID)
	case "plan_approval":
		requestID, _ := input["request_id"].(string)
		approve, _ := input["approve"].(bool)
		feedback, _ := input["feedback"].(string)
		return handlePlanReview(requestID, approve, feedback)
	case "idle":
		return "Lead does not idle."
	case "claim_task":
		return claimTask(asInt(input["task_id"]), "lead")
	default:
		return "Unknown tool: " + name
	}
}

func runBash(command string) string {
	for _, token := range dangerousShellTokens {
		if strings.Contains(command, token) {
			return "Error: Dangerous command blocked"
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-lc", command)
	cmd.Dir = workdir()
	output, err := cmd.CombinedOutput()
	if err != nil && ctx.Err() == context.DeadlineExceeded {
		return "Error: Timeout (120s)"
	}
	if err != nil {
		text := strings.TrimSpace(string(output))
		if text != "" {
			return truncate(text, 50000)
		}
		return fmt.Sprintf("Error: %v", err)
	}
	text := strings.TrimSpace(string(output))
	if text == "" {
		return "(no output)"
	}
	return truncate(text, 50000)
}

func runRead(path string, limit int) string {
	full, err := safePath(path)
	if err != nil {
		return "Error: " + err.Error()
	}
	data, err := os.ReadFile(full)
	if err != nil {
		return "Error: " + err.Error()
	}
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	if limit > 0 && limit < len(lines) {
		lines = append(lines[:limit], fmt.Sprintf("... (%d more)", len(lines)-limit))
	}
	return truncate(strings.Join(lines, "\n"), 50000)
}

func runWrite(path, content string) string {
	full, err := safePath(path)
	if err != nil {
		return "Error: " + err.Error()
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return "Error: " + err.Error()
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		return "Error: " + err.Error()
	}
	return fmt.Sprintf("Wrote %d bytes", len(content))
}

func runEdit(path, oldText, newText string) string {
	full, err := safePath(path)
	if err != nil {
		return "Error: " + err.Error()
	}
	data, err := os.ReadFile(full)
	if err != nil {
		return "Error: " + err.Error()
	}
	content := string(data)
	if !strings.Contains(content, oldText) {
		return fmt.Sprintf("Error: Text not found in %s", path)
	}
	updated := strings.Replace(content, oldText, newText, 1)
	if err := os.WriteFile(full, []byte(updated), 0o644); err != nil {
		return "Error: " + err.Error()
	}
	return fmt.Sprintf("Edited %s", path)
}

func workdir() string {
	wd, err := os.Getwd()
	if err != nil {
		panic(err)
	}
	return filepath.Clean(wd)
}

func truncate(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return text[:limit]
}

func safePath(path string) (string, error) {
	root := workdir()
	full := filepath.Clean(filepath.Join(root, path))
	rel, err := filepath.Rel(root, full)
	if err != nil {
		return "", err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("Path escapes workspace: %s", path)
	}
	return full, nil
}

func asInt(value any) int {
	switch v := value.(type) {
	case int:
		return v
	case int32:
		return int(v)
	case int64:
		return int(v)
	case float64:
		return int(v)
	default:
		return 0
	}
}

func asString(value any) string {
	text, _ := value.(string)
	return text
}

func validMessageTypesList() []string {
	items := make([]string, 0, len(validMessageTypes))
	for key := range validMessageTypes {
		items = append(items, key)
	}
	slices.Sort(items)
	return items
}

func mustJSON(value any) string {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return fmt.Sprintf("Error: %v", err)
	}
	return string(data)
}

func randomID() string {
	bytes := make([]byte, 4)
	_, err := rand.Read(bytes)
	if err != nil {
		return fmt.Sprintf("%08d", time.Now().UnixNano()%100000000)
	}
	return hex.EncodeToString(bytes)
}
