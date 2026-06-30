package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

var dangerousShellTokens = []string{"rm -rf /", "sudo", "shutdown", "reboot", "> /dev/"}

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
	if text == "" && err != nil {
		return fmt.Sprintf("Error: %v", err)
	}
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

type TodoItem struct {
	ID     string
	Text   string
	Status string
}

type TodoManager struct {
	Items []TodoItem
}

func (t *TodoManager) Update(items []any) string {
	if len(items) > 20 {
		return "Error: Max 20 todos allowed"
	}

	validated := make([]TodoItem, 0, len(items))
	inProgressCount := 0

	for i, rawItem := range items {
		item, ok := rawItem.(map[string]any)
		if !ok {
			return fmt.Sprintf("Error: Item %d: invalid item", i+1)
		}

		id := strings.TrimSpace(asString(item["id"]))
		if id == "" {
			id = fmt.Sprintf("%d", i+1)
		}
		text := strings.TrimSpace(asString(item["text"]))
		status := strings.ToLower(strings.TrimSpace(asString(item["status"])))
		if status == "" {
			status = "pending"
		}

		if text == "" {
			return fmt.Sprintf("Error: Item %s: text required", id)
		}
		if status != "pending" && status != "in_progress" && status != "completed" {
			return fmt.Sprintf("Error: Item %s: invalid status '%s'", id, status)
		}
		if status == "in_progress" {
			inProgressCount++
		}

		validated = append(validated, TodoItem{
			ID:     id,
			Text:   text,
			Status: status,
		})
	}

	if inProgressCount > 1 {
		return "Error: Only one task can be in_progress at a time"
	}

	t.Items = validated
	return t.Render()
}

func (t *TodoManager) Render() string {
	if len(t.Items) == 0 {
		return "No todos."
	}

	lines := make([]string, 0, len(t.Items)+1)
	done := 0
	for _, item := range t.Items {
		marker := map[string]string{
			"pending":     "[ ]",
			"in_progress": "[>]",
			"completed":   "[x]",
		}[item.Status]
		if item.Status == "completed" {
			done++
		}
		lines = append(lines, fmt.Sprintf("%s #%s: %s", marker, item.ID, item.Text))
	}
	lines = append(lines, fmt.Sprintf("\n(%d/%d completed)", done, len(t.Items)))
	return strings.Join(lines, "\n")
}

func asString(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case fmt.Stringer:
		return v.String()
	case nil:
		return ""
	default:
		return fmt.Sprint(v)
	}
}
