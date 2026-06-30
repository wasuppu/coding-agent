package main

import (
	"bufio"
	"fmt"
	"os"
	"strings"

	"claude/llm"

	"github.com/joho/godotenv"
)

var model string

const (
	systemPrompt = "You are a helpful AI assistant. Answer questions directly."
	cyan         = "\033[36m"
	green        = "\033[32m"
	yellow       = "\033[33m"
	dim          = "\033[2m"
	reset        = "\033[0m"
	bold         = "\033[1m"
)

func coloredPrompt() string {
	return cyan + bold + "You > " + reset
}

func printAssistant(text string) {
	fmt.Printf("\n%s%sAssistant:%s %s\n\n", green, bold, reset, text)
}

func printInfo(text string) {
	fmt.Printf("%s%s%s\n", dim, text, reset)
}

func agentLoop(client llm.Client) {
	messages := []llm.Message{}
	scanner := bufio.NewScanner(os.Stdin)

	printInfo(strings.Repeat("=", 60))
	printInfo("  claw0  |  Section 01: Agent 循环")
	printInfo("  Model: " + model)
	printInfo("  输入 'quit' 或 'exit' 退出. Ctrl+C 同样有效.")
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

		response, err := client.CreateMessage(llm.Request{
			Model:     model,
			System:    systemPrompt,
			Messages:  messages,
			MaxTokens: 8096,
		})
		if err != nil {
			fmt.Printf("\n%sAPI Error: %v%s\n\n", yellow, err, reset)
			messages = messages[:len(messages)-1]
			continue
		}

		if response.StopReason == "end_turn" {
			assistantText := joinText(response.Content)
			printAssistant(assistantText)
			messages = append(messages, llm.AssistantBlocks(response.Content))
			continue
		}

		if response.StopReason == "tool_use" {
			printInfo("[stop_reason=tool_use] 本节没有可用工具.")
			printInfo("参见 s02_tool_use.py 了解工具支持.")
			messages = append(messages, llm.AssistantBlocks(response.Content))
			continue
		}

		printInfo("[stop_reason=" + response.StopReason + "]")
		assistantText := joinText(response.Content)
		if assistantText != "" {
			printAssistant(assistantText)
		}
		messages = append(messages, llm.AssistantBlocks(response.Content))
	}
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

func main() {
	_ = godotenv.Load()

	model = os.Getenv("MODEL_ID")
	client, err := llm.NewClient(llm.ConfigFromEnv())

	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	agentLoop(client)
}
