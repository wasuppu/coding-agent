package main

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"claude/llm"

	"github.com/joho/godotenv"
)

const (
	systemPrompt  = "You are a helpful AI assistant with access to tools.\nUse the tools to help the user with file operations and shell commands.\nAlways read a file before editing it.\nWhen using edit_file, the old_string must match EXACTLY (including whitespace)."
	maxToolOutput = 50000
	cyan          = "\033[36m"
	green         = "\033[32m"
	yellow        = "\033[33m"
	red           = "\033[31m"
	dim           = "\033[2m"
	reset         = "\033[0m"
	bold          = "\033[1m"
)

var (
	modelID      string
	workDir      string
	toolHandlers map[string]func(map[string]any) string
	tools        = []llm.Tool{
		{
			Name:        "bash",
			Description: "Run a shell command and return its output. Use for system commands, git, package managers, etc.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"command": map[string]any{
						"type":        "string",
						"description": "The shell command to execute.",
					},
					"timeout": map[string]any{
						"type":        "integer",
						"description": "Timeout in seconds. Default 30.",
					},
				},
				"required": []string{"command"},
			},
		},
		{
			Name:        "read_file",
			Description: "Read the contents of a file.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"file_path": map[string]any{
						"type":        "string",
						"description": "Path to the file (relative to working directory).",
					},
				},
				"required": []string{"file_path"},
			},
		},
		{
			Name: "write_file",
			Description: "Write content to a file. Creates parent directories if needed. " +
				"Overwrites existing content.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"file_path": map[string]any{
						"type":        "string",
						"description": "Path to the file (relative to working directory).",
					},
					"content": map[string]any{
						"type":        "string",
						"description": "The content to write.",
					},
				},
				"required": []string{"file_path", "content"},
			},
		},
		{
			Name: "edit_file",
			Description: "Replace an exact string in a file with a new string. " +
				"The old_string must appear exactly once in the file. " +
				"Always read the file first to get the exact text to replace.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"file_path": map[string]any{
						"type":        "string",
						"description": "Path to the file (relative to working directory).",
					},
					"old_string": map[string]any{
						"type":        "string",
						"description": "The exact text to find and replace. Must be unique.",
					},
					"new_string": map[string]any{
						"type":        "string",
						"description": "The replacement text.",
					},
				},
				"required": []string{"file_path", "old_string", "new_string"},
			},
		},
	}
)

func coloredPrompt() string {
	return cyan + bold + "You > " + reset
}

func printAssistant(text string) {
	fmt.Printf("\n%s%sAssistant:%s %s\n\n", green, bold, reset, text)
}

func printTool(name, detail string) {
	fmt.Printf("  %s[tool: %s] %s%s\n", dim, name, detail, reset)
}

func printInfo(text string) {
	fmt.Printf("%s%s%s\n", dim, text, reset)
}

func joinText(blocks []llm.ContentBlock) string {
	var b strings.Builder
	for _, block := range blocks {
		if block.Type == "text" {
			b.WriteString(block.Text)
		}
	}
	return b.String()
}

func agentLoop(client llm.Client) {
	messages := []llm.Message{}
	scanner := bufio.NewScanner(os.Stdin)

	printInfo(strings.Repeat("=", 60))
	printInfo("  claw0  |  Section 02: 工具使用")
	printInfo("  Model: " + modelID)
	printInfo("  Workdir: " + workDir)
	printInfo("  Tools: bash, edit_file, read_file, write_file")
	printInfo("  输入 'quit' 或 'exit' 退出, Ctrl+C 同样有效.")
	printInfo(strings.Repeat("=", 60))
	fmt.Println()

	for {
		fmt.Print(coloredPrompt())
		if !scanner.Scan() {
			fmt.Printf("\n%s再见.%s\n", dim, reset)
			break
		}

		userInput := strings.TrimSpace(scanner.Text())
		if userInput == "" {
			continue
		}
		if strings.EqualFold(userInput, "quit") || strings.EqualFold(userInput, "exit") {
			fmt.Printf("%s再见.%s\n", dim, reset)
			break
		}

		messages = append(messages, llm.UserText(userInput))

		for {
			response, err := client.CreateMessage(llm.Request{
				Model:     modelID,
				System:    systemPrompt,
				Messages:  messages,
				Tools:     tools,
				MaxTokens: 8096,
			})
			if err != nil {
				fmt.Printf("\n%sAPI Error: %v%s\n\n", yellow, err, reset)
				for len(messages) > 0 && messages[len(messages)-1].Role != "user" {
					messages = messages[:len(messages)-1]
				}
				if len(messages) > 0 {
					messages = messages[:len(messages)-1]
				}
				break
			}

			messages = append(messages, llm.AssistantBlocks(response.Content))

			if response.StopReason == "end_turn" {
				assistantText := joinText(response.Content)
				if assistantText != "" {
					printAssistant(assistantText)
				}
				break
			}

			if response.StopReason == "tool_use" {
				toolResults := make([]llm.ContentBlock, 0)
				for _, block := range response.Content {
					if block.Type != "tool_use" {
						continue
					}
					result := processToolCall(block.Name, block.Input)
					toolResults = append(toolResults, llm.ToolResult(block.ID, result))
				}
				messages = append(messages, llm.UserBlocks(toolResults))
				continue
			}

			printInfo("[stop_reason=" + response.StopReason + "]")
			assistantText := joinText(response.Content)
			if assistantText != "" {
				printAssistant(assistantText)
			}
			break
		}
	}
}

func main() {
	_ = godotenv.Load()

	modelID = os.Getenv("MODEL_ID")
	if modelID == "" {
		modelID = "claude-sonnet-4-20250514"
	}
	workDir, _ = os.Getwd()
	workDir = filepath.Clean(workDir)

	if os.Getenv("ANTHROPIC_API_KEY") == "" {
		fmt.Printf("%sError: ANTHROPIC_API_KEY 未设置.%s\n", yellow, reset)
		fmt.Printf("%s将 .env.example 复制为 .env 并填入你的 key.%s\n", dim, reset)
		os.Exit(1)
	}

	toolHandlers = map[string]func(map[string]any) string{
		"bash": func(input map[string]any) string {
			command, _ := input["command"].(string)
			return toolBash(command, asInt(input["timeout"]))
		},
		"read_file": func(input map[string]any) string {
			filePath, _ := input["file_path"].(string)
			return toolReadFile(filePath)
		},
		"write_file": func(input map[string]any) string {
			filePath, _ := input["file_path"].(string)
			content, _ := input["content"].(string)
			return toolWriteFile(filePath, content)
		},
		"edit_file": func(input map[string]any) string {
			filePath, _ := input["file_path"].(string)
			oldString, _ := input["old_string"].(string)
			newString, _ := input["new_string"].(string)
			return toolEditFile(filePath, oldString, newString)
		},
	}

	client, err := llm.NewClient(llm.ConfigFromEnv())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	agentLoop(client)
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
