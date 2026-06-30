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
	tools         = []llm.Tool{{
		Name:        "bash",
		Description: "Run a shell command.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"command": map[string]any{"type": "string"},
			},
			"required": []string{"command"},
		},
	}}
)

func main() {
	godotenv.Load()

	model = os.Getenv("MODEL_ID")
	system = fmt.Sprintf("You are a coding agent at %s. Use bash to solve tasks. Act, don't explain.", workdir())

	client, err := llm.NewClient(llm.ConfigFromEnv())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	history := []llm.Message{}
	scanner := bufio.NewScanner(os.Stdin)
	for {
		fmt.Print("\033[36ms01 >> \033[0m")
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
		for _, block := range response.Content {
			if block.Type != "tool_use" || block.Name != "bash" {
				continue
			}
			command, _ := block.Input["command"].(string)
			fmt.Printf("\033[33m$ %s\033[0m\n", command)
			output := runBash(command)
			fmt.Println(truncate(output, 200))
			results = append(results, llm.ToolResult(block.ID, output))
		}
		*messages = append(*messages, llm.UserBlocks(results))
	}
}
