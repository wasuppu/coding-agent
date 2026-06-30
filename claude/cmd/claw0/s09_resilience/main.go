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
)

const (
	baseRetry             = 24
	perProfile            = 8
	maxOverflowCompaction = 3
	contextSafeLimit      = 180000
	maxToolOutput         = 50000
)

var (
	modelID      string
	projectDir   string
	workspaceDir string
	systemPrompt = "You are a helpful AI assistant with access to tools.\n" +
		"Use tools to help the user with file operations and shell commands.\n" +
		"Be concise."
	tools = agentTools()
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

func printResilience(text string) {
	fmt.Printf("  %s[resilience]%s %s\n", magenta, reset, text)
}

func printWarn(text string) {
	fmt.Printf("  %s[warn]%s %s\n", yellow, reset, text)
}

func printError(text string) {
	fmt.Printf("  %s[error]%s %s\n", red, reset, text)
}

func printTool(name, detail string) {
	fmt.Printf("  %s[tool: %s] %s%s\n", dim, name, detail, reset)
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

func handleREPLCommand(input string, profileManager *ProfileManager, runner *ResilienceRunner, simFailure *SimulatedFailure) bool {
	parts := strings.SplitN(strings.TrimSpace(input), " ", 2)
	command := strings.ToLower(parts[0])
	arg := ""
	if len(parts) == 2 {
		arg = strings.TrimSpace(parts[1])
	}

	switch command {
	case "/profiles":
		printInfo("  Profiles:")
		for _, p := range profileManager.ListProfiles() {
			statusColor := green
			if p.Status != "available" {
				statusColor = yellow
			}
			line := fmt.Sprintf("    %-16s %s%-20s%s last_good=%s", p.Name, statusColor, p.Status, reset, p.LastGood)
			if p.FailureReason != "" {
				line += "  failure=" + p.FailureReason
			}
			printInfo(line)
		}
		return true
	case "/cooldowns":
		printInfo("  Active cooldowns:")
		anyActive := false
		for _, profile := range profileManager.profiles {
			remaining := profile.CooldownRemaining()
			if remaining <= 0 {
				continue
			}
			anyActive = true
			reason := profile.FailureReason
			if reason == "" {
				reason = "unknown"
			}
			printInfo(fmt.Sprintf("    %s: %.0fs remaining (reason: %s)", profile.Name, remaining.Seconds(), reason))
		}
		if !anyActive {
			printInfo("    No active cooldowns.")
		}
		return true
	case "/simulate-failure":
		if arg == "" {
			printInfo("  Usage: /simulate-failure <reason>")
			printInfo("  Valid reasons: " + strings.Join(simFailure.ValidReasons(), ", "))
			if simFailure.IsArmed() {
				printInfo("  Currently armed: " + simFailure.PendingReason())
			}
			return true
		}
		printResilience(simFailure.Arm(arg))
		return true
	case "/fallback":
		if len(runner.fallbackModels) == 0 {
			printInfo("  No fallback models configured.")
		} else {
			printInfo("  Fallback model chain:")
			for i, model := range runner.fallbackModels {
				printInfo(fmt.Sprintf("    %d. %s", i+1, model))
			}
		}
		printInfo("  Primary model: " + runner.modelID)
		return true
	case "/stats":
		stats := runner.GetStats()
		printInfo("  Resilience stats:")
		printInfo(fmt.Sprintf("    Attempts:    %d", stats.TotalAttempts))
		printInfo(fmt.Sprintf("    Successes:   %d", stats.TotalSuccesses))
		printInfo(fmt.Sprintf("    Failures:    %d", stats.TotalFailures))
		printInfo(fmt.Sprintf("    Compactions: %d", stats.TotalCompactions))
		printInfo(fmt.Sprintf("    Rotations:   %d", stats.TotalRotations))
		printInfo(fmt.Sprintf("    Max iter:    %d", stats.MaxIterations))
		return true
	case "/help":
		printInfo("  Commands:")
		printInfo("    /profiles               Show all profiles with status")
		printInfo("    /cooldowns              Show active cooldowns")
		printInfo("    /simulate-failure <r>   Arm a simulated failure for next call")
		printInfo("    /fallback               Show fallback model chain")
		printInfo("    /stats                  Show resilience statistics")
		printInfo("    /help                   Show this help")
		printInfo("    quit / exit             Exit the REPL")
		return true
	default:
		return false
	}
}

func agentLoop() {
	apiKey := os.Getenv("ANTHROPIC_API_KEY")
	profiles := []*AuthProfile{
		NewAuthProfile("main-key", "anthropic", apiKey),
		NewAuthProfile("backup-key", "anthropic", apiKey),
		NewAuthProfile("emergency-key", "anthropic", apiKey),
	}
	profileManager := NewProfileManager(profiles)
	simFailure := NewSimulatedFailure()
	guard := NewContextGuard(contextSafeLimit)
	runner := NewResilienceRunner(profileManager, modelID, []string{"claude-haiku-4-20250514"}, guard, simFailure)

	messages := []llm.Message{}

	printInfo(strings.Repeat("=", 64))
	printInfo("  claw0  |  Section 09: Resilience")
	printInfo("  Model: " + modelID)
	printInfo("  Profiles: " + strings.Join([]string{profiles[0].Name, profiles[1].Name, profiles[2].Name}, ", "))
	printInfo("  Fallback: " + strings.Join(runner.fallbackModels, ", "))
	printInfo("  Tools: bash, read_file")
	printInfo("  Commands:")
	printInfo("    /profiles               Show all profiles")
	printInfo("    /cooldowns              Show active cooldowns")
	printInfo("    /simulate-failure <r>   Arm simulated failure")
	printInfo("    /fallback               Show fallback chain")
	printInfo("    /stats                  Resilience statistics")
	printInfo("    /help                   All commands")
	printInfo("  Type 'quit' or 'exit' to leave.")
	printInfo(strings.Repeat("=", 64))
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
			if handleREPLCommand(userInput, profileManager, runner, simFailure) {
				continue
			}
			printInfo("  Unknown command: " + userInput)
			continue
		}

		messages = append(messages, llm.UserText(userInput))
		response, updated, err := runner.Run(systemPrompt, messages, tools)
		if err != nil {
			printError(err.Error())
			for len(messages) > 0 && messages[len(messages)-1].Role != "user" {
				messages = messages[:len(messages)-1]
			}
			if len(messages) > 0 {
				messages = messages[:len(messages)-1]
			}
			continue
		}
		messages = updated
		assistantText := joinText(response.Content)
		if assistantText != "" {
			printAssistant(assistantText)
		}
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
	agentLoop()
}
