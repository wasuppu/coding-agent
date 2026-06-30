package main

import (
	"fmt"
	"os"
	"strings"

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

type SoulSystem struct {
	soulPath string
}

func NewSoulSystem(workspaceDir string) *SoulSystem {
	return &SoulSystem{soulPath: workspaceDir + "/SOUL.md"}
}

func (s *SoulSystem) Load() string {
	data, err := os.ReadFile(s.soulPath)
	if err != nil {
		return "You are a helpful AI assistant."
	}
	text := strings.TrimSpace(string(data))
	if text == "" {
		return "You are a helpful AI assistant."
	}
	return text
}

func (s *SoulSystem) BuildSystemPrompt(extra string) string {
	parts := []string{s.Load()}
	if strings.TrimSpace(extra) != "" {
		parts = append(parts, extra)
	}
	return strings.Join(parts, "\n\n")
}

type MemoryStore struct {
	memoryPath string
}

func NewMemoryStore(workspaceDir string) *MemoryStore {
	return &MemoryStore{memoryPath: workspaceDir + "/MEMORY.md"}
}

func (m *MemoryStore) LoadEvergreen() string {
	data, err := os.ReadFile(m.memoryPath)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func (m *MemoryStore) WriteMemory(content string) string {
	existing := m.LoadEvergreen()
	updated := strings.TrimSpace(content)
	if existing != "" {
		updated = existing + "\n\n" + strings.TrimSpace(content)
	}
	if err := os.WriteFile(m.memoryPath, []byte(updated), 0o644); err != nil {
		return "Error writing memory: " + err.Error()
	}
	return fmt.Sprintf("Memory saved (%d chars)", len(content))
}

func (m *MemoryStore) SearchMemory(query string) string {
	text := m.LoadEvergreen()
	if text == "" {
		return "No memories found."
	}
	matches := make([]string, 0)
	for _, line := range strings.Split(text, "\n") {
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

func processToolCall(name string, input map[string]any, memory *MemoryStore) string {
	switch name {
	case "memory_write":
		return memory.WriteMemory(asString(input["content"]))
	case "memory_search":
		return memory.SearchMemory(asString(input["query"]))
	default:
		return "Unknown tool: " + name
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
	if n <= 0 {
		return fallback
	}
	return n
}

func truncate(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return text[:limit]
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}
