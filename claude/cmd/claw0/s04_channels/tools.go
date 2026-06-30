package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func toolMemoryWrite(content string) string {
	printTool("memory_write", fmt.Sprintf("%d chars", len(content)))
	if err := os.MkdirAll(filepath.Dir(memoryFile), 0o755); err != nil {
		return "Error: " + err.Error()
	}
	file, err := os.OpenFile(memoryFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return "Error: " + err.Error()
	}
	defer file.Close()
	if _, err := file.WriteString("\n- " + content + "\n"); err != nil {
		return "Error: " + err.Error()
	}
	return "Written to memory: " + truncate(content, 80) + "..."
}

func toolMemorySearch(query string) string {
	printTool("memory_search", query)
	data, err := os.ReadFile(memoryFile)
	if err != nil {
		return "Memory file is empty."
	}
	lines := strings.Split(string(data), "\n")
	matches := make([]string, 0)
	for _, line := range lines {
		if strings.Contains(strings.ToLower(line), strings.ToLower(query)) {
			matches = append(matches, line)
		}
	}
	if len(matches) == 0 {
		return fmt.Sprintf("No matches for '%s'.", query)
	}
	if len(matches) > 20 {
		matches = matches[:20]
	}
	return strings.Join(matches, "\n")
}

func processToolCall(toolName string, toolInput map[string]any) string {
	switch toolName {
	case "memory_write":
		return toolMemoryWrite(asString(toolInput["content"]))
	case "memory_search":
		return toolMemorySearch(asString(toolInput["query"]))
	default:
		return fmt.Sprintf("Error: Unknown tool '%s'", toolName)
	}
}
