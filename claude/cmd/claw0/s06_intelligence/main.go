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
	cyan   = "\033[36m"
	green  = "\033[32m"
	yellow = "\033[33m"
	dim    = "\033[2m"
	reset  = "\033[0m"
	bold   = "\033[1m"
)

var (
	modelID        string
	projectDir     string
	workspaceDir   string
	bootstrapFiles = []string{
		"SOUL.md", "IDENTITY.md", "TOOLS.md", "USER.md",
		"HEARTBEAT.md", "BOOTSTRAP.md", "AGENTS.md", "MEMORY.md",
	}
	maxFileChars    = 20000
	maxTotalChars   = 150000
	maxSkills       = 150
	maxSkillsPrompt = 30000
	tools           = memoryTools()
	memoryStore     *MemoryStore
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

func printSection(title string) {
	fmt.Printf("\n\033[35m%s--- %s ---%s\n", bold, title, reset)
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

func autoRecall(userMessage string) string {
	results := memoryStore.HybridSearch(userMessage, 3)
	if len(results) == 0 {
		return ""
	}
	lines := make([]string, 0, len(results))
	for _, r := range results {
		lines = append(lines, fmt.Sprintf("- [%s] %s", r.Path, r.Snippet))
	}
	return strings.Join(lines, "\n")
}

func handleREPLCommand(cmd string, bootstrapData map[string]string, skillsMgr *SkillsManager, skillsBlock string) bool {
	parts := strings.SplitN(strings.TrimSpace(cmd), " ", 2)
	command := strings.ToLower(parts[0])
	arg := ""
	if len(parts) == 2 {
		arg = parts[1]
	}

	switch command {
	case "/soul":
		printSection("SOUL.md")
		soul := bootstrapData["SOUL.md"]
		if soul == "" {
			fmt.Printf("%s(未找到 SOUL.md)%s\n", dim, reset)
		} else {
			fmt.Println(soul)
		}
		return true
	case "/skills":
		printSection("已发现的技能")
		if len(skillsMgr.skills) == 0 {
			fmt.Printf("%s(未找到技能)%s\n", dim, reset)
		} else {
			for _, s := range skillsMgr.skills {
				fmt.Printf("  \033[34m%s%s  %s - %s\n", s.Invocation, reset, s.Name, s.Description)
				fmt.Printf("    %spath: %s%s\n", dim, s.Path, reset)
			}
		}
		return true
	case "/memory":
		printSection("记忆统计")
		stats := memoryStore.GetStats()
		fmt.Printf("  长期记忆 (MEMORY.md): %d 字符\n", stats.EvergreenChars)
		fmt.Printf("  每日文件: %d\n", stats.DailyFiles)
		fmt.Printf("  每日条目: %d\n", stats.DailyEntries)
		return true
	case "/search":
		if arg == "" {
			fmt.Printf("%s用法: /search <query>%s\n", yellow, reset)
			return true
		}
		printSection("记忆搜索: " + arg)
		results := memoryStore.HybridSearch(arg, 5)
		if len(results) == 0 {
			fmt.Printf("%s(无结果)%s\n", dim, reset)
		} else {
			for _, r := range results {
				color := dim
				if r.Score > 0.3 {
					color = green
				}
				fmt.Printf("  %s[%.4f]%s %s\n", color, r.Score, reset, r.Path)
				fmt.Printf("    %s\n", r.Snippet)
			}
		}
		return true
	case "/prompt":
		printSection("完整系统提示词")
		prompt := buildSystemPrompt("full", bootstrapData, skillsBlock, autoRecall("show prompt"), "main", "terminal")
		if len(prompt) > 3000 {
			fmt.Println(prompt[:3000])
			fmt.Printf("\n%s... (%d more chars, total %d)%s\n", dim, len(prompt)-3000, len(prompt), reset)
		} else {
			fmt.Println(prompt)
		}
		fmt.Printf("\n%s提示词总长度: %d 字符%s\n", dim, len(prompt), reset)
		return true
	case "/bootstrap":
		printSection("Bootstrap 文件")
		if len(bootstrapData) == 0 {
			fmt.Printf("%s(未加载 Bootstrap 文件)%s\n", dim, reset)
		} else {
			names := make([]string, 0, len(bootstrapData))
			for name := range bootstrapData {
				names = append(names, name)
			}
			sortStrings(names)
			for _, name := range names {
				fmt.Printf("  \033[34m%s%s: %d chars\n", name, reset, len(bootstrapData[name]))
			}
		}
		total := 0
		for _, v := range bootstrapData {
			total += len(v)
		}
		fmt.Printf("\n  %s总计: %d 字符 (上限: %d)%s\n", dim, total, maxTotalChars, reset)
		return true
	default:
		return false
	}
}

func agentLoop(client llm.Client) {
	loader := NewBootstrapLoader(workspaceDir)
	bootstrapData := loader.LoadAll("full")

	skillsMgr := NewSkillsManager(workspaceDir)
	skillsMgr.Discover(nil)
	skillsBlock := skillsMgr.FormatPromptBlock()

	messages := []llm.Message{}

	printInfo(strings.Repeat("=", 60))
	printInfo("  claw0  |  Section 06: Intelligence")
	printInfo("  Model: " + modelID)
	printInfo("  Workspace: " + workspaceDir)
	printInfo(fmt.Sprintf("  Bootstrap 文件: %d", len(bootstrapData)))
	printInfo(fmt.Sprintf("  已发现技能: %d", len(skillsMgr.skills)))
	stats := memoryStore.GetStats()
	printInfo(fmt.Sprintf("  记忆: 长期 %d字符, %d 个每日文件", stats.EvergreenChars, stats.DailyFiles))
	printInfo("  命令: /soul /skills /memory /search /prompt /bootstrap")
	printInfo("  输入 'quit' 或 'exit' 退出.")
	printInfo(strings.Repeat("=", 60))
	fmt.Println()

	scanner := bufio.NewScanner(os.Stdin)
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

		if strings.HasPrefix(userInput, "/") {
			if handleREPLCommand(userInput, bootstrapData, skillsMgr, skillsBlock) {
				continue
			}
		}

		memoryContext := autoRecall(userInput)
		if memoryContext != "" {
			printInfo("  [自动召回] 找到相关记忆")
		}

		systemPrompt := buildSystemPrompt("full", bootstrapData, skillsBlock, memoryContext, "main", "terminal")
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
	}
}

func mustGetwd() string {
	wd, err := os.Getwd()
	if err != nil {
		panic(err)
	}
	return filepath.Clean(wd)
}

func main() {
	_ = godotenv.Load()

	projectDir = mustGetwd()
	workspaceDir = filepath.Join(projectDir, "workspace")
	modelID = os.Getenv("MODEL_ID")
	if modelID == "" {
		modelID = "claude-sonnet-4-20250514"
	}
	memoryStore = NewMemoryStore(workspaceDir)

	if os.Getenv("ANTHROPIC_API_KEY") == "" {
		fmt.Printf("%s错误: 未设置 ANTHROPIC_API_KEY.%s\n", yellow, reset)
		fmt.Printf("%s将 .env.example 复制为 .env 并填入你的密钥.%s\n", dim, reset)
		os.Exit(1)
	}
	if info, err := os.Stat(workspaceDir); err != nil || !info.IsDir() {
		fmt.Printf("%s错误: 未找到工作区目录: %s%s\n", yellow, workspaceDir, reset)
		fmt.Printf("%s请从 claw0 项目根目录运行.%s\n", dim, reset)
		os.Exit(1)
	}

	client, err := llm.NewClient(llm.ConfigFromEnv())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	agentLoop(client)
}
