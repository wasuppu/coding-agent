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
	model, system, subagentSystem string
	childTools                    = []llm.Tool{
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
	}
	parentTools = append(append([]llm.Tool{}, childTools...), llm.Tool{
		Name:        "task",
		Description: "Spawn a subagent with fresh context. It shares the filesystem but not conversation history.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"prompt":      map[string]any{"type": "string"},
				"description": map[string]any{"type": "string", "description": "Short description of the task"},
			},
			"required": []string{"prompt"},
		},
	})
)

func main() {
	_ = godotenv.Load()

	model = os.Getenv("MODEL_ID")
	system = fmt.Sprintf("You are a coding agent at %s. Use the task tool to delegate exploration or subtasks.", workdir())
	subagentSystem = fmt.Sprintf("You are a coding subagent at %s. Complete the given task, then summarize your findings.", workdir())

	client, err := llm.NewClient(llm.ConfigFromEnv())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	history := []llm.Message{}
	scanner := bufio.NewScanner(os.Stdin)
	for {
		fmt.Print("\033[36ms04 >> \033[0m")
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
	for {
		response, err := client.CreateMessage(llm.Request{
			Model:     model,
			System:    system,
			Messages:  *messages,
			Tools:     parentTools,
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
		for _, block := range response.Content {
			if block.Type != "tool_use" {
				continue
			}

			var output string
			if block.Name == "task" {
				desc, _ := block.Input["description"].(string)
				if desc == "" {
					desc = "subtask"
				}
				prompt, _ := block.Input["prompt"].(string)
				fmt.Printf("> task (%s): %s\n", desc, truncate(prompt, 80))
				output = runSubagent(client, prompt)
			} else {
				output = runTool(block.Name, block.Input)
				fmt.Printf("> %s:\n", block.Name)
			}

			fmt.Println("  " + truncate(output, 200))
			results = append(results, llm.ToolResult(block.ID, output))
		}

		*messages = append(*messages, llm.UserBlocks(results))
	}
}

func runSubagent(client llm.Client, prompt string) string {
	subMessages := []llm.Message{llm.UserText(prompt)}
	var response llm.Response

	for range 30 {
		var err error
		response, err = client.CreateMessage(llm.Request{
			Model:     model,
			System:    subagentSystem,
			Messages:  subMessages,
			Tools:     childTools,
			MaxTokens: 8000,
		})
		if err != nil {
			return "Error: " + err.Error()
		}

		subMessages = append(subMessages, llm.AssistantBlocks(response.Content))
		if response.StopReason != "tool_use" {
			break
		}

		results := make([]llm.ContentBlock, 0)
		for _, block := range response.Content {
			if block.Type != "tool_use" {
				continue
			}
			output := runTool(block.Name, block.Input)
			results = append(results, llm.ToolResult(block.ID, truncate(output, 50000)))
		}
		subMessages = append(subMessages, llm.UserBlocks(results))
	}

	summary := finalText(response.Content)
	if summary == "" {
		return "(no summary)"
	}
	return summary
}

func finalText(blocks []llm.ContentBlock) string {
	var builder strings.Builder
	for _, block := range blocks {
		if block.Type == "text" && block.Text != "" {
			builder.WriteString(block.Text)
		}
	}
	return builder.String()
}
