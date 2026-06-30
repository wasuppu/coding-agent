package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"claude/llm"
)

func agentTools() []llm.Tool {
	return []llm.Tool{
		{
			Name: "bash",
			Description: "Run a shell command and return its output. " +
				"Use for system commands, git, package managers, etc.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"command": map[string]any{"type": "string", "description": "The shell command to execute."},
					"timeout": map[string]any{"type": "integer", "description": "Timeout in seconds. Default 30."},
				},
				"required": []string{"command"},
			},
		},
		{
			Name:        "read_file",
			Description: "Read the contents of a file.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"file_path": map[string]any{"type": "string", "description": "Path to the file (relative to working directory)."},
				},
				"required": []string{"file_path"},
			},
		},
	}
}

func safePath(raw string) (string, error) {
	target := filepath.Clean(raw)
	if !filepath.IsAbs(target) {
		target = filepath.Join(projectDir, target)
	}
	target = filepath.Clean(target)
	root := filepath.Clean(projectDir)
	if !strings.HasPrefix(target, root) {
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
	if timeout <= 0 {
		timeout = 30
	}
	printTool("bash", command)
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeout)*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "zsh", "-lc", command)
	cmd.Dir = projectDir
	output, err := runWithTimeout(cmd, timeout)
	if err != nil {
		return "Error: " + err.Error()
	}
	if output == "" {
		return "[no output]"
	}
	return truncate(output, maxToolOutput)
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
			return "Error: File not found: " + filePath
		}
		return "Error: " + err.Error()
	}
	if !info.Mode().IsRegular() {
		return "Error: Not a file: " + filePath
	}
	data, err := os.ReadFile(target)
	if err != nil {
		return "Error: " + err.Error()
	}
	return truncate(string(data), maxToolOutput)
}

func processToolCall(toolName string, toolInput map[string]any) string {
	switch toolName {
	case "bash":
		return toolBash(asString(toolInput["command"]), asInt(toolInput["timeout"], 30))
	case "read_file":
		return toolReadFile(asString(toolInput["file_path"]))
	default:
		return fmt.Sprintf("Error: Unknown tool '%s'", toolName)
	}
}

func asString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func asInt(v any, fallback int) int {
	switch n := v.(type) {
	case int:
		return n
	case float64:
		return int(n)
	default:
		return fallback
	}
}

func runWithTimeout(cmd *exec.Cmd, timeout int) (string, error) {
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	output := stdout.String()
	if stderr.Len() > 0 {
		if output != "" {
			output += "\n--- stderr ---\n"
		}
		output += stderr.String()
	}
	if err == nil {
		return output, nil
	}
	if errorsIsDeadline(err) {
		return "", fmt.Errorf("Command timed out after %ds", timeout)
	}
	if exitErr := strings.TrimSpace(output); exitErr != "" {
		return output, nil
	}
	return "", err
}

func errorsIsDeadline(err error) bool {
	return strings.Contains(strings.ToLower(err.Error()), "deadline exceeded") || strings.Contains(strings.ToLower(err.Error()), "killed")
}
