package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"claude/llm"
)

func memoryTools() []llm.Tool {
	return []llm.Tool{
		{
			Name:        "memory_write",
			Description: "Save an important fact or preference to long-term memory.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"content": map[string]any{"type": "string", "description": "The fact or preference to remember."},
				},
				"required": []string{"content"},
			},
		},
		{
			Name:        "memory_search",
			Description: "Search long-term memory for relevant information.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{"type": "string", "description": "Search query."},
				},
				"required": []string{"query"},
			},
		},
	}
}

type MemoryStore struct {
	workspaceDir string
	memoryPath   string
}

func NewMemoryStore(workspaceDir string) *MemoryStore {
	return &MemoryStore{
		workspaceDir: workspaceDir,
		memoryPath:   filepath.Join(workspaceDir, "MEMORY.md"),
	}
}

func (m *MemoryStore) LoadEvergreen() string {
	data, err := os.ReadFile(m.memoryPath)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func (m *MemoryStore) WriteMemory(content string) string {
	content = strings.TrimSpace(content)
	if content == "" {
		return "Memory saved (0 chars)"
	}
	existing := m.LoadEvergreen()
	updated := content
	if existing != "" {
		updated = existing + "\n\n" + content
	}
	if err := os.WriteFile(m.memoryPath, []byte(updated), 0o644); err != nil {
		return "Error writing memory: " + err.Error()
	}
	return fmt.Sprintf("Memory saved (%d chars)", len(content))
}

func (m *MemoryStore) SearchMemory(query string) string {
	query = strings.TrimSpace(query)
	text := m.LoadEvergreen()
	if text == "" {
		return "No memories found."
	}
	lines := strings.Split(text, "\n")
	matches := make([]string, 0)
	for _, line := range lines {
		if strings.Contains(strings.ToLower(line), strings.ToLower(query)) {
			matches = append(matches, line)
		}
		if len(matches) >= 10 {
			break
		}
	}
	if len(matches) == 0 {
		return fmt.Sprintf("No memories matching '%s'.", query)
	}
	return strings.Join(matches, "\n")
}

func processToolCall(toolName string, toolInput map[string]any) string {
	switch toolName {
	case "memory_write":
		return memoryStore.WriteMemory(asString(toolInput["content"]))
	case "memory_search":
		return memoryStore.SearchMemory(asString(toolInput["query"]))
	default:
		return fmt.Sprintf("Unknown tool: %s", toolName)
	}
}

func asString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func envInt(name string, fallback int) int {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback
	}
	var n int
	if _, err := fmt.Sscanf(value, "%d", &n); err != nil {
		return fallback
	}
	return n
}

func envFloat(name string, fallback float64) float64 {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback
	}
	var n float64
	if _, err := fmt.Sscanf(value, "%f", &n); err != nil {
		return fallback
	}
	return fallbackIfNonPositive(n, fallback)
}

func fallbackIfNonPositive(value, fallback float64) float64 {
	if value <= 0 {
		return fallback
	}
	return value
}

func nowString() string {
	return time.Now().Format("2006-01-02 15:04:05")
}
