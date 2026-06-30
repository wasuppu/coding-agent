package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var dangerousShellTokens = []string{"rm -rf /", "sudo", "shutdown", "reboot", "> /dev/"}

type BackgroundTask struct {
	Status  string
	Result  string
	Command string
}

type BackgroundNotification struct {
	TaskID  string
	Status  string
	Command string
	Result  string
}

type BackgroundManager struct {
	mu     sync.Mutex
	tasks  map[string]*BackgroundTask
	notifs []BackgroundNotification
}

func NewBackgroundManager() *BackgroundManager {
	return &BackgroundManager{
		tasks:  map[string]*BackgroundTask{},
		notifs: []BackgroundNotification{},
	}
}

func (b *BackgroundManager) Run(command string) string {
	taskID := randomID()
	b.mu.Lock()
	b.tasks[taskID] = &BackgroundTask{
		Status:  "running",
		Result:  "",
		Command: command,
	}
	b.mu.Unlock()

	go b.execute(taskID, command)
	return fmt.Sprintf("Background task %s started: %s", taskID, truncate(command, 80))
}

func (b *BackgroundManager) execute(taskID, command string) {
	status := "completed"
	output := ""

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, "bash", "-lc", command)
	cmd.Dir = workdir()
	data, err := cmd.CombinedOutput()
	if err != nil && ctx.Err() == context.DeadlineExceeded {
		status = "timeout"
		output = "Error: Timeout (300s)"
	} else if err != nil {
		status = "error"
		text := strings.TrimSpace(string(data))
		if text != "" {
			output = truncate(text, 50000)
		} else {
			output = "Error: " + err.Error()
		}
	} else {
		output = truncate(strings.TrimSpace(string(data)), 50000)
		if output == "" {
			output = "(no output)"
		}
	}

	b.mu.Lock()
	task := b.tasks[taskID]
	if task != nil {
		task.Status = status
		task.Result = output
	}
	b.notifs = append(b.notifs, BackgroundNotification{
		TaskID:  taskID,
		Status:  status,
		Command: truncate(command, 80),
		Result:  truncate(output, 500),
	})
	b.mu.Unlock()
}

func (b *BackgroundManager) Check(taskID string) string {
	b.mu.Lock()
	defer b.mu.Unlock()

	if taskID != "" {
		task := b.tasks[taskID]
		if task == nil {
			return fmt.Sprintf("Error: Unknown task %s", taskID)
		}
		result := task.Result
		if result == "" {
			result = "(running)"
		}
		return fmt.Sprintf("[%s] %s\n%s", task.Status, truncate(task.Command, 60), result)
	}

	if len(b.tasks) == 0 {
		return "No background tasks."
	}
	lines := make([]string, 0, len(b.tasks))
	for taskID, task := range b.tasks {
		lines = append(lines, fmt.Sprintf("%s: [%s] %s", taskID, task.Status, truncate(task.Command, 60)))
	}
	return strings.Join(lines, "\n")
}

func (b *BackgroundManager) DrainNotifications() []BackgroundNotification {
	b.mu.Lock()
	defer b.mu.Unlock()

	out := make([]BackgroundNotification, len(b.notifs))
	copy(out, b.notifs)
	b.notifs = b.notifs[:0]
	return out
}

func randomID() string {
	bytes := make([]byte, 4)
	_, err := rand.Read(bytes)
	if err != nil {
		return fmt.Sprintf("%08d", time.Now().UnixNano()%100000000)
	}
	return hex.EncodeToString(bytes)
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
	case "background_run":
		command, _ := input["command"].(string)
		return bg.Run(command)
	case "check_background":
		taskID, _ := input["task_id"].(string)
		return bg.Check(taskID)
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
