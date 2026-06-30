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
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"claude/llm"
)

var dangerousShellTokens = []string{"rm -rf /", "sudo", "shutdown", "reboot", "> /dev/"}

var validMessageTypes = map[string]bool{
	"message":                true,
	"broadcast":              true,
	"shutdown_request":       true,
	"shutdown_response":      true,
	"plan_approval_response": true,
}

type TodoItem struct {
	Content    string
	Status     string
	ActiveForm string
}

type TodoManager struct {
	items []TodoItem
}

func NewTodoManager() *TodoManager {
	return &TodoManager{}
}

func (t *TodoManager) Update(items []any) string {
	validated := make([]TodoItem, 0, len(items))
	inProgress := 0
	for i, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			return fmt.Sprintf("Error: Item %d: invalid item", i)
		}
		content := strings.TrimSpace(asString(item["content"]))
		status := strings.ToLower(strings.TrimSpace(asString(item["status"])))
		activeForm := strings.TrimSpace(asString(item["activeForm"]))
		if content == "" {
			return fmt.Sprintf("Error: Item %d: content required", i)
		}
		if status != "pending" && status != "in_progress" && status != "completed" {
			return fmt.Sprintf("Error: Item %d: invalid status '%s'", i, status)
		}
		if activeForm == "" {
			return fmt.Sprintf("Error: Item %d: activeForm required", i)
		}
		if status == "in_progress" {
			inProgress++
		}
		validated = append(validated, TodoItem{Content: content, Status: status, ActiveForm: activeForm})
	}
	if len(validated) > 20 {
		return "Error: Max 20 todos"
	}
	if inProgress > 1 {
		return "Error: Only one in_progress allowed"
	}
	t.items = validated
	return t.Render()
}

func (t *TodoManager) Render() string {
	if len(t.items) == 0 {
		return "No todos."
	}
	lines := make([]string, 0, len(t.items)+1)
	done := 0
	for _, item := range t.items {
		marker := "[?]"
		switch item.Status {
		case "completed":
			marker = "[x]"
			done++
		case "in_progress":
			marker = "[>]"
		case "pending":
			marker = "[ ]"
		}
		suffix := ""
		if item.Status == "in_progress" {
			suffix = " <- " + item.ActiveForm
		}
		lines = append(lines, fmt.Sprintf("%s %s%s", marker, item.Content, suffix))
	}
	lines = append(lines, fmt.Sprintf("\n(%d/%d completed)", done, len(t.items)))
	return strings.Join(lines, "\n")
}

func (t *TodoManager) HasOpenItems() bool {
	for _, item := range t.items {
		if item.Status != "completed" {
			return true
		}
	}
	return false
}

func runSubagent(client llm.Client, prompt, agentType string) string {
	subTools := []llm.Tool{
		{
			Name:        "bash",
			Description: "Run command.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{"command": map[string]any{"type": "string"}}, "required": []string{"command"}},
		},
		{
			Name:        "read_file",
			Description: "Read file.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}}, "required": []string{"path"}},
		},
	}
	if agentType != "Explore" {
		subTools = append(subTools,
			llm.Tool{
				Name:        "write_file",
				Description: "Write file.",
				InputSchema: map[string]any{"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}, "content": map[string]any{"type": "string"}}, "required": []string{"path", "content"}},
			},
			llm.Tool{
				Name:        "edit_file",
				Description: "Edit file.",
				InputSchema: map[string]any{"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}, "old_text": map[string]any{"type": "string"}, "new_text": map[string]any{"type": "string"}}, "required": []string{"path", "old_text", "new_text"}},
			},
		)
	}
	subMessages := []llm.Message{llm.UserText(prompt)}
	var last llm.Response
	var haveLast bool
	for i := 0; i < 30; i++ {
		resp, err := client.CreateMessage(llm.Request{
			Model:     model,
			Messages:  subMessages,
			Tools:     subTools,
			MaxTokens: 8000,
		})
		if err != nil {
			break
		}
		haveLast = true
		last = resp
		subMessages = append(subMessages, llm.AssistantBlocks(resp.Content))
		if resp.StopReason != "tool_use" {
			break
		}
		results := make([]llm.ContentBlock, 0)
		for _, block := range resp.Content {
			if block.Type != "tool_use" {
				continue
			}
			output := ""
			switch block.Name {
			case "bash":
				output = runBash(asString(block.Input["command"]))
			case "read_file":
				output = runRead(asString(block.Input["path"]), 0)
			case "write_file":
				output = runWrite(asString(block.Input["path"]), asString(block.Input["content"]))
			case "edit_file":
				output = runEdit(asString(block.Input["path"]), asString(block.Input["old_text"]), asString(block.Input["new_text"]))
			default:
				output = "Unknown tool"
			}
			results = append(results, llm.ToolResult(block.ID, truncate(output, 50000)))
		}
		subMessages = append(subMessages, llm.UserBlocks(results))
	}
	if haveLast {
		var text strings.Builder
		for _, block := range last.Content {
			if block.Type == "text" {
				text.WriteString(block.Text)
			}
		}
		if text.Len() > 0 {
			return text.String()
		}
		return "(no summary)"
	}
	return "(subagent failed)"
}

type Skill struct {
	Meta map[string]string
	Body string
}

type SkillLoader struct {
	skills map[string]Skill
}

func NewSkillLoader(dir string) *SkillLoader {
	loader := &SkillLoader{skills: map[string]Skill{}}
	files, _ := filepath.Glob(filepath.Join(dir, "**", "SKILL.md"))
	if len(files) == 0 {
		filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() && d.Name() == "SKILL.md" {
				files = append(files, path)
			}
			return nil
		})
	}
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		text := string(data)
		meta := map[string]string{}
		body := text
		re := regexp.MustCompile(`(?s)^---\n(.*?)\n---\n(.*)$`)
		if match := re.FindStringSubmatch(text); len(match) == 3 {
			for _, line := range strings.Split(strings.TrimSpace(match[1]), "\n") {
				if strings.Contains(line, ":") {
					parts := strings.SplitN(line, ":", 2)
					meta[strings.TrimSpace(parts[0])] = strings.TrimSpace(parts[1])
				}
			}
			body = strings.TrimSpace(match[2])
		}
		name := meta["name"]
		if name == "" {
			name = filepath.Base(filepath.Dir(path))
		}
		loader.skills[name] = Skill{Meta: meta, Body: body}
	}
	return loader
}

func (s *SkillLoader) Descriptions() string {
	if len(s.skills) == 0 {
		return "(no skills)"
	}
	names := make([]string, 0, len(s.skills))
	for name := range s.skills {
		names = append(names, name)
	}
	slices.Sort(names)
	lines := make([]string, 0, len(names))
	for _, name := range names {
		lines = append(lines, fmt.Sprintf("  - %s: %s", name, s.skills[name].Meta["description"]))
	}
	return strings.Join(lines, "\n")
}

func (s *SkillLoader) Load(name string) string {
	skill, ok := s.skills[name]
	if !ok {
		names := make([]string, 0, len(s.skills))
		for key := range s.skills {
			names = append(names, key)
		}
		slices.Sort(names)
		return fmt.Sprintf("Error: Unknown skill '%s'. Available: %s", name, strings.Join(names, ", "))
	}
	return fmt.Sprintf("<skill name=\"%s\">\n%s\n</skill>", name, skill.Body)
}

func estimateTokens(messages []llm.Message) int {
	data, _ := json.Marshal(messages)
	return len(data) / 4
}

func microcompact(messages []llm.Message) {
	type partRef struct {
		msgIndex   int
		blockIndex int
	}
	parts := make([]partRef, 0)
	for i := range messages {
		if messages[i].Role != "user" {
			continue
		}
		blocks, ok := messages[i].Content.([]llm.ContentBlock)
		if !ok {
			continue
		}
		for j, block := range blocks {
			if block.Type == "tool_result" {
				parts = append(parts, partRef{msgIndex: i, blockIndex: j})
			}
		}
	}
	if len(parts) <= 3 {
		return
	}
	for _, ref := range parts[:len(parts)-3] {
		blocks := messages[ref.msgIndex].Content.([]llm.ContentBlock)
		if len(blocks[ref.blockIndex].Content) > 100 {
			blocks[ref.blockIndex].Content = "[cleared]"
		}
		messages[ref.msgIndex].Content = blocks
	}
}

func autoCompact(client llm.Client, messages []llm.Message) []llm.Message {
	_ = os.MkdirAll(transcriptDir, 0o755)
	path := filepath.Join(transcriptDir, fmt.Sprintf("transcript_%d.jsonl", time.Now().Unix()))
	file, err := os.Create(path)
	if err == nil {
		for _, msg := range messages {
			data, _ := json.Marshal(msg)
			_, _ = file.Write(append(data, '\n'))
		}
		_ = file.Close()
	}
	data, _ := json.Marshal(messages)
	convText := string(data)
	if len(convText) > 80000 {
		convText = convText[len(convText)-80000:]
	}
	resp, err := client.CreateMessage(llm.Request{
		Model:     model,
		Messages:  []llm.Message{llm.UserText("Summarize for continuity:\n" + convText)},
		MaxTokens: 2000,
	})
	summary := "(summary unavailable)"
	if err == nil {
		for _, block := range resp.Content {
			if block.Type == "text" && block.Text != "" {
				summary = block.Text
				break
			}
		}
	}
	return []llm.Message{
		llm.UserText(fmt.Sprintf("[Compressed. Transcript: %s]\n%s", path, summary)),
	}
}

type TaskManager struct {
	dir string
}

func NewTaskManager(dir string) *TaskManager {
	_ = os.MkdirAll(dir, 0o755)
	return &TaskManager{dir: dir}
}

func (t *TaskManager) nextID() int {
	files, _ := filepath.Glob(filepath.Join(t.dir, "task_*.json"))
	maxID := 0
	for _, path := range files {
		var id int
		if _, err := fmt.Sscanf(filepath.Base(path), "task_%d.json", &id); err == nil && id > maxID {
			maxID = id
		}
	}
	return maxID + 1
}

func (t *TaskManager) load(id int) (map[string]any, error) {
	data, err := os.ReadFile(filepath.Join(t.dir, fmt.Sprintf("task_%d.json", id)))
	if err != nil {
		return nil, fmt.Errorf("Task %d not found", id)
	}
	task := map[string]any{}
	if err := json.Unmarshal(data, &task); err != nil {
		return nil, err
	}
	return task, nil
}

func (t *TaskManager) save(task map[string]any) error {
	data, err := json.MarshalIndent(task, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(t.dir, fmt.Sprintf("task_%d.json", asInt(task["id"]))), data, 0o644)
}

func (t *TaskManager) Create(subject, description string) string {
	task := map[string]any{
		"id":          t.nextID(),
		"subject":     subject,
		"description": description,
		"status":      "pending",
		"owner":       nil,
		"blockedBy":   []any{},
	}
	if err := t.save(task); err != nil {
		return "Error: " + err.Error()
	}
	return mustJSON(task)
}

func (t *TaskManager) Get(id int) string {
	task, err := t.load(id)
	if err != nil {
		return "Error: " + err.Error()
	}
	return mustJSON(task)
}

func anyInts(value any) []int {
	items, ok := value.([]any)
	if !ok {
		return nil
	}
	out := make([]int, 0, len(items))
	for _, item := range items {
		out = append(out, asInt(item))
	}
	return out
}

func (t *TaskManager) Update(id int, status string, addBlockedBy, removeBlockedBy []int) string {
	task, err := t.load(id)
	if err != nil {
		return "Error: " + err.Error()
	}
	if status != "" {
		task["status"] = status
		if status == "completed" {
			files, _ := filepath.Glob(filepath.Join(t.dir, "task_*.json"))
			for _, path := range files {
				data, err := os.ReadFile(path)
				if err != nil {
					continue
				}
				other := map[string]any{}
				if err := json.Unmarshal(data, &other); err != nil {
					continue
				}
				blocked := anyInts(other["blockedBy"])
				filtered := make([]any, 0, len(blocked))
				for _, item := range blocked {
					if item != id {
						filtered = append(filtered, item)
					}
				}
				other["blockedBy"] = filtered
				_ = t.save(other)
			}
		}
		if status == "deleted" {
			_ = os.Remove(filepath.Join(t.dir, fmt.Sprintf("task_%d.json", id)))
			return fmt.Sprintf("Task %d deleted", id)
		}
	}
	blocked := anyInts(task["blockedBy"])
	if len(addBlockedBy) > 0 {
		for _, item := range addBlockedBy {
			found := false
			for _, existing := range blocked {
				if existing == item {
					found = true
					break
				}
			}
			if !found {
				blocked = append(blocked, item)
			}
		}
	}
	if len(removeBlockedBy) > 0 {
		filtered := make([]int, 0, len(blocked))
		for _, item := range blocked {
			keep := true
			for _, remove := range removeBlockedBy {
				if item == remove {
					keep = false
					break
				}
			}
			if keep {
				filtered = append(filtered, item)
			}
		}
		blocked = filtered
	}
	blockedAny := make([]any, 0, len(blocked))
	for _, item := range blocked {
		blockedAny = append(blockedAny, item)
	}
	task["blockedBy"] = blockedAny
	if err := t.save(task); err != nil {
		return "Error: " + err.Error()
	}
	return mustJSON(task)
}

func (t *TaskManager) ListAll() string {
	files, _ := filepath.Glob(filepath.Join(t.dir, "task_*.json"))
	if len(files) == 0 {
		return "No tasks."
	}
	lines := make([]string, 0, len(files))
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		task := map[string]any{}
		if err := json.Unmarshal(data, &task); err != nil {
			continue
		}
		marker := "[?]"
		switch asString(task["status"]) {
		case "pending":
			marker = "[ ]"
		case "in_progress":
			marker = "[>]"
		case "completed":
			marker = "[x]"
		}
		owner := ""
		if value := asString(task["owner"]); value != "" {
			owner = " @" + value
		}
		blocked := ""
		if items := anyInts(task["blockedBy"]); len(items) > 0 {
			blocked = fmt.Sprintf(" (blocked by: %v)", items)
		}
		lines = append(lines, fmt.Sprintf("%s #%d: %s%s%s", marker, asInt(task["id"]), asString(task["subject"]), owner, blocked))
	}
	return strings.Join(lines, "\n")
}

func (t *TaskManager) Claim(id int, owner string) string {
	task, err := t.load(id)
	if err != nil {
		return "Error: " + err.Error()
	}
	task["owner"] = owner
	task["status"] = "in_progress"
	if err := t.save(task); err != nil {
		return "Error: " + err.Error()
	}
	return fmt.Sprintf("Claimed task #%d for %s", id, owner)
}

type BackgroundManager struct {
	mu            sync.Mutex
	tasks         map[string]map[string]any
	notifications []map[string]any
}

func NewBackgroundManager() *BackgroundManager {
	return &BackgroundManager{tasks: map[string]map[string]any{}}
}

func (b *BackgroundManager) Run(command string, timeout int) string {
	id := randomID()
	if timeout <= 0 {
		timeout = 120
	}
	b.mu.Lock()
	b.tasks[id] = map[string]any{"status": "running", "command": command, "result": nil}
	b.mu.Unlock()
	go b.exec(id, command, timeout)
	return fmt.Sprintf("Background task %s started: %s", id, truncate(command, 80))
}

func (b *BackgroundManager) exec(id, command string, timeout int) {
	status := "completed"
	result := "(no output)"
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeout)*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-lc", command)
	cmd.Dir = workDir
	output, err := cmd.CombinedOutput()
	if err != nil {
		status = "error"
		if ctx.Err() == context.DeadlineExceeded {
			result = "Error: Timeout"
		} else {
			result = err.Error()
		}
	}
	text := strings.TrimSpace(string(output))
	if text != "" {
		result = truncate(text, 50000)
	}
	b.mu.Lock()
	b.tasks[id]["status"] = status
	b.tasks[id]["result"] = result
	b.notifications = append(b.notifications, map[string]any{
		"task_id": id,
		"status":  status,
		"result":  truncate(result, 500),
	})
	b.mu.Unlock()
}

func (b *BackgroundManager) Check(id string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if id != "" {
		task := b.tasks[id]
		if task == nil {
			return "Unknown: " + id
		}
		if task["result"] == nil {
			return fmt.Sprintf("[%s] (running)", asString(task["status"]))
		}
		return fmt.Sprintf("[%s] %s", asString(task["status"]), asString(task["result"]))
	}
	if len(b.tasks) == 0 {
		return "No bg tasks."
	}
	lines := make([]string, 0, len(b.tasks))
	for id, task := range b.tasks {
		lines = append(lines, fmt.Sprintf("%s: [%s] %s", id, asString(task["status"]), truncate(asString(task["command"]), 60)))
	}
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}

func (b *BackgroundManager) Drain() []map[string]any {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := b.notifications
	b.notifications = nil
	return out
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
	msg := map[string]any{
		"type":      msgType,
		"from":      sender,
		"content":   content,
		"timestamp": float64(time.Now().UnixNano()) / 1e9,
	}
	for key, value := range extra {
		msg[key] = value
	}
	data, _ := json.Marshal(msg)
	path := filepath.Join(b.dir, to+".jsonl")
	b.mu.Lock()
	defer b.mu.Unlock()
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return "Error: " + err.Error()
	}
	defer file.Close()
	_, _ = file.Write(append(data, '\n'))
	return fmt.Sprintf("Sent %s to %s", msgType, to)
}

func (b *MessageBus) ReadInbox(name string) []map[string]any {
	path := filepath.Join(b.dir, name+".jsonl")
	b.mu.Lock()
	defer b.mu.Unlock()
	data, err := os.ReadFile(path)
	if err != nil {
		return []map[string]any{}
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	out := make([]map[string]any, 0)
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		item := map[string]any{}
		if err := json.Unmarshal([]byte(line), &item); err == nil {
			out = append(out, item)
		}
	}
	_ = os.WriteFile(path, []byte(""), 0o644)
	return out
}

func (b *MessageBus) ReadInboxJSON(name string) string {
	return mustJSON(b.ReadInbox(name))
}

func (b *MessageBus) Broadcast(sender, content string, names []string) string {
	count := 0
	for _, name := range names {
		if name != sender {
			_ = b.Send(sender, name, content, "broadcast", nil)
			count++
		}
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
	bus        *MessageBus
	taskMgr    *TaskManager
	configPath string
	config     TeamConfig
	mu         sync.Mutex
}

func NewTeammateManager(bus *MessageBus, taskMgr *TaskManager) *TeammateManager {
	_ = os.MkdirAll(teamDir, 0o755)
	manager := &TeammateManager{
		bus:        bus,
		taskMgr:    taskMgr,
		configPath: filepath.Join(teamDir, "config.json"),
	}
	manager.config = manager.load()
	return manager
}

func (t *TeammateManager) load() TeamConfig {
	data, err := os.ReadFile(t.configPath)
	if err != nil {
		return TeamConfig{TeamName: "default", Members: []Teammate{}}
	}
	cfg := TeamConfig{}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return TeamConfig{TeamName: "default", Members: []Teammate{}}
	}
	if cfg.TeamName == "" {
		cfg.TeamName = "default"
	}
	return cfg
}

func (t *TeammateManager) save() {
	data, _ := json.MarshalIndent(t.config, "", "  ")
	_ = os.WriteFile(t.configPath, data, 0o644)
}

func (t *TeammateManager) find(name string) *Teammate {
	for i := range t.config.Members {
		if t.config.Members[i].Name == name {
			return &t.config.Members[i]
		}
	}
	return nil
}

func (t *TeammateManager) Spawn(name, role, prompt string) string {
	t.mu.Lock()
	member := t.find(name)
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
	t.save()
	t.mu.Unlock()
	go t.loop(name, role, prompt)
	return fmt.Sprintf("Spawned '%s' (role: %s)", name, role)
}

func (t *TeammateManager) setStatus(name, status string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	member := t.find(name)
	if member != nil {
		member.Status = status
		t.save()
	}
}

func (t *TeammateManager) loop(name, role, prompt string) {
	client, err := llm.NewClient(llm.ConfigFromEnv())
	if err != nil {
		t.setStatus(name, "shutdown")
		return
	}
	teamName := t.config.TeamName
	sysPrompt := fmt.Sprintf("You are '%s', role: %s, team: %s, at %s. Use idle when done with current work. You may auto-claim tasks.", name, role, teamName, workDir)
	messages := []llm.Message{llm.UserText(prompt)}
	tools := []llm.Tool{
		{Name: "bash", Description: "Run command.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"command": map[string]any{"type": "string"}}, "required": []string{"command"}}},
		{Name: "read_file", Description: "Read file.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}}, "required": []string{"path"}}},
		{Name: "write_file", Description: "Write file.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}, "content": map[string]any{"type": "string"}}, "required": []string{"path", "content"}}},
		{Name: "edit_file", Description: "Edit file.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}, "old_text": map[string]any{"type": "string"}, "new_text": map[string]any{"type": "string"}}, "required": []string{"path", "old_text", "new_text"}}},
		{Name: "send_message", Description: "Send message.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"to": map[string]any{"type": "string"}, "content": map[string]any{"type": "string"}}, "required": []string{"to", "content"}}},
		{Name: "idle", Description: "Signal no more work.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}},
		{Name: "claim_task", Description: "Claim task by ID.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"task_id": map[string]any{"type": "integer"}}, "required": []string{"task_id"}}},
	}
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
			resp, err := client.CreateMessage(llm.Request{
				Model:     model,
				System:    sysPrompt,
				Messages:  messages,
				Tools:     tools,
				MaxTokens: 8000,
			})
			if err != nil {
				t.setStatus(name, "shutdown")
				return
			}
			messages = append(messages, llm.AssistantBlocks(resp.Content))
			if resp.StopReason != "tool_use" {
				break
			}
			results := make([]llm.ContentBlock, 0)
			idleRequested := false
			for _, block := range resp.Content {
				if block.Type != "tool_use" {
					continue
				}
				output := ""
				switch block.Name {
				case "idle":
					idleRequested = true
					output = "Entering idle phase."
				case "claim_task":
					output = t.taskMgr.Claim(asInt(block.Input["task_id"]), name)
				case "send_message":
					output = t.bus.Send(name, asString(block.Input["to"]), asString(block.Input["content"]), "message", nil)
				case "bash":
					output = runBash(asString(block.Input["command"]))
				case "read_file":
					output = runRead(asString(block.Input["path"]), 0)
				case "write_file":
					output = runWrite(asString(block.Input["path"]), asString(block.Input["content"]))
				case "edit_file":
					output = runEdit(asString(block.Input["path"]), asString(block.Input["old_text"]), asString(block.Input["new_text"]))
				default:
					output = "Unknown"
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
		for i := 0; i < idleTimeout/maxInt(pollInterval, 1); i++ {
			time.Sleep(time.Duration(pollInterval) * time.Second)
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
			_ = t.taskMgr.Claim(asInt(task["id"]), name)
			if len(messages) <= 3 {
				messages = append([]llm.Message{
					llm.UserText(fmt.Sprintf("<identity>You are '%s', role: %s, team: %s.</identity>", name, role, teamName)),
					assistantText(fmt.Sprintf("I am %s. Continuing.", name)),
				}, messages...)
			}
			messages = append(messages, llm.UserText(fmt.Sprintf("<auto-claimed>Task #%d: %s\n%s</auto-claimed>", asInt(task["id"]), asString(task["subject"]), asString(task["description"]))))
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

func scanUnclaimedTasks() []map[string]any {
	files, _ := filepath.Glob(filepath.Join(tasksDir, "task_*.json"))
	out := make([]map[string]any, 0)
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		task := map[string]any{}
		if err := json.Unmarshal(data, &task); err != nil {
			continue
		}
		if asString(task["status"]) == "pending" && asString(task["owner"]) == "" && len(anyInts(task["blockedBy"])) == 0 {
			out = append(out, task)
		}
	}
	return out
}

func handleShutdownRequest(teammate string) string {
	reqID := randomID()
	shutdownReqs[reqID] = map[string]any{"target": teammate, "status": "pending"}
	_ = bus.Send("lead", teammate, "Please shut down.", "shutdown_request", map[string]any{"request_id": reqID})
	return fmt.Sprintf("Shutdown request %s sent to '%s'", reqID, teammate)
}

func handlePlanReview(requestID string, approve bool, feedback string) string {
	req := planReqs[requestID]
	if req == nil {
		return fmt.Sprintf("Error: Unknown plan request_id '%s'", requestID)
	}
	if approve {
		req["status"] = "approved"
	} else {
		req["status"] = "rejected"
	}
	_ = bus.Send("lead", asString(req["from"]), feedback, "plan_approval_response", map[string]any{
		"request_id": requestID,
		"approve":    approve,
		"feedback":   feedback,
	})
	return fmt.Sprintf("Plan %s for '%s'", asString(req["status"]), asString(req["from"]))
}

func runTool(client llm.Client, name string, input map[string]any) string {
	switch name {
	case "bash":
		return runBash(asString(input["command"]))
	case "read_file":
		return runRead(asString(input["path"]), asInt(input["limit"]))
	case "write_file":
		return runWrite(asString(input["path"]), asString(input["content"]))
	case "edit_file":
		return runEdit(asString(input["path"]), asString(input["old_text"]), asString(input["new_text"]))
	case "TodoWrite":
		items, ok := input["items"].([]any)
		if !ok {
			return "Error: items must be an array"
		}
		return todo.Update(items)
	case "task":
		agentType := asString(input["agent_type"])
		if agentType == "" {
			agentType = "Explore"
		}
		return runSubagent(client, asString(input["prompt"]), agentType)
	case "load_skill":
		return skills.Load(asString(input["name"]))
	case "compress":
		return "Compressing..."
	case "background_run":
		return bg.Run(asString(input["command"]), asInt(input["timeout"]))
	case "check_background":
		return bg.Check(asString(input["task_id"]))
	case "task_create":
		return taskMgr.Create(asString(input["subject"]), asString(input["description"]))
	case "task_get":
		return taskMgr.Get(asInt(input["task_id"]))
	case "task_update":
		return taskMgr.Update(asInt(input["task_id"]), asString(input["status"]), anyInts(input["add_blocked_by"]), anyInts(input["remove_blocked_by"]))
	case "task_list":
		return taskMgr.ListAll()
	case "spawn_teammate":
		return team.Spawn(asString(input["name"]), asString(input["role"]), asString(input["prompt"]))
	case "list_teammates":
		return team.ListAll()
	case "send_message":
		return bus.Send("lead", asString(input["to"]), asString(input["content"]), asString(input["msg_type"]), nil)
	case "read_inbox":
		return bus.ReadInboxJSON("lead")
	case "broadcast":
		return bus.Broadcast("lead", asString(input["content"]), team.MemberNames())
	case "shutdown_request":
		return handleShutdownRequest(asString(input["teammate"]))
	case "plan_approval":
		return handlePlanReview(asString(input["request_id"]), asBool(input["approve"]), asString(input["feedback"]))
	case "idle":
		return "Lead does not idle."
	case "claim_task":
		return taskMgr.Claim(asInt(input["task_id"]), "lead")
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
	cmd.Dir = workDir
	output, err := cmd.CombinedOutput()
	if err != nil && ctx.Err() == context.DeadlineExceeded {
		return "Error: Timeout (120s)"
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
	return fmt.Sprintf("Wrote %d bytes to %s", len(content), path)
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

func safePath(path string) (string, error) {
	root := workDir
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

func assistantText(text string) llm.Message {
	return llm.Message{Role: "assistant", Content: []llm.ContentBlock{{Type: "text", Text: text}}}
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

func asBool(value any) bool {
	b, _ := value.(bool)
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func truncate(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return text[:limit]
}

func randomID() string {
	bytes := make([]byte, 4)
	_, err := rand.Read(bytes)
	if err != nil {
		return fmt.Sprintf("%08d", time.Now().UnixNano()%100000000)
	}
	return hex.EncodeToString(bytes)
}
