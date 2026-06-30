package main

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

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
	cronDir      string
	memoryStore  *MemoryStore
	tools        = memoryTools()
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

func printHeartbeat(text string) {
	fmt.Printf("%s%s[heartbeat]%s %s\n", blue, bold, reset, text)
}

func printCron(text string) {
	fmt.Printf("%s%s[cron]%s %s\n", magenta, bold, reset, text)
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

func printREPLHelp() {
	printInfo("REPL commands:")
	printInfo("  /heartbeat         -- heartbeat status")
	printInfo("  /trigger           -- force heartbeat now")
	printInfo("  /cron              -- list cron jobs")
	printInfo("  /cron-trigger <id> -- trigger a cron job")
	printInfo("  /lanes             -- lane lock status")
	printInfo("  /help              -- this help")
	printInfo("  quit / exit        -- exit")
}

func handleREPLCommand(input string, laneLock *sync.Mutex, heartbeat *HeartbeatRunner, cronSvc *CronService) bool {
	parts := strings.SplitN(strings.TrimSpace(input), " ", 2)
	cmd := strings.ToLower(parts[0])
	arg := ""
	if len(parts) == 2 {
		arg = strings.TrimSpace(parts[1])
	}

	switch cmd {
	case "/help":
		printREPLHelp()
	case "/heartbeat":
		for _, line := range heartbeat.StatusLines() {
			printInfo("  " + line)
		}
	case "/trigger":
		printInfo("  " + heartbeat.Trigger())
		for _, msg := range heartbeat.DrainOutput() {
			printHeartbeat(msg)
		}
	case "/cron":
		jobs := cronSvc.ListJobs()
		if len(jobs) == 0 {
			printInfo("No cron jobs.")
			return true
		}
		for _, job := range jobs {
			tag := green + "ON" + reset
			if !job.Enabled {
				tag = red + "OFF" + reset
			}
			errText := ""
			if job.Errors > 0 {
				errText = fmt.Sprintf(" %serr:%d%s", yellow, job.Errors, reset)
			}
			nextText := ""
			if job.NextIn != "" {
				nextText = " in " + job.NextIn
			}
			fmt.Printf("  [%s] %s - %s%s%s\n", tag, job.ID, job.Name, errText, nextText)
		}
	case "/cron-trigger":
		if arg == "" {
			fmt.Printf("%sUsage: /cron-trigger <job_id>%s\n", yellow, reset)
			return true
		}
		printInfo("  " + cronSvc.TriggerJob(arg))
		for _, msg := range cronSvc.DrainOutput() {
			printCron(msg)
		}
	case "/lanes":
		locked := !laneLock.TryLock()
		if !locked {
			laneLock.Unlock()
		}
		printInfo(fmt.Sprintf("  main_locked: %t  heartbeat_running: %t", locked, heartbeat.running))
	default:
		return false
	}
	return true
}

func runAgentSingleTurn(client llm.Client, prompt, systemPrompt string) string {
	if strings.TrimSpace(systemPrompt) == "" {
		systemPrompt = "You are a helpful assistant performing a background check."
	}
	response, err := client.CreateMessage(llm.Request{
		Model:     modelID,
		MaxTokens: 2048,
		System:    systemPrompt,
		Messages:  []llm.Message{llm.UserText(prompt)},
	})
	if err != nil {
		return fmt.Sprintf("[agent error: %v]", err)
	}
	return joinText(response.Content)
}

func agentLoop(client llm.Client) {
	laneLock := &sync.Mutex{}
	soul := NewSoulSystem(workspaceDir)
	memoryStore = NewMemoryStore(workspaceDir)

	heartbeat := NewHeartbeatRunner(
		workspaceDir,
		laneLock,
		func(prompt, systemPrompt string) string { return runAgentSingleTurn(client, prompt, systemPrompt) },
		HeartbeatConfig{
			Interval:    envFloat("HEARTBEAT_INTERVAL", 1800),
			ActiveStart: envInt("HEARTBEAT_ACTIVE_START", 9),
			ActiveEnd:   envInt("HEARTBEAT_ACTIVE_END", 22),
			MaxQueue:    10,
		},
	)
	cronSvc := NewCronService(
		filepath.Join(workspaceDir, "CRON.json"),
		func(prompt, systemPrompt string) string { return runAgentSingleTurn(client, prompt, systemPrompt) },
	)
	heartbeat.Start()
	defer heartbeat.Stop()

	cronStop := make(chan struct{})
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				cronSvc.Tick()
			case <-cronStop:
				return
			}
		}
	}()
	defer close(cronStop)

	messages := []llm.Message{}
	memText := memoryStore.LoadEvergreen()
	extra := ""
	if memText != "" {
		extra = "## Long-term Memory\n\n" + memText
	}
	systemPrompt := soul.BuildSystemPrompt(extra)

	hbStatus := heartbeat.Status()
	printInfo(strings.Repeat("=", 60))
	printInfo("  claw0  |  Section 07: Heartbeat & Cron")
	printInfo("  Model: " + modelID)
	if hbStatus.Enabled {
		printInfo(fmt.Sprintf("  Heartbeat: on (%.0fs)", heartbeat.interval.Seconds()))
	} else {
		printInfo(fmt.Sprintf("  Heartbeat: off (%.0fs)", heartbeat.interval.Seconds()))
	}
	printInfo(fmt.Sprintf("  Cron jobs: %d", len(cronSvc.jobs)))
	printInfo("  /help for commands. quit to exit.")
	printInfo(strings.Repeat("=", 60))
	fmt.Println()

	scanner := bufio.NewScanner(os.Stdin)
	for {
		for _, msg := range heartbeat.DrainOutput() {
			printHeartbeat(msg)
		}
		for _, msg := range cronSvc.DrainOutput() {
			printCron(msg)
		}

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
			if handleREPLCommand(userInput, laneLock, heartbeat, cronSvc) {
				continue
			}
			fmt.Printf("%sUnknown: %s. /help for commands.%s\n", yellow, strings.Fields(userInput)[0], reset)
			continue
		}

		laneLock.Lock()
		messages = append(messages, llm.UserText(userInput))
		for {
			response, err := client.CreateMessage(llm.Request{
				Model:     modelID,
				MaxTokens: 8096,
				System:    systemPrompt,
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
				text := joinText(response.Content)
				if text != "" {
					printAssistant(text)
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
					results = append(results, llm.ToolResult(block.ID, processToolCall(block.Name, block.Input)))
				}
				messages = append(messages, llm.UserBlocks(results))
				continue
			}

			printInfo("[stop_reason=" + response.StopReason + "]")
			text := joinText(response.Content)
			if text != "" {
				printAssistant(text)
			}
			break
		}
		laneLock.Unlock()
	}
}

func main() {
	projectDir, _ = os.Getwd()
	_ = godotenv.Load(filepath.Join(projectDir, ".env"))

	modelID = os.Getenv("MODEL_ID")
	if modelID == "" {
		modelID = "claude-sonnet-4-20250514"
	}
	workspaceDir = filepath.Join(projectDir, "workspace")
	cronDir = filepath.Join(workspaceDir, "cron")

	if err := os.MkdirAll(workspaceDir, 0o755); err != nil {
		fmt.Printf("%sError: cannot create workspace: %v%s\n", yellow, err, reset)
		os.Exit(1)
	}

	client, err := llm.NewClient(llm.ConfigFromEnv())
	if err != nil {
		fmt.Printf("%sError: %v%s\n", yellow, err, reset)
		os.Exit(1)
	}
	agentLoop(client)
}
