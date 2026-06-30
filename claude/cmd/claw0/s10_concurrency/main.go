package main

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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

const (
	laneMain      = "main"
	laneCron      = "cron"
	laneHeartbeat = "heartbeat"
)

var (
	modelID      string
	projectDir   string
	workspaceDir string
	client       llm.Client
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

func printLane(laneName, text string) {
	color := yellow
	switch laneName {
	case laneMain:
		color = cyan
	case laneCron:
		color = magenta
	case laneHeartbeat:
		color = blue
	}
	fmt.Printf("%s%s[%s]%s %s\n", color, bold, laneName, reset, text)
}

func printREPLHelp() {
	printInfo("REPL commands:")
	printInfo("  /lanes                    -- show all lanes with stats")
	printInfo("  /queue                    -- show pending items per lane")
	printInfo("  /enqueue <lane> <message> -- manually enqueue work into a named lane")
	printInfo("  /concurrency <lane> <N>   -- change max_concurrency for a lane")
	printInfo("  /generation               -- show generation counters")
	printInfo("  /reset                    -- simulate restart (reset_all)")
	printInfo("  /heartbeat                -- heartbeat status")
	printInfo("  /trigger                  -- force heartbeat now")
	printInfo("  /cron                     -- list cron jobs")
	printInfo("  /help                     -- this help")
	printInfo("  quit / exit               -- exit")
}

func runAgentSingleTurn(prompt, systemPrompt string) string {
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

func joinText(blocks []llm.ContentBlock) string {
	var b strings.Builder
	for _, block := range blocks {
		if block.Type == "text" {
			b.WriteString(block.Text)
		}
	}
	return strings.TrimSpace(b.String())
}

func handleREPLCommand(input string, cmdQueue *CommandQueue, heartbeat *HeartbeatRunner, cronSvc *CronService) bool {
	parts := strings.SplitN(strings.TrimSpace(input), " ", 3)
	cmd := strings.ToLower(parts[0])

	switch cmd {
	case "/help":
		printREPLHelp()
	case "/lanes":
		allStats := cmdQueue.Stats()
		if len(allStats) == 0 {
			printInfo("  No lanes.")
			return true
		}
		for name, st := range allStats {
			activeBar := strings.Repeat("*", st.Active) + strings.Repeat(".", max(0, st.MaxConcurrency-st.Active))
			printInfo(fmt.Sprintf("  %-12s  active=[%s]  queued=%d  max=%d  gen=%d", name, activeBar, st.QueueDepth, st.MaxConcurrency, st.Generation))
		}
	case "/queue":
		allStats := cmdQueue.Stats()
		total := 0
		for _, st := range allStats {
			total += st.QueueDepth
		}
		if total == 0 {
			printInfo("  All lanes empty.")
			return true
		}
		for name, st := range allStats {
			if st.QueueDepth > 0 || st.Active > 0 {
				printInfo(fmt.Sprintf("  %s: %d queued, %d active", name, st.QueueDepth, st.Active))
			}
		}
	case "/enqueue":
		if len(parts) < 3 {
			fmt.Printf("%sUsage: /enqueue <lane> <message>%s\n", yellow, reset)
			return true
		}
		laneName := parts[1]
		message := parts[2]
		printInfo(fmt.Sprintf("  Enqueueing into '%s': %s...", laneName, truncate(message, 60)))
		future := cmdQueue.Enqueue(laneName, func() (string, error) {
			return runAgentSingleTurn(message, ""), nil
		})
		go func() {
			result, err := future.Result(0)
			if err != nil {
				printLane(laneName, "error: "+err.Error())
				return
			}
			printLane(laneName, "result: "+truncate(result, 200))
		}()
	case "/concurrency":
		if len(parts) < 3 {
			fmt.Printf("%sUsage: /concurrency <lane> <N>%s\n", yellow, reset)
			return true
		}
		laneName := parts[1]
		var newMax int
		if _, err := fmt.Sscanf(parts[2], "%d", &newMax); err != nil || newMax < 1 {
			fmt.Printf("%sN must be an integer.%s\n", yellow, reset)
			return true
		}
		lane := cmdQueue.GetOrCreateLane(laneName, 1)
		oldMax := lane.SetMaxConcurrency(newMax)
		printInfo(fmt.Sprintf("  %s: max_concurrency %d -> %d", laneName, oldMax, newMax))
	case "/generation":
		for name, st := range cmdQueue.Stats() {
			printInfo(fmt.Sprintf("  %s: generation=%d", name, st.Generation))
		}
	case "/reset":
		result := cmdQueue.ResetAll()
		printInfo("  Generation incremented on all lanes:")
		for name, gen := range result {
			printInfo(fmt.Sprintf("    %s: generation -> %d", name, gen))
		}
		printInfo("  Stale tasks from the old generation will be ignored.")
	case "/heartbeat":
		for _, line := range heartbeat.StatusLines() {
			printInfo("  " + line)
		}
	case "/trigger":
		heartbeat.HeartbeatTick()
		printInfo("  Heartbeat tick triggered.")
		time.Sleep(500 * time.Millisecond)
		for _, msg := range heartbeat.DrainOutput() {
			printLane(laneHeartbeat, msg)
		}
	case "/cron":
		jobs := cronSvc.ListJobs()
		if len(jobs) == 0 {
			printInfo("  No cron jobs.")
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
	default:
		return false
	}
	return true
}

func agentLoop() {
	cmdQueue := NewCommandQueue()
	cmdQueue.GetOrCreateLane(laneMain, 1)
	cmdQueue.GetOrCreateLane(laneCron, 1)
	cmdQueue.GetOrCreateLane(laneHeartbeat, 1)

	soul := NewSoulSystem(workspaceDir)
	memory := NewMemoryStore(workspaceDir)

	heartbeat := NewHeartbeatRunner(
		workspaceDir,
		cmdQueue,
		func(prompt, systemPrompt string) string { return runAgentSingleTurn(prompt, systemPrompt) },
		HeartbeatConfig{
			Interval:    envFloat("HEARTBEAT_INTERVAL", 1800),
			ActiveStart: envInt("HEARTBEAT_ACTIVE_START", 9),
			ActiveEnd:   envInt("HEARTBEAT_ACTIVE_END", 22),
		},
	)
	cronSvc := NewCronService(filepath.Join(workspaceDir, "CRON.json"), cmdQueue, func(prompt, systemPrompt string) string {
		return runAgentSingleTurn(prompt, systemPrompt)
	})
	heartbeat.Start()
	defer heartbeat.Stop()

	cronStop := make(chan struct{})
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				cronSvc.CronTick()
			case <-cronStop:
				return
			}
		}
	}()
	defer close(cronStop)

	messages := []llm.Message{}
	memText := memory.LoadEvergreen()
	extra := ""
	if memText != "" {
		extra = "## Long-term Memory\n\n" + memText
	}
	systemPrompt := soul.BuildSystemPrompt(extra)

	laneStats := cmdQueue.Stats()
	hbStatus := heartbeat.Status()
	laneNames := make([]string, 0, len(laneStats))
	for name := range laneStats {
		laneNames = append(laneNames, name)
	}

	printInfo(strings.Repeat("=", 60))
	printInfo("  claw0  |  Section 10: Concurrency")
	printInfo("  Model: " + modelID)
	printInfo("  Lanes: " + strings.Join(laneNames, ", "))
	if hbStatus.Enabled {
		printInfo(fmt.Sprintf("  Heartbeat: on (%s)", hbStatus.Interval))
	} else {
		printInfo(fmt.Sprintf("  Heartbeat: off (%s)", hbStatus.Interval))
	}
	printInfo(fmt.Sprintf("  Cron jobs: %d", len(cronSvc.jobs)))
	printInfo("  /help for commands. quit to exit.")
	printInfo(strings.Repeat("=", 60))
	fmt.Println()

	scanner := bufio.NewScanner(os.Stdin)
	for {
		for _, msg := range heartbeat.DrainOutput() {
			printLane(laneHeartbeat, msg)
		}
		for _, msg := range cronSvc.DrainOutput() {
			printLane(laneCron, msg)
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
			if handleREPLCommand(userInput, cmdQueue, heartbeat, cronSvc) {
				continue
			}
			fmt.Printf("%sUnknown: %s. /help for commands.%s\n", yellow, strings.Fields(userInput)[0], reset)
			continue
		}

		printLane(laneMain, "processing...")
		future := cmdQueue.Enqueue(laneMain, makeUserTurn(userInput, &messages, systemPrompt, memory))
		result, err := future.Result(120 * time.Second)
		if err != nil {
			if strings.Contains(strings.ToLower(err.Error()), "timeout") {
				fmt.Printf("\n%sRequest timed out.%s\n\n", yellow, reset)
			} else {
				fmt.Printf("\n%sError: %v%s\n\n", yellow, err, reset)
			}
			continue
		}
		if result != "" {
			printAssistant(result)
		}
	}

	_ = cmdQueue.WaitForAll(3 * time.Second)
}

func makeUserTurn(userMsg string, messages *[]llm.Message, systemPrompt string, memory *MemoryStore) func() (string, error) {
	return func() (string, error) {
		*messages = append(*messages, llm.UserText(userMsg))
		finalText := ""
		for {
			response, err := client.CreateMessage(llm.Request{
				Model:     modelID,
				MaxTokens: 8096,
				System:    systemPrompt,
				Tools:     tools,
				Messages:  *messages,
			})
			if err != nil {
				for len(*messages) > 0 && (*messages)[len(*messages)-1].Role != "user" {
					*messages = (*messages)[:len(*messages)-1]
				}
				if len(*messages) > 0 {
					*messages = (*messages)[:len(*messages)-1]
				}
				return "", fmt.Errorf("API Error: %w", err)
			}
			*messages = append(*messages, llm.AssistantBlocks(response.Content))
			if response.StopReason == "end_turn" {
				finalText = joinText(response.Content)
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
				*messages = append(*messages, llm.UserBlocks(results))
				continue
			}
			finalText = joinText(response.Content)
			break
		}
		return finalText, nil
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

	if err := os.MkdirAll(workspaceDir, 0o755); err != nil {
		fmt.Printf("%sError: cannot create workspace: %v%s\n", yellow, err, reset)
		os.Exit(1)
	}

	var err error
	client, err = llm.NewClient(llm.ConfigFromEnv())
	if err != nil {
		fmt.Printf("%sError: %v%s\n", yellow, err, reset)
		os.Exit(1)
	}
	agentLoop()
}
