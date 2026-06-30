package main

import (
	"bufio"
	"fmt"
	"os"
	"strings"

	"claude/llm"

	"github.com/joho/godotenv"
)

var (
	model, system string
	todo          = &TodoManager{}
	tools         = []llm.Tool{
		{
			Name:        "bash",
			Description: "Run a shell command.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"command": map[string]any{"type": "string"},
				},
				"required": []string{"command"},
			},
		},
		{
			Name:        "read_file",
			Description: "Read file contents.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":  map[string]any{"type": "string"},
					"limit": map[string]any{"type": "integer"},
				},
				"required": []string{"path"},
			},
		},
		{
			Name:        "write_file",
			Description: "Write content to file.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":    map[string]any{"type": "string"},
					"content": map[string]any{"type": "string"},
				},
				"required": []string{"path", "content"},
			},
		},
		{
			Name:        "edit_file",
			Description: "Replace exact text in file.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":     map[string]any{"type": "string"},
					"old_text": map[string]any{"type": "string"},
					"new_text": map[string]any{"type": "string"},
				},
				"required": []string{"path", "old_text", "new_text"},
			},
		},
		{
			Name:        "todo",
			Description: "Update task list. Track progress on multi-step tasks.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"items": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"id":     map[string]any{"type": "string"},
								"text":   map[string]any{"type": "string"},
								"status": map[string]any{"type": "string", "enum": []string{"pending", "in_progress", "completed"}},
							},
							"required": []string{"id", "text", "status"},
						},
					},
				},
				"required": []string{"items"},
			},
		},
	}
	toolHandlers = map[string]func(map[string]any) string{
		"bash": func(input map[string]any) string {
			command, _ := input["command"].(string)
			return runBash(command)
		},
		"read_file": func(input map[string]any) string {
			path, _ := input["path"].(string)
			return runRead(path, asInt(input["limit"]))
		},
		"write_file": func(input map[string]any) string {
			path, _ := input["path"].(string)
			content, _ := input["content"].(string)
			return runWrite(path, content)
		},
		"edit_file": func(input map[string]any) string {
			path, _ := input["path"].(string)
			oldText, _ := input["old_text"].(string)
			newText, _ := input["new_text"].(string)
			return runEdit(path, oldText, newText)
		},
		"todo": func(input map[string]any) string {
			items, ok := input["items"].([]any)
			if !ok {
				return "Error: items must be an array"
			}
			return todo.Update(items)
		},
	}
)

func main() {
	_ = godotenv.Load()

	model = os.Getenv("MODEL_ID")
	system = fmt.Sprintf("You are a coding agent at %s.\nUse the todo tool to plan multi-step tasks. Mark in_progress before starting, completed when done.\nPrefer tools over prose.", workdir())

	client, err := llm.NewClient(llm.ConfigFromEnv())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	history := []llm.Message{}
	scanner := bufio.NewScanner(os.Stdin)
	for {
		fmt.Print("\033[36ms03 >> \033[0m")
		if !scanner.Scan() {
			break
		}
		query := strings.TrimSpace(scanner.Text())
		if query == "" || strings.EqualFold(query, "q") || strings.EqualFold(query, "exit") {
			break
		}
		history = append(history, llm.UserText(query))
		if err := agentLoop(client, &history); err != nil {
			fmt.Fprintln(os.Stderr, err)
			fmt.Println()
			continue
		}
		if len(history) > 0 && history[len(history)-1].Role == "assistant" {
			for _, block := range history[len(history)-1].ContentBlocks() {
				if block.Type == "text" && block.Text != "" {
					fmt.Println(block.Text)
				}
			}
		}
		fmt.Println()
	}
}

func agentLoop(client llm.Client, messages *[]llm.Message) error {
	roundsSinceTodo := 0
	for {
		response, err := client.CreateMessage(llm.Request{
			Model:     model,
			System:    system,
			Messages:  *messages,
			Tools:     tools,
			MaxTokens: 8000,
		})
		if err != nil {
			return err
		}
		*messages = append(*messages, llm.AssistantBlocks(response.Content))
		if response.StopReason != "tool_use" {
			return nil
		}

		results := make([]llm.ContentBlock, 0)
		usedTodo := false
		for _, block := range response.Content {
			if block.Type != "tool_use" {
				continue
			}
			handler := toolHandlers[block.Name]
			output := "Unknown tool: " + block.Name
			if handler != nil {
				output = handler(block.Input)
			}
			fmt.Printf("> %s:\n", block.Name)
			fmt.Println(truncate(output, 200))
			results = append(results, llm.ToolResult(block.ID, output))
			if block.Name == "todo" {
				usedTodo = true
			}
		}

		if usedTodo {
			roundsSinceTodo = 0
		} else {
			roundsSinceTodo++
		}
		if roundsSinceTodo >= 3 {
			results = append(results, llm.Text("<reminder>Update your todos.</reminder>"))
		}

		*messages = append(*messages, llm.UserBlocks(results))
	}
}

func asInt(value any) int {
	switch v := value.(type) {
	case int:
		return v
	case int32:
		return int(v)
	case int64:
		return int(v)
	case float64:
		return int(v)
	default:
		return 0
	}
}
