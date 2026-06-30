package main

import (
	"encoding/json"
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
			Description: "Search long-term memory for relevant facts.",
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

type SoulSystem struct {
	personality string
}

func NewSoulSystem() *SoulSystem {
	path := filepath.Join(workspaceDir, "SOUL.md")
	data, err := os.ReadFile(path)
	if err != nil {
		return &SoulSystem{}
	}
	return &SoulSystem{personality: string(data)}
}

func (s *SoulSystem) GetSystemPrompt() string {
	base := systemPrompt
	if strings.TrimSpace(s.personality) != "" {
		base = strings.TrimSpace(s.personality) + "\n\n" + base
	}
	return base
}

type MemoryStore struct {
	memoryFile string
}

func NewMemoryStore() *MemoryStore {
	path := filepath.Join(workspaceDir, "memory.jsonl")
	if _, err := os.Stat(path); os.IsNotExist(err) {
		_ = os.WriteFile(path, nil, 0o644)
	}
	return &MemoryStore{memoryFile: path}
}

func (m *MemoryStore) Write(content string) string {
	entry := map[string]any{
		"content": content,
		"time":    float64(time.Now().Unix()),
	}
	file, err := os.OpenFile(m.memoryFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return "Error writing memory: " + err.Error()
	}
	defer file.Close()
	data, _ := json.Marshal(entry)
	_, _ = file.Write(append(data, '\n'))
	return "Saved: " + truncate(content, 50)
}

func (m *MemoryStore) Search(query string) string {
	data, err := os.ReadFile(m.memoryFile)
	if err != nil {
		return "No memories found."
	}
	queryLower := strings.ToLower(query)
	results := make([]string, 0)
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		entry := map[string]any{}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			continue
		}
		content, _ := entry["content"].(string)
		if strings.Contains(strings.ToLower(content), queryLower) {
			results = append(results, content)
		}
	}
	if len(results) == 0 {
		return "No memories found."
	}
	if len(results) > 5 {
		results = results[len(results)-5:]
	}
	lines := make([]string, 0, len(results))
	for _, item := range results {
		lines = append(lines, "- "+item)
	}
	return strings.Join(lines, "\n")
}

func processToolCall(toolName string, toolInput map[string]any, memory *MemoryStore) string {
	switch toolName {
	case "memory_write":
		return memory.Write(asString(toolInput["content"]))
	case "memory_search":
		return memory.Search(asString(toolInput["query"]))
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

func truncate(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return text[:limit]
}

func nowUnix() float64 {
	return float64(time.Now().Unix())
}
