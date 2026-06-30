package main

import (
	"fmt"

	"claude/llm"
)

func memoryTools() []llm.Tool {
	return []llm.Tool{
		{
			Name: "memory_write",
			Description: "Save an important fact or observation to long-term memory. " +
				"Use when you learn something worth remembering about the user or context.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"content":  map[string]any{"type": "string", "description": "The fact or observation to remember."},
					"category": map[string]any{"type": "string", "description": "Category: preference, fact, context, etc."},
				},
				"required": []string{"content"},
			},
		},
		{
			Name:        "memory_search",
			Description: "Search stored memories for relevant information, ranked by similarity.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{"type": "string", "description": "Search query."},
					"top_k": map[string]any{"type": "integer", "description": "Max results. Default: 5."},
				},
				"required": []string{"query"},
			},
		},
	}
}

func toolMemoryWrite(content, category string) string {
	if category == "" {
		category = "general"
	}
	printTool("memory_write", fmt.Sprintf("[%s] %s...", category, truncate(content, 60)))
	return memoryStore.WriteMemory(content, category)
}

func toolMemorySearch(query string, topK int) string {
	printTool("memory_search", query)
	if topK <= 0 {
		topK = 5
	}
	results := memoryStore.HybridSearch(query, topK)
	if len(results) == 0 {
		return "No relevant memories found."
	}
	lines := make([]string, 0, len(results))
	for _, r := range results {
		lines = append(lines, fmt.Sprintf("[%s] (score: %.4f) %s", r.Path, r.Score, r.Snippet))
	}
	return joinLines(lines)
}

func processToolCall(toolName string, toolInput map[string]any) string {
	switch toolName {
	case "memory_write":
		return toolMemoryWrite(asString(toolInput["content"]), asString(toolInput["category"]))
	case "memory_search":
		return toolMemorySearch(asString(toolInput["query"]), asInt(toolInput["top_k"]))
	default:
		return fmt.Sprintf("Error: Unknown tool '%s'", toolName)
	}
}
