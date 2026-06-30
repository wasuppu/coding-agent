package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

var dangerousShellTokens = []string{"rm -rf /", "sudo", "shutdown", "reboot", "> /dev/"}

type Task struct {
	ID          int    `json:"id"`
	Subject     string `json:"subject"`
	Description string `json:"description"`
	Status      string `json:"status"`
	BlockedBy   []int  `json:"blockedBy"`
	Owner       string `json:"owner"`
}

type TaskManager struct {
	dir    string
	nextID int
}

func NewTaskManager(dir string) *TaskManager {
	_ = os.MkdirAll(dir, 0o755)
	maxID := maxTaskID(dir)
	return &TaskManager{
		dir:    dir,
		nextID: maxID + 1,
	}
}

func maxTaskID(dir string) int {
	maxID := 0
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, "task_") || !strings.HasSuffix(name, ".json") {
			continue
		}
		idText := strings.TrimSuffix(strings.TrimPrefix(name, "task_"), ".json")
		id, err := strconv.Atoi(idText)
		if err == nil && id > maxID {
			maxID = id
		}
	}
	return maxID
}

func (t *TaskManager) load(taskID int) (Task, error) {
	path := filepath.Join(t.dir, fmt.Sprintf("task_%d.json", taskID))
	data, err := os.ReadFile(path)
	if err != nil {
		return Task{}, fmt.Errorf("Task %d not found", taskID)
	}
	var task Task
	if err := json.Unmarshal(data, &task); err != nil {
		return Task{}, err
	}
	return task, nil
}

func (t *TaskManager) save(task Task) error {
	path := filepath.Join(t.dir, fmt.Sprintf("task_%d.json", task.ID))
	data, err := json.MarshalIndent(task, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

func (t *TaskManager) Create(subject, description string) string {
	task := Task{
		ID:          t.nextID,
		Subject:     subject,
		Description: description,
		Status:      "pending",
		BlockedBy:   []int{},
		Owner:       "",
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

func (t *TaskManager) Update(taskID int, status string, addBlockedBy, removeBlockedBy []int) string {
	task, err := t.load(taskID)
	if err != nil {
		return "Error: " + err.Error()
	}

	if status != "" {
		if status != "pending" && status != "in_progress" && status != "completed" {
			return "Error: Invalid status: " + status
		}
		task.Status = status
		if status == "completed" {
			_ = t.clearDependency(taskID)
		}
	}
	for _, id := range addBlockedBy {
		if !slices.Contains(task.BlockedBy, id) {
			task.BlockedBy = append(task.BlockedBy, id)
		}
	}
	if len(removeBlockedBy) > 0 {
		filtered := make([]int, 0, len(task.BlockedBy))
		for _, id := range task.BlockedBy {
			if !slices.Contains(removeBlockedBy, id) {
				filtered = append(filtered, id)
			}
		}
		task.BlockedBy = filtered
	}
	if err := t.save(task); err != nil {
		return "Error: " + err.Error()
	}
	return mustJSON(task)
}

func (t *TaskManager) clearDependency(completedID int) error {
	entries, err := os.ReadDir(t.dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, "task_") || !strings.HasSuffix(name, ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(t.dir, name))
		if err != nil {
			continue
		}
		var task Task
		if err := json.Unmarshal(data, &task); err != nil {
			continue
		}
		if slices.Contains(task.BlockedBy, completedID) {
			filtered := make([]int, 0, len(task.BlockedBy))
			for _, id := range task.BlockedBy {
				if id != completedID {
					filtered = append(filtered, id)
				}
			}
			task.BlockedBy = filtered
			_ = t.save(task)
		}
	}
	return nil
}

func (t *TaskManager) ListAll() string {
	entries, err := os.ReadDir(t.dir)
	if err != nil {
		return "Error: " + err.Error()
	}
	type taskFile struct {
		id   int
		path string
	}
	files := make([]taskFile, 0)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, "task_") || !strings.HasSuffix(name, ".json") {
			continue
		}
		idText := strings.TrimSuffix(strings.TrimPrefix(name, "task_"), ".json")
		id, err := strconv.Atoi(idText)
		if err != nil {
			continue
		}
		files = append(files, taskFile{id: id, path: filepath.Join(t.dir, name)})
	}
	slices.SortFunc(files, func(a, b taskFile) int { return a.id - b.id })
	if len(files) == 0 {
		return "No tasks."
	}
	lines := make([]string, 0, len(files))
	for _, file := range files {
		data, err := os.ReadFile(file.path)
		if err != nil {
			continue
		}
		var task Task
		if err := json.Unmarshal(data, &task); err != nil {
			continue
		}
		marker := map[string]string{
			"pending":     "[ ]",
			"in_progress": "[>]",
			"completed":   "[x]",
		}[task.Status]
		if marker == "" {
			marker = "[?]"
		}
		blocked := ""
		if len(task.BlockedBy) > 0 {
			blocked = fmt.Sprintf(" (blocked by: %v)", task.BlockedBy)
		}
		lines = append(lines, fmt.Sprintf("%s #%d: %s%s", marker, task.ID, task.Subject, blocked))
	}
	return strings.Join(lines, "\n")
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
	case "task_update":
		taskID := asInt(input["task_id"])
		status, _ := input["status"].(string)
		return tasks.Update(taskID, status, asIntSlice(input["addBlockedBy"]), asIntSlice(input["removeBlockedBy"]))
	case "task_list":
		return tasks.ListAll()
	case "task_get":
		return tasks.Get(asInt(input["task_id"]))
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

func asIntSlice(value any) []int {
	raw, ok := value.([]any)
	if !ok {
		return nil
	}
	out := make([]int, 0, len(raw))
	for _, item := range raw {
		out = append(out, asInt(item))
	}
	return out
}

func mustJSON(value any) string {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return fmt.Sprintf("Error: %v", err)
	}
	return string(data)
}
