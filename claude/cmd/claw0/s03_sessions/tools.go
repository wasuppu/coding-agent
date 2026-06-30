package main

import (
	"fmt"
	"os"
	"strings"
	"time"
)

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
	content := string(data)
	if len(content) > maxToolOutput {
		return content[:maxToolOutput] + fmt.Sprintf("\n... [truncated, %d total chars]", len(content))
	}
	return content
}

func toolListDirectory(directory string) string {
	if directory == "" {
		directory = "."
	}
	printTool("list_directory", directory)
	target, err := safePath(directory)
	if err != nil {
		return err.Error()
	}
	info, err := os.Stat(target)
	if err != nil {
		if os.IsNotExist(err) {
			return "Error: Directory not found: " + directory
		}
		return "Error: " + err.Error()
	}
	if !info.IsDir() {
		return "Error: Not a directory: " + directory
	}
	entries, err := os.ReadDir(target)
	if err != nil {
		return "Error: " + err.Error()
	}
	if len(entries) == 0 {
		return "[empty directory]"
	}
	lines := make([]string, 0, len(entries))
	for _, entry := range entries {
		prefix := "[file] "
		if entry.IsDir() {
			prefix = "[dir]  "
		}
		lines = append(lines, prefix+entry.Name())
	}
	return strings.Join(lines, "\n")
}

func toolGetCurrentTime() string {
	printTool("get_current_time", "")
	return time.Now().UTC().Format("2006-01-02 15:04:05 UTC")
}

func processToolCall(toolName string, toolInput map[string]any) string {
	switch toolName {
	case "read_file":
		return toolReadFile(asString(toolInput["file_path"]))
	case "list_directory":
		return toolListDirectory(asString(toolInput["directory"]))
	case "get_current_time":
		return toolGetCurrentTime()
	default:
		return fmt.Sprintf("Error: Unknown tool '%s'", toolName)
	}
}
