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

func safePath(raw string) (string, error) {
	target := filepath.Clean(filepath.Join(workDir, raw))
	rel, err := filepath.Rel(workDir, target)
	if err != nil {
		return "", err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("Path traversal blocked: %s resolves outside WORKDIR", raw)
	}
	return target, nil
}

func truncate(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return text[:limit] + fmt.Sprintf("\n... [truncated, %d total chars]", len(text))
}

func toolBash(command string, timeout int) string {
	dangerous := []string{"rm -rf /", "mkfs", "> /dev/sd", "dd if="}
	for _, pattern := range dangerous {
		if strings.Contains(command, pattern) {
			return fmt.Sprintf("Error: Refused to run dangerous command containing '%s'", pattern)
		}
	}

	printTool("bash", command)
	if timeout <= 0 {
		timeout = 30
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeout)*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-lc", command)
	cmd.Dir = workDir
	output, err := cmd.CombinedOutput()
	if ctx.Err() == context.DeadlineExceeded {
		return fmt.Sprintf("Error: Command timed out after %ds", timeout)
	}
	if err != nil {
		text := strings.TrimSpace(string(output))
		if text == "" {
			return fmt.Sprintf("Error: %v", err)
		}
		return truncate(text, maxToolOutput)
	}

	text := strings.TrimSpace(string(output))
	if text == "" {
		return "[no output]"
	}
	return truncate(text, maxToolOutput)
}

func toolReadFile(filePath string) string {
	printTool("read_file", filePath)
	target, err := safePath(filePath)
	if err != nil {
		return err.Error()
	}
	info, err := os.Stat(target)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Sprintf("Error: File not found: %s", filePath)
		}
		return fmt.Sprintf("Error: %v", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Sprintf("Error: Not a file: %s", filePath)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		return fmt.Sprintf("Error: %v", err)
	}
	return truncate(string(data), maxToolOutput)
}

func toolWriteFile(filePath, content string) string {
	printTool("write_file", filePath)
	target, err := safePath(filePath)
	if err != nil {
		return err.Error()
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return fmt.Sprintf("Error: %v", err)
	}
	if err := os.WriteFile(target, []byte(content), 0o644); err != nil {
		return fmt.Sprintf("Error: %v", err)
	}
	return fmt.Sprintf("Successfully wrote %d chars to %s", len(content), filePath)
}

func toolEditFile(filePath, oldString, newString string) string {
	printTool("edit_file", fmt.Sprintf("%s (replace %d chars)", filePath, len(oldString)))
	target, err := safePath(filePath)
	if err != nil {
		return err.Error()
	}
	data, err := os.ReadFile(target)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Sprintf("Error: File not found: %s", filePath)
		}
		return fmt.Sprintf("Error: %v", err)
	}

	content := string(data)
	count := strings.Count(content, oldString)
	if count == 0 {
		return "Error: old_string not found in file. Make sure it matches exactly."
	}
	if count > 1 {
		return fmt.Sprintf("Error: old_string found %d times. It must be unique. Provide more surrounding context.", count)
	}

	updated := strings.Replace(content, oldString, newString, 1)
	if err := os.WriteFile(target, []byte(updated), 0o644); err != nil {
		return fmt.Sprintf("Error: %v", err)
	}
	return fmt.Sprintf("Successfully edited %s", filePath)
}

func processToolCall(toolName string, toolInput map[string]any) string {
	handler := toolHandlers[toolName]
	if handler == nil {
		return fmt.Sprintf("Error: Unknown tool '%s'", toolName)
	}
	defer func() {
		if recover() != nil {
		}
	}()
	return handler(toolInput)
}
