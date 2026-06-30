package main

import (
	"context"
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
	systemPrompt = "You are a helpful AI assistant connected to multiple messaging channels.\nYou can save and search notes using the provided tools.\nWhen responding, be concise and helpful."
	cyan         = "\033[36m"
	green        = "\033[32m"
	yellow       = "\033[33m"
	dim          = "\033[2m"
	reset        = "\033[0m"
	bold         = "\033[1m"
	red          = "\033[31m"
	blue         = "\033[34m"
)

var (
	modelID      string
	projectDir   string
	workspaceDir string
	stateDir     string
	memoryFile   string
	tools        = []llm.Tool{
		{
			Name:        "memory_write",
			Description: "Save a note to long-term memory.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"content": map[string]any{
						"type":        "string",
						"description": "The text to remember.",
					},
				},
				"required": []string{"content"},
			},
		},
		{
			Name:        "memory_search",
			Description: "Search through saved memory notes.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{
						"type":        "string",
						"description": "Search keyword.",
					},
				},
				"required": []string{"query"},
			},
		},
	}
)

func printAssistant(text, ch string) {
	prefix := ""
	if ch != "cli" {
		prefix = "[" + ch + "] "
	}
	fmt.Printf("\n%s%sAssistant:%s %s%s\n\n", green, bold, reset, prefix, text)
}

func printTool(name, detail string) {
	fmt.Printf("  %s[tool: %s] %s%s\n", dim, name, detail, reset)
}

func printInfo(text string) {
	fmt.Printf("%s%s%s\n", dim, text, reset)
}

func printChannel(text string) {
	fmt.Printf("%s%s%s\n", blue, text, reset)
}

func handleREPLCommand(cmd string, mgr *ChannelManager) bool {
	switch strings.ToLower(strings.TrimSpace(cmd)) {
	case "/channels":
		for _, name := range mgr.ListChannels() {
			printChannel("  - " + name)
		}
		return true
	case "/accounts":
		for _, acc := range mgr.accounts {
			masked := "(none)"
			if len(acc.Token) > 8 {
				masked = acc.Token[:8] + "..."
			}
			printChannel(fmt.Sprintf("  - %s/%s  token=%s", acc.Channel, acc.AccountID, masked))
		}
		return true
	case "/help", "/h":
		printInfo("  /channels  /accounts  /help  quit/exit")
		return true
	default:
		return false
	}
}

func runAgentTurn(client llm.Client, inbound InboundMessage, conversations map[string][]llm.Message, mgr *ChannelManager) {
	sk := buildSessionKey(inbound.Channel, inbound.AccountID, inbound.PeerID)
	if _, ok := conversations[sk]; !ok {
		conversations[sk] = []llm.Message{}
	}
	messages := conversations[sk]
	messages = append(messages, llm.UserText(inbound.Text))

	if inbound.Channel == "telegram" {
		if tg, ok := mgr.Get("telegram").(*TelegramChannel); ok {
			chatID := inbound.PeerID
			if strings.Contains(chatID, ":topic:") {
				chatID = strings.SplitN(chatID, ":topic:", 2)[0]
			}
			tg.SendTyping(chatID)
		}
	}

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
			conversations[sk] = messages
			return
		}

		messages = append(messages, llm.AssistantBlocks(response.Content))
		if response.StopReason == "end_turn" {
			text := joinText(response.Content)
			if text != "" {
				if ch := mgr.Get(inbound.Channel); ch != nil {
					ch.Send(inbound.PeerID, text, nil)
				} else {
					printAssistant(text, inbound.Channel)
				}
			}
			conversations[sk] = messages
			return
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
		text := joinText(response.Content)
		if text != "" {
			if ch := mgr.Get(inbound.Channel); ch != nil {
				ch.Send(inbound.PeerID, text, nil)
			}
		}
		conversations[sk] = messages
		return
	}
}

func agentLoop(client llm.Client) {
	mgr := NewChannelManager()
	cli := NewCLIChannel()
	mgr.Register(cli)

	var tgChannel *TelegramChannel
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	msgQueue := make([]InboundMessage, 0)
	var qLock sync.Mutex

	if tgToken := strings.TrimSpace(os.Getenv("TELEGRAM_BOT_TOKEN")); tgToken != "" {
		tgAcc := ChannelAccount{
			Channel:   "telegram",
			AccountID: "tg-primary",
			Token:     tgToken,
			Config: map[string]any{
				"allowed_chats": os.Getenv("TELEGRAM_ALLOWED_CHATS"),
			},
		}
		mgr.accounts = append(mgr.accounts, tgAcc)
		tgChannel = NewTelegramChannel(tgAcc)
		mgr.Register(tgChannel)
		go telegramPollLoop(ctx, tgChannel, &msgQueue, &qLock)
	}

	if fsID := strings.TrimSpace(os.Getenv("FEISHU_APP_ID")); fsID != "" && strings.TrimSpace(os.Getenv("FEISHU_APP_SECRET")) != "" {
		fsAcc := ChannelAccount{
			Channel:   "feishu",
			AccountID: "feishu-primary",
			Config: map[string]any{
				"app_id":      fsID,
				"app_secret":  os.Getenv("FEISHU_APP_SECRET"),
				"encrypt_key": os.Getenv("FEISHU_ENCRYPT_KEY"),
				"bot_open_id": os.Getenv("FEISHU_BOT_OPEN_ID"),
				"is_lark":     strings.EqualFold(os.Getenv("FEISHU_IS_LARK"), "true") || os.Getenv("FEISHU_IS_LARK") == "1",
			},
		}
		mgr.accounts = append(mgr.accounts, fsAcc)
		mgr.Register(NewFeishuChannel(fsAcc))
	}

	printInfo(strings.Repeat("=", 60))
	printInfo("  claw0  |  Section 04: Channels")
	printInfo("  Model: " + modelID)
	printInfo("  Channels: " + strings.Join(mgr.ListChannels(), ", "))
	printInfo("  Commands: /channels /accounts /help  |  quit/exit")
	printInfo(strings.Repeat("=", 60))
	fmt.Println()

	conversations := map[string][]llm.Message{}
	cliMessages := make(chan *InboundMessage)
	go func() {
		for {
			msg := cli.Receive()
			cliMessages <- msg
			if msg == nil {
				return
			}
		}
	}()

	for {
		qLock.Lock()
		tgMsgs := append([]InboundMessage(nil), msgQueue...)
		msgQueue = nil
		qLock.Unlock()
		for _, m := range tgMsgs {
			printChannel(fmt.Sprintf("\n  [telegram] %s: %s", m.SenderID, truncate(m.Text, 80)))
			runAgentTurn(client, m, conversations, mgr)
		}

		select {
		case msg := <-cliMessages:
			if msg == nil {
				fmt.Printf("%sGoodbye.%s\n", dim, reset)
				cancel()
				mgr.CloseAll()
				return
			}
			if msg.Text == "" {
				continue
			}
			if strings.EqualFold(msg.Text, "quit") || strings.EqualFold(msg.Text, "exit") {
				fmt.Printf("%sGoodbye.%s\n", dim, reset)
				cancel()
				mgr.CloseAll()
				return
			}
			if strings.HasPrefix(msg.Text, "/") && handleREPLCommand(msg.Text, mgr) {
				continue
			}
			runAgentTurn(client, *msg, conversations, mgr)
		case <-time.After(500 * time.Millisecond):
		}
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

func asString(value any) string {
	switch v := value.(type) {
	case string:
		return v
	default:
		return fmt.Sprintf("%v", value)
	}
}

func asBool(value any) bool {
	b, _ := value.(bool)
	return b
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
	case string:
		var n int
		fmt.Sscanf(v, "%d", &n)
		return n
	default:
		return 0
	}
}

func truncate(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return text[:limit]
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
	modelID = os.Getenv("MODEL_ID")
	if modelID == "" {
		modelID = "claude-sonnet-4-20250514"
	}
	workspaceDir = filepath.Join(projectDir, "workspace")
	stateDir = filepath.Join(workspaceDir, ".state")
	memoryFile = filepath.Join(workspaceDir, "MEMORY.md")
	_ = os.MkdirAll(workspaceDir, 0o755)
	_ = os.MkdirAll(stateDir, 0o755)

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
