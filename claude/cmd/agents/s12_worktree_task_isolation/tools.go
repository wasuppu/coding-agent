package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"claude/llm"
)

var dangerousShellTokens = []string{"rm -rf /", "sudo", "shutdown", "reboot", "> /dev/"}

type EventBus struct {
	path string
}

func NewEventBus(path string) *EventBus {
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	if _, err := os.Stat(path); err != nil {
		_ = os.WriteFile(path, []byte(""), 0o644)
	}
	return &EventBus{path: path}
}

func (e *EventBus) Emit(event string, task map[string]any, worktree map[string]any, errText string) {
	payload := map[string]any{
		"event":    event,
		"ts":       float64(time.Now().UnixNano()) / 1e9,
		"task":     taskOrEmpty(task),
		"worktree": taskOrEmpty(worktree),
	}
	if errText != "" {
		payload["error"] = errText
	}
	data, _ := json.Marshal(payload)
	file, err := os.OpenFile(e.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	defer file.Close()
	_, _ = file.Write(append(data, '\n'))
}

func (e *EventBus) ListRecent(limit int) string {
	n := limit
	if n <= 0 {
		n = 20
	}
	if n > 200 {
		n = 200
	}
	data, err := os.ReadFile(e.path)
	if err != nil {
		return "[]"
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	items := make([]map[string]any, 0, len(lines))
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		item := map[string]any{}
		if err := json.Unmarshal([]byte(line), &item); err != nil {
			items = append(items, map[string]any{
				"event": "parse_error",
				"raw":   line,
			})
			continue
		}
		items = append(items, item)
	}
	return mustJSON(items)
}

type TaskManager struct {
	dir    string
	nextID int
}

func NewTaskManager(dir string) *TaskManager {
	_ = os.MkdirAll(dir, 0o755)
	t := &TaskManager{dir: dir}
	t.nextID = t.maxID() + 1
	return t
}

func (t *TaskManager) maxID() int {
	files, err := filepath.Glob(filepath.Join(t.dir, "task_*.json"))
	if err != nil {
		return 0
	}
	maxID := 0
	for _, path := range files {
		var id int
		if _, err := fmt.Sscanf(filepath.Base(path), "task_%d.json", &id); err == nil && id > maxID {
			maxID = id
		}
	}
	return maxID
}

func (t *TaskManager) path(taskID int) string {
	return filepath.Join(t.dir, fmt.Sprintf("task_%d.json", taskID))
}

func (t *TaskManager) load(taskID int) (map[string]any, error) {
	data, err := os.ReadFile(t.path(taskID))
	if err != nil {
		return nil, fmt.Errorf("Task %d not found", taskID)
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
	return os.WriteFile(t.path(asInt(task["id"])), data, 0o644)
}

func (t *TaskManager) Create(subject, description string) string {
	now := float64(time.Now().UnixNano()) / 1e9
	task := map[string]any{
		"id":          t.nextID,
		"subject":     subject,
		"description": description,
		"status":      "pending",
		"owner":       "",
		"worktree":    "",
		"blockedBy":   []any{},
		"created_at":  now,
		"updated_at":  now,
	}
	if err := t.save(task); err != nil {
		return "Error: " + err.Error()
	}
	t.nextID++
	return mustJSON(task)
}

func (t *TaskManager) Get(taskID int) string {
	task, err := t.load(taskID)
	if err != nil {
		return "Error: " + err.Error()
	}
	return mustJSON(task)
}

func (t *TaskManager) Exists(taskID int) bool {
	_, err := os.Stat(t.path(taskID))
	return err == nil
}

func (t *TaskManager) Update(taskID int, status, owner string, ownerSet bool) string {
	task, err := t.load(taskID)
	if err != nil {
		return "Error: " + err.Error()
	}
	if status != "" {
		if status != "pending" && status != "in_progress" && status != "completed" {
			return "Error: Invalid status: " + status
		}
		task["status"] = status
	}
	if ownerSet {
		task["owner"] = owner
	}
	task["updated_at"] = float64(time.Now().UnixNano()) / 1e9
	if err := t.save(task); err != nil {
		return "Error: " + err.Error()
	}
	return mustJSON(task)
}

func (t *TaskManager) BindWorktree(taskID int, worktree, owner string) string {
	task, err := t.load(taskID)
	if err != nil {
		return "Error: " + err.Error()
	}
	task["worktree"] = worktree
	if owner != "" {
		task["owner"] = owner
	}
	if asString(task["status"]) == "pending" {
		task["status"] = "in_progress"
	}
	task["updated_at"] = float64(time.Now().UnixNano()) / 1e9
	if err := t.save(task); err != nil {
		return "Error: " + err.Error()
	}
	return mustJSON(task)
}

func (t *TaskManager) UnbindWorktree(taskID int) string {
	task, err := t.load(taskID)
	if err != nil {
		return "Error: " + err.Error()
	}
	task["worktree"] = ""
	task["updated_at"] = float64(time.Now().UnixNano()) / 1e9
	if err := t.save(task); err != nil {
		return "Error: " + err.Error()
	}
	return mustJSON(task)
}

func (t *TaskManager) ListAll() string {
	files, err := filepath.Glob(filepath.Join(t.dir, "task_*.json"))
	if err != nil || len(files) == 0 {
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
			owner = " owner=" + value
		}
		worktree := ""
		if value := asString(task["worktree"]); value != "" {
			worktree = " wt=" + value
		}
		lines = append(lines, fmt.Sprintf("%s #%d: %s%s%s", marker, asInt(task["id"]), asString(task["subject"]), owner, worktree))
	}
	if len(lines) == 0 {
		return "No tasks."
	}
	return strings.Join(lines, "\n")
}

type WorktreeManager struct {
	repoRoot     string
	tasks        *TaskManager
	events       *EventBus
	dir          string
	indexPath    string
	gitAvailable bool
}

func NewWorktreeManager(repoRoot string, tasks *TaskManager, events *EventBus) *WorktreeManager {
	dir := filepath.Join(repoRoot, ".worktrees")
	_ = os.MkdirAll(dir, 0o755)
	indexPath := filepath.Join(dir, "index.json")
	if _, err := os.Stat(indexPath); err != nil {
		_ = os.WriteFile(indexPath, []byte("{\n  \"worktrees\": []\n}\n"), 0o644)
	}
	w := &WorktreeManager{
		repoRoot:  repoRoot,
		tasks:     tasks,
		events:    events,
		dir:       dir,
		indexPath: indexPath,
	}
	w.gitAvailable = w.isGitRepo()
	return w
}

func (w *WorktreeManager) isGitRepo() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "rev-parse", "--is-inside-work-tree")
	cmd.Dir = w.repoRoot
	return cmd.Run() == nil
}

func (w *WorktreeManager) runGit(args ...string) (string, error) {
	if !w.gitAvailable {
		return "", fmt.Errorf("Not in a git repository. worktree tools require git.")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = w.repoRoot
	output, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(output))
	if err != nil {
		if text == "" {
			text = fmt.Sprintf("git %s failed", strings.Join(args, " "))
		}
		return "", fmt.Errorf("%s", text)
	}
	if text == "" {
		text = "(no output)"
	}
	return text, nil
}

func (w *WorktreeManager) loadIndex() map[string]any {
	data, err := os.ReadFile(w.indexPath)
	if err != nil {
		return map[string]any{"worktrees": []any{}}
	}
	index := map[string]any{}
	if err := json.Unmarshal(data, &index); err != nil {
		return map[string]any{"worktrees": []any{}}
	}
	if _, ok := index["worktrees"]; !ok {
		index["worktrees"] = []any{}
	}
	return index
}

func (w *WorktreeManager) saveIndex(index map[string]any) error {
	data, err := json.MarshalIndent(index, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(w.indexPath, data, 0o644)
}

func (w *WorktreeManager) find(name string) map[string]any {
	index := w.loadIndex()
	items, _ := index["worktrees"].([]any)
	for _, raw := range items {
		entry, ok := raw.(map[string]any)
		if ok && asString(entry["name"]) == name {
			return entry
		}
	}
	return nil
}

func (w *WorktreeManager) validateName(name string) error {
	re := regexp.MustCompile(`^[A-Za-z0-9._-]{1,40}$`)
	if !re.MatchString(name) {
		return fmt.Errorf("Invalid worktree name. Use 1-40 chars: letters, numbers, ., _, -")
	}
	return nil
}

func (w *WorktreeManager) Create(name string, taskID int, taskIDSet bool, baseRef string) string {
	if err := w.validateName(name); err != nil {
		return "Error: " + err.Error()
	}
	if w.find(name) != nil {
		return fmt.Sprintf("Error: Worktree '%s' already exists in index", name)
	}
	if taskIDSet && !w.tasks.Exists(taskID) {
		return fmt.Sprintf("Error: Task %d not found", taskID)
	}
	if baseRef == "" {
		baseRef = "HEAD"
	}

	path := filepath.Join(w.dir, name)
	branch := "wt/" + name
	taskInfo := map[string]any{}
	if taskIDSet {
		taskInfo["id"] = taskID
	}
	w.events.Emit("worktree.create.before", taskInfo, map[string]any{
		"name":     name,
		"base_ref": baseRef,
	}, "")

	if _, err := w.runGit("worktree", "add", "-b", branch, path, baseRef); err != nil {
		w.events.Emit("worktree.create.failed", taskInfo, map[string]any{
			"name":     name,
			"base_ref": baseRef,
		}, err.Error())
		return "Error: " + err.Error()
	}

	entry := map[string]any{
		"name":       name,
		"path":       path,
		"branch":     branch,
		"task_id":    nil,
		"status":     "active",
		"created_at": float64(time.Now().UnixNano()) / 1e9,
	}
	if taskIDSet {
		entry["task_id"] = taskID
	}
	index := w.loadIndex()
	items, _ := index["worktrees"].([]any)
	index["worktrees"] = append(items, entry)
	if err := w.saveIndex(index); err != nil {
		return "Error: " + err.Error()
	}

	if taskIDSet {
		_ = w.tasks.BindWorktree(taskID, name, "")
	}

	w.events.Emit("worktree.create.after", taskInfo, map[string]any{
		"name":   name,
		"path":   path,
		"branch": branch,
		"status": "active",
	}, "")
	return mustJSON(entry)
}

func (w *WorktreeManager) ListAll() string {
	index := w.loadIndex()
	items, _ := index["worktrees"].([]any)
	if len(items) == 0 {
		return "No worktrees in index."
	}
	lines := make([]string, 0, len(items))
	for _, raw := range items {
		entry, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		suffix := ""
		if value := asInt(entry["task_id"]); value > 0 {
			suffix = fmt.Sprintf(" task=%d", value)
		}
		lines = append(lines, fmt.Sprintf("[%s] %s -> %s (%s)%s", asString(entry["status"]), asString(entry["name"]), asString(entry["path"]), asString(entry["branch"]), suffix))
	}
	return strings.Join(lines, "\n")
}

func (w *WorktreeManager) Status(name string) string {
	entry := w.find(name)
	if entry == nil {
		return fmt.Sprintf("Error: Unknown worktree '%s'", name)
	}
	path := asString(entry["path"])
	if _, err := os.Stat(path); err != nil {
		return fmt.Sprintf("Error: Worktree path missing: %s", path)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "status", "--short", "--branch")
	cmd.Dir = path
	output, _ := cmd.CombinedOutput()
	text := strings.TrimSpace(string(output))
	if text == "" {
		return "Clean worktree"
	}
	return text
}

func (w *WorktreeManager) Run(name, command string) string {
	for _, token := range dangerousShellTokens {
		if strings.Contains(command, token) {
			return "Error: Dangerous command blocked"
		}
	}
	entry := w.find(name)
	if entry == nil {
		return fmt.Sprintf("Error: Unknown worktree '%s'", name)
	}
	path := asString(entry["path"])
	if _, err := os.Stat(path); err != nil {
		return fmt.Sprintf("Error: Worktree path missing: %s", path)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-lc", command)
	cmd.Dir = path
	output, err := cmd.CombinedOutput()
	if err != nil && ctx.Err() == context.DeadlineExceeded {
		return "Error: Timeout (300s)"
	}
	text := strings.TrimSpace(string(output))
	if text == "" {
		text = "(no output)"
	}
	return truncate(text, 50000)
}

func (w *WorktreeManager) Remove(name string, force, completeTask bool) string {
	entry := w.find(name)
	if entry == nil {
		return fmt.Sprintf("Error: Unknown worktree '%s'", name)
	}

	taskInfo := map[string]any{}
	taskID := asInt(entry["task_id"])
	if taskID > 0 {
		taskInfo["id"] = taskID
	}
	w.events.Emit("worktree.remove.before", taskInfo, map[string]any{
		"name": name,
		"path": asString(entry["path"]),
	}, "")

	args := []string{"worktree", "remove"}
	if force {
		args = append(args, "--force")
	}
	args = append(args, asString(entry["path"]))
	if _, err := w.runGit(args...); err != nil {
		w.events.Emit("worktree.remove.failed", taskInfo, map[string]any{
			"name": name,
			"path": asString(entry["path"]),
		}, err.Error())
		return "Error: " + err.Error()
	}

	if completeTask && taskID > 0 {
		before, _ := w.tasks.load(taskID)
		_ = w.tasks.Update(taskID, "completed", "", false)
		_ = w.tasks.UnbindWorktree(taskID)
		w.events.Emit("task.completed", map[string]any{
			"id":      taskID,
			"subject": asString(before["subject"]),
			"status":  "completed",
		}, map[string]any{"name": name}, "")
	}

	index := w.loadIndex()
	items, _ := index["worktrees"].([]any)
	for i, raw := range items {
		entryItem, ok := raw.(map[string]any)
		if ok && asString(entryItem["name"]) == name {
			entryItem["status"] = "removed"
			entryItem["removed_at"] = float64(time.Now().UnixNano()) / 1e9
			items[i] = entryItem
		}
	}
	index["worktrees"] = items
	_ = w.saveIndex(index)

	w.events.Emit("worktree.remove.after", taskInfo, map[string]any{
		"name":   name,
		"path":   asString(entry["path"]),
		"status": "removed",
	}, "")
	return fmt.Sprintf("Removed worktree '%s'", name)
}

func (w *WorktreeManager) Keep(name string) string {
	entry := w.find(name)
	if entry == nil {
		return fmt.Sprintf("Error: Unknown worktree '%s'", name)
	}
	index := w.loadIndex()
	items, _ := index["worktrees"].([]any)
	var kept map[string]any
	for i, raw := range items {
		entryItem, ok := raw.(map[string]any)
		if ok && asString(entryItem["name"]) == name {
			entryItem["status"] = "kept"
			entryItem["kept_at"] = float64(time.Now().UnixNano()) / 1e9
			items[i] = entryItem
			kept = entryItem
		}
	}
	index["worktrees"] = items
	_ = w.saveIndex(index)

	taskInfo := map[string]any{}
	if taskID := asInt(entry["task_id"]); taskID > 0 {
		taskInfo["id"] = taskID
	}
	w.events.Emit("worktree.keep", taskInfo, map[string]any{
		"name":   name,
		"path":   asString(entry["path"]),
		"status": "kept",
	}, "")
	if kept == nil {
		return fmt.Sprintf("Error: Unknown worktree '%s'", name)
	}
	return mustJSON(kept)
}

func detectRepoRoot(cwd string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "rev-parse", "--show-toplevel")
	cmd.Dir = cwd
	output, err := cmd.Output()
	if err != nil {
		return cwd
	}
	root := strings.TrimSpace(string(output))
	if root == "" {
		return cwd
	}
	if _, err := os.Stat(root); err != nil {
		return cwd
	}
	return root
}

func runTool(name string, input map[string]any) string {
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
	case "task_create":
		subject, _ := input["subject"].(string)
		description, _ := input["description"].(string)
		return tasks.Create(subject, description)
	case "task_list":
		return tasks.ListAll()
	case "task_get":
		return tasks.Get(asInt(input["task_id"]))
	case "task_update":
		status, _ := input["status"].(string)
		owner, ownerSet := input["owner"].(string)
		return tasks.Update(asInt(input["task_id"]), status, owner, ownerSet)
	case "task_bind_worktree":
		worktree, _ := input["worktree"].(string)
		owner, _ := input["owner"].(string)
		return tasks.BindWorktree(asInt(input["task_id"]), worktree, owner)
	case "worktree_create":
		name, _ := input["name"].(string)
		baseRef, _ := input["base_ref"].(string)
		taskID, ok := input["task_id"]
		return trees.Create(name, asInt(taskID), ok, baseRef)
	case "worktree_list":
		return trees.ListAll()
	case "worktree_status":
		name, _ := input["name"].(string)
		return trees.Status(name)
	case "worktree_run":
		name, _ := input["name"].(string)
		command, _ := input["command"].(string)
		return trees.Run(name, command)
	case "worktree_keep":
		name, _ := input["name"].(string)
		return trees.Keep(name)
	case "worktree_remove":
		name, _ := input["name"].(string)
		force, _ := input["force"].(bool)
		completeTask, _ := input["complete_task"].(bool)
		return trees.Remove(name, force, completeTask)
	case "worktree_events":
		return events.ListRecent(asInt(input["limit"]))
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
	text := strings.TrimSpace(string(output))
	if text == "" {
		text = "(no output)"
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

func truncate(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return text[:limit]
}

func mustJSON(value any) string {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return fmt.Sprintf("Error: %v", err)
	}
	return string(data)
}

func taskOrEmpty(value map[string]any) map[string]any {
	if value == nil {
		return map[string]any{}
	}
	return value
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

func _unused(_ llm.Tool) {}
