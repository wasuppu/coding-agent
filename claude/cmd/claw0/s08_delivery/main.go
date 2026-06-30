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
	cyan    = "\033[36m"
	green   = "\033[32m"
	yellow  = "\033[33m"
	dim     = "\033[2m"
	reset   = "\033[0m"
	bold    = "\033[1m"
	magenta = "\033[35m"
	red     = "\033[31m"
	blue    = "\033[34m"
)

var (
	modelID      string
	projectDir   string
	workspaceDir string
	queueDir     string
	systemPrompt = "You are Luna, a warm and curious AI companion. " +
		"Keep replies concise and helpful. " +
		"Use memory_write to save important facts. " +
		"Use memory_search to recall past context."
	tools = memoryTools()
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

func printDelivery(text string) {
	fmt.Printf("  %s[delivery]%s %s\n", blue, reset, text)
}

func printWarn(text string) {
	fmt.Printf("  %s[warn]%s %s\n", yellow, reset, text)
}

func printError(text string) {
	fmt.Printf("  %s[error]%s %s\n", red, reset, text)
}

func joinText(blocks []llm.ContentBlock) string {
	var b strings.Builder
	for _, block := range blocks {
		if block.Type == "text" {
			b.WriteString(block.Text)
		}
	}
	return strings.TrimSpace(b.String())
}

func handleREPLCommand(cmd string, queue *DeliveryQueue, runner *DeliveryRunner, heartbeat *HeartbeatRunner, mockChannel *MockDeliveryChannel) bool {
	switch strings.TrimSpace(cmd) {
	case "/queue":
		pending := queue.LoadPending()
		if len(pending) == 0 {
			printInfo("  Queue is empty.")
			return true
		}
		printInfo(fmt.Sprintf("  Pending deliveries (%d):", len(pending)))
		now := nowUnix()
		for _, entry := range pending {
			wait := ""
			if entry.NextRetryAt > now {
				wait = fmt.Sprintf(", wait %.0fs", entry.NextRetryAt-now)
			}
			preview := strings.ReplaceAll(truncate(entry.Text, 40), "\n", " ")
			printInfo(fmt.Sprintf("    %s... retry=%d%s \"%s\"", truncate(entry.ID, 8), entry.RetryCount, wait, preview))
		}
		return true
	case "/failed":
		failed := queue.LoadFailed()
		if len(failed) == 0 {
			printInfo("  No failed deliveries.")
			return true
		}
		printInfo(fmt.Sprintf("  Failed deliveries (%d):", len(failed)))
		for _, entry := range failed {
			preview := strings.ReplaceAll(truncate(entry.Text, 40), "\n", " ")
			errText := entry.LastError
			if errText == "" {
				errText = "unknown"
			}
			printInfo(fmt.Sprintf("    %s... retries=%d error=\"%s\" \"%s\"", truncate(entry.ID, 8), entry.RetryCount, truncate(errText, 30), preview))
		}
		return true
	case "/retry":
		count := queue.RetryFailed()
		printInfo(fmt.Sprintf("  Moved %d entries back to queue.", count))
		return true
	case "/simulate-failure":
		if mockChannel.failRate > 0 {
			mockChannel.SetFailRate(0)
			printInfo("  console fail rate -> 0% (reliable)")
		} else {
			mockChannel.SetFailRate(0.5)
			printInfo("  console fail rate -> 50% (unreliable)")
		}
		return true
	case "/heartbeat":
		status := heartbeat.GetStatus()
		printInfo(fmt.Sprintf("  Heartbeat: enabled=%t, interval=%.0fs, runs=%d, last=%s", status.Enabled, status.Interval, status.RunCount, status.LastRun))
		return true
	case "/trigger":
		heartbeat.Trigger()
		return true
	case "/stats":
		stats := runner.GetStats()
		printInfo(fmt.Sprintf("  Delivery stats: pending=%d, failed=%d, attempted=%d, succeeded=%d, errors=%d",
			stats.Pending, stats.Failed, stats.TotalAttempted, stats.TotalSucceeded, stats.TotalFailed))
		return true
	default:
		return false
	}
}

func agentLoop(client llm.Client) {
	soul := NewSoulSystem()
	memory := NewMemoryStore()
	system := soul.GetSystemPrompt()

	mockChannel := NewMockDeliveryChannel("console", 0)
	defaultChannel := "console"
	defaultTo := "user"

	queue := NewDeliveryQueue(queueDir)
	runner := NewDeliveryRunner(queue, func(channel, to, text string) error {
		return mockChannel.Send(to, text)
	})
	runner.Start()
	defer runner.Stop()

	heartbeat := NewHeartbeatRunner(queue, defaultChannel, defaultTo, 120)
	heartbeat.Start()
	defer heartbeat.Stop()

	messages := []llm.Message{}

	printInfo(strings.Repeat("=", 60))
	printInfo("  claw0  |  Section 08: Delivery")
	printInfo("  Model: " + modelID)
	printInfo("  Queue: " + queueDir)
	printInfo("  Commands:")
	printInfo("    /queue             - show pending deliveries")
	printInfo("    /failed            - show failed deliveries")
	printInfo("    /retry             - retry all failed")
	printInfo("    /simulate-failure  - toggle 50% failure rate")
	printInfo("    /heartbeat         - heartbeat status")
	printInfo("    /trigger           - manually trigger heartbeat")
	printInfo("    /stats             - delivery statistics")
	printInfo("  Type 'quit' or 'exit' to leave.")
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
			if handleREPLCommand(userInput, queue, runner, heartbeat, mockChannel) {
				continue
			}
			printInfo("  Unknown command: " + userInput)
			continue
		}

		messages = append(messages, llm.UserText(userInput))
		for {
			response, err := client.CreateMessage(llm.Request{
				Model:     modelID,
				MaxTokens: 4096,
				System:    system,
				Tools:     tools,
				Messages:  messages,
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
					for _, chunk := range ChunkMessage(assistantText, defaultChannel) {
						queue.Enqueue(defaultChannel, defaultTo, chunk)
					}
				}
				break
			}
			if response.StopReason == "tool_use" {
				results := make([]llm.ContentBlock, 0)
				for _, block := range response.Content {
					if block.Type != "tool_use" {
						continue
					}
					printInfo("  [tool: " + block.Name + "]")
					results = append(results, llm.ToolResult(block.ID, processToolCall(block.Name, block.Input, memory)))
				}
				messages = append(messages, llm.UserBlocks(results))
				continue
			}

			printInfo("[stop_reason=" + response.StopReason + "]")
			assistantText := joinText(response.Content)
			if assistantText != "" {
				printAssistant(assistantText)
				for _, chunk := range ChunkMessage(assistantText, defaultChannel) {
					queue.Enqueue(defaultChannel, defaultTo, chunk)
				}
			}
			break
		}
	}

	printInfo("Delivery runner stopped. Queue state preserved on disk.")
}

func main() {
	projectDir, _ = os.Getwd()
	_ = godotenv.Load(filepath.Join(projectDir, ".env"))

	modelID = os.Getenv("MODEL_ID")
	if modelID == "" {
		modelID = "claude-sonnet-4-20250514"
	}
	workspaceDir = filepath.Join(projectDir, "workspace")
	queueDir = filepath.Join(workspaceDir, "delivery-queue")

	if err := os.MkdirAll(queueDir, 0o755); err != nil {
		fmt.Printf("%sError: cannot create queue dir: %v%s\n", yellow, err, reset)
		os.Exit(1)
	}

	client, err := llm.NewClient(llm.ConfigFromEnv())
	if err != nil {
		fmt.Printf("%sError: %v%s\n", yellow, err, reset)
		os.Exit(1)
	}
	agentLoop(client)
}
