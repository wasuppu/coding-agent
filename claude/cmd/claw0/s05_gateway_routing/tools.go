package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"claude/llm"
)

var tools = []llm.Tool{
	{
		Name:        "read_file",
		Description: "Read the contents of a file.",
		InputSchema: map[string]any{
			"type": "object",
			"required": []string{
				"file_path",
			},
			"properties": map[string]any{
				"file_path": map[string]any{
					"type":        "string",
					"description": "Path to the file.",
				},
			},
		},
	},
	{
		Name:        "get_current_time",
		Description: "Get the current date and time in UTC.",
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{},
		},
	},
}

func toolReadFile(filePath string) string {
	p := filepath.Clean(filePath)
	if !filepath.IsAbs(p) {
		p = filepath.Join(projectDir, p)
	}
	data, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Sprintf("Error: File not found: %s", filePath)
		}
		return fmt.Sprintf("Error: %v", err)
	}
	content := string(data)
	if len(content) > maxToolOutput {
		return content[:maxToolOutput] + fmt.Sprintf("\n... [truncated, %d total chars]", len(content))
	}
	return content
}

func toolGetCurrentTime() string {
	return nowUTC()
}

func processToolCall(name string, input map[string]any) string {
	switch name {
	case "read_file":
		return toolReadFile(asString(input["file_path"]))
	case "get_current_time":
		return toolGetCurrentTime()
	default:
		return fmt.Sprintf("Error: Unknown tool '%s'", name)
	}
}

func truncate(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return text[:limit]
}

func sortStrings(items []string) {
	for i := 0; i < len(items)-1; i++ {
		for j := i + 1; j < len(items); j++ {
			if strings.Compare(items[i], items[j]) > 0 {
				items[i], items[j] = items[j], items[i]
			}
		}
	}
}
