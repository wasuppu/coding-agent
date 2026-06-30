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
	systemPrompt     = "You are a helpful AI assistant with access to tools.\nUse tools to help the user with file and time queries.\nBe concise. If a session has prior context, use it."
	contextSafeLimit = 180000
	maxToolOutput    = 50000
	cyan             = "\033[36m"
	green            = "\033[32m"
	yellow           = "\033[33m"
	red              = "\033[31m"
	dim              = "\033[2m"
	reset            = "\033[0m"
	bold             = "\033[1m"
	magenta          = "\033[35m"
)

var (
	modelID      string
	projectDir   string
	workspaceDir string
	tools        = []llm.Tool{
		{
			Name:        "read_file",
			Description: "Read the contents of a file under the workspace directory.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"file_path": map[string]any{
						"type":        "string",
						"description": "Path relative to workspace directory.",
					},
				},
				"required": []string{"file_path"},
			},
		},
		{
			Name:        "list_directory",
			Description: "List files and subdirectories in a directory under workspace.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"directory": map[string]any{
						"type":        "string",
						"description": "Path relative to workspace directory. Default is root.",
					},
				},
			},
		},
		{
			Name:        "get_current_time",
			Description: "Get the current date and time in UTC.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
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

func printWarn(text string) {
	fmt.Printf("%s%s%s\n", yellow, text, reset)
}

func printSession(text string) {
	fmt.Printf("%s%s%s\n", magenta, text, reset)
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

func serializeAssistantContent(blocks []llm.ContentBlock) []map[string]any {
	out := make([]map[string]any, 0)
	for _, block := range blocks {
		switch block.Type {
		case "text":
			out = append(out, map[string]any{
				"type": "text",
				"text": block.Text,
			})
		case "tool_use":
			out = append(out, map[string]any{
				"type":  "tool_use",
				"id":    block.ID,
				"name":  block.Name,
				"input": block.Input,
			})
		}
	}
	return out
}

func agentLoop(client llm.Client) {
	store := NewSessionStore("claw0")
	guard := NewContextGuard(contextSafeLimit)

	var messages []llm.Message
	sessions := store.ListSessions()
	if len(sessions) > 0 {
		sid := sessions[0].ID
		messages = store.LoadSession(sid)
		printSession(fmt.Sprintf("  Resumed session: %s (%d messages)", sid, len(messages)))
	} else {
		sid := store.CreateSession("initial")
		messages = []llm.Message{}
		printSession("  Created initial session: " + sid)
	}

	printInfo(strings.Repeat("=", 60))
	printInfo("  claw0  |  Section 03: Sessions & Context Guard")
	printInfo("  Model: " + modelID)
	printInfo("  Session: " + store.currentSessionID)
	printInfo("  Tools: read_file, list_directory, get_current_time")
	printInfo("  Type /help for commands, quit/exit to leave.")
	printInfo(strings.Repeat("=", 60))
	fmt.Println()

	scanner := bufio.NewScanner(os.Stdin)
	for {
		fmt.Print(coloredPrompt())
		if !scanner.Scan() {
			fmt.Printf("\n%sGoodbye.%s\n", dim, reset)
			break
		}
		userInput := strings.TrimSpace(scanner.Text())
		if userInput == "" {
			continue
		}
		if strings.EqualFold(userInput, "quit") || strings.EqualFold(userInput, "exit") {
			fmt.Printf("%sGoodbye.%s\n", dim, reset)
			break
		}

		if strings.HasPrefix(userInput, "/") {
			handled, newMessages := handleREPLCommand(client, userInput, store, guard, messages)
			if handled {
				messages = newMessages
				continue
			}
		}

		messages = append(messages, llm.UserText(userInput))
		store.SaveTurn("user", userInput)

		for {
			response, currentMessages, err := guard.GuardAPICall(client, modelID, systemPrompt, messages, tools)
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
			messages = currentMessages
			messages = append(messages, llm.AssistantBlocks(response.Content))
			store.SaveTurn("assistant", serializeAssistantContent(response.Content))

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
					store.SaveToolResult(block.ID, block.Name, block.Input, result)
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

	projectDir = mustGetwd()
	workspaceDir = filepath.Join(projectDir, "workspace")
	modelID = os.Getenv("MODEL_ID")
	if modelID == "" {
		modelID = "claude-sonnet-4-20250514"
	}

	if os.Getenv("ANTHROPIC_API_KEY") == "" {
		fmt.Printf("%sError: ANTHROPIC_API_KEY not set.%s\n", yellow, reset)
		fmt.Printf("%sCopy .env.example to .env and fill in your key.%s\n", dim, reset)
		os.Exit(1)
	}

	client, err := llm.NewClient(llm.ConfigFromEnv())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	agentLoop(client)
}
