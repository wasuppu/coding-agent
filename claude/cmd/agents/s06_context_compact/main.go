package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"claude/llm"

	"github.com/joho/godotenv"
)

const (
	threshold  = 50000
	keepRecent = 3
)

var (
	model          string
	transcriptDir  string
	system         string
	preserveResult = map[string]bool{"read_file": true}
	tools          = []llm.Tool{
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
			Name:        "compact",
			Description: "Trigger manual conversation compression.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"focus": map[string]any{
						"type":        "string",
						"description": "What to preserve in the summary",
					},
				},
			},
		},
	}
)

func main() {
	_ = godotenv.Load()

	model = os.Getenv("MODEL_ID")
	transcriptDir = filepath.Join(workdir(), ".transcripts")
	system = fmt.Sprintf("You are a coding agent at %s. Use tools to solve tasks.", workdir())

	client, err := llm.NewClient(llm.ConfigFromEnv())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	history := []llm.Message{}
	scanner := bufio.NewScanner(os.Stdin)
	for {
		fmt.Print("\033[36ms06 >> \033[0m")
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
		microCompact(*messages)
		if estimateTokens(*messages) > threshold {
			fmt.Println("[auto_compact triggered]")
			compacted, err := autoCompact(client, *messages)
			if err != nil {
				return err
			}
			*messages = compacted
		}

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
		manualCompact := false
		for _, block := range response.Content {
			if block.Type != "tool_use" {
				continue
			}

			var output string
			if block.Name == "compact" {
				manualCompact = true
				output = "Compressing..."
			} else {
				output = runTool(block.Name, block.Input)
			}

			fmt.Printf("> %s:\n", block.Name)
			fmt.Println(truncate(output, 200))
			results = append(results, llm.ToolResult(block.ID, output))
		}

		*messages = append(*messages, llm.UserBlocks(results))
		if manualCompact {
			fmt.Println("[manual compact]")
			compacted, err := autoCompact(client, *messages)
			if err != nil {
				return err
			}
			*messages = compacted
			return nil
		}
	}
}

func estimateTokens(messages []llm.Message) int {
	return len(fmt.Sprint(messages)) / 4
}

func microCompact(messages []llm.Message) {
	type toolResultRef struct {
		msgIndex  int
		partIndex int
	}

	toolResults := make([]toolResultRef, 0)
	for msgIndex, msg := range messages {
		if msg.Role != "user" {
			continue
		}
		blocks, ok := msg.Content.([]llm.ContentBlock)
		if !ok {
			continue
		}
		for partIndex, block := range blocks {
			if block.Type == "tool_result" {
				toolResults = append(toolResults, toolResultRef{msgIndex: msgIndex, partIndex: partIndex})
			}
		}
	}
	if len(toolResults) <= keepRecent {
		return
	}

	toolNameByID := map[string]string{}
	for _, msg := range messages {
		if msg.Role != "assistant" {
			continue
		}
		for _, block := range msg.ContentBlocks() {
			if block.Type == "tool_use" {
				toolNameByID[block.ID] = block.Name
			}
		}
	}

	for _, ref := range toolResults[:len(toolResults)-keepRecent] {
		blocks, ok := messages[ref.msgIndex].Content.([]llm.ContentBlock)
		if !ok {
			continue
		}
		block := &blocks[ref.partIndex]
		if len(block.Content) <= 100 {
			continue
		}
		toolName := toolNameByID[block.ToolUseID]
		if toolName == "" {
			toolName = "unknown"
		}
		if preserveResult[toolName] {
			continue
		}
		block.Content = fmt.Sprintf("[Previous: used %s]", toolName)
		messages[ref.msgIndex].Content = blocks
	}
}

func autoCompact(client llm.Client, messages []llm.Message) ([]llm.Message, error) {
	if err := os.MkdirAll(transcriptDir, 0o755); err != nil {
		return nil, err
	}
	transcriptPath := filepath.Join(transcriptDir, fmt.Sprintf("transcript_%d.jsonl", time.Now().Unix()))
	file, err := os.Create(transcriptPath)
	if err != nil {
		return nil, err
	}
	for _, msg := range messages {
		data, err := json.Marshal(msg)
		if err != nil {
			data = []byte(fmt.Sprintf("%q", fmt.Sprint(msg)))
		}
		if _, err := file.Write(append(data, '\n')); err != nil {
			_ = file.Close()
			return nil, err
		}
	}
	_ = file.Close()
	fmt.Printf("[transcript saved: %s]\n", transcriptPath)

	conversationText := mustJSON(messages)
	if len(conversationText) > 80000 {
		conversationText = conversationText[len(conversationText)-80000:]
	}
	response, err := client.CreateMessage(llm.Request{
		Model: model,
		Messages: []llm.Message{llm.UserText(
			"Summarize this conversation for continuity. Include: " +
				"1) What was accomplished, 2) Current state, 3) Key decisions made. " +
				"Be concise but preserve critical details.\n\n" + conversationText,
		)},
		MaxTokens: 2000,
	})
	if err != nil {
		return nil, err
	}
	summary := finalText(response.Content)
	if summary == "" {
		summary = "No summary generated."
	}
	return []llm.Message{
		llm.UserText(fmt.Sprintf("[Conversation compressed. Transcript: %s]\n\n%s", transcriptPath, summary)),
	}, nil
}

func mustJSON(messages []llm.Message) string {
	data, err := json.Marshal(messages)
	if err != nil {
		return fmt.Sprint(messages)
	}
	return string(data)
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
