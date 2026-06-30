package main

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/joho/godotenv"
)

const (
	systemPromptBase = "Answer questions helpfully and stay in character."
	cyan             = "\033[36m"
	green            = "\033[32m"
	yellow           = "\033[33m"
	dim              = "\033[2m"
	reset            = "\033[0m"
	bold             = "\033[1m"
	magenta          = "\033[35m"
	red              = "\033[31m"
	blue             = "\033[34m"
	maxToolOutput    = 30000
	defaultAgentID   = "main"
)

var (
	modelID      string
	projectDir   string
	workspaceDir string
	agentsDir    string
)

func printInfo(text string) {
	fmt.Printf("%s%s%s\n", dim, text, reset)
}

func coloredPrompt() string {
	return cyan + bold + "You > " + reset
}

func cmdBindings(bt *BindingTable) {
	all := bt.ListAll()
	if len(all) == 0 {
		fmt.Printf("  %s(no bindings)%s\n", dim, reset)
		return
	}
	fmt.Printf("\n%sRoute Bindings (%d):%s\n", bold, len(all), reset)
	colors := []string{magenta, blue, cyan, green, dim}
	for _, b := range all {
		color := colors[minInt(maxInt(b.Tier, 1)-1, len(colors)-1)]
		fmt.Printf("  %s%s%s\n", color, b.Display(), reset)
	}
	fmt.Println()
}

func cmdRoute(bt *BindingTable, mgr *AgentManager, args string) {
	parts := strings.Fields(args)
	if len(parts) < 2 {
		fmt.Printf("  %sUsage: /route <channel> <peer_id> [account_id] [guild_id]%s\n", yellow, reset)
		return
	}
	ch := parts[0]
	pid := parts[1]
	acc := ""
	gid := ""
	if len(parts) > 2 {
		acc = parts[2]
	}
	if len(parts) > 3 {
		gid = parts[3]
	}
	aid, sk := resolveRoute(bt, mgr, ch, pid, acc, gid)
	agent := mgr.GetAgent(aid)
	name := "?"
	if agent != nil {
		name = agent.Name
	}
	fmt.Printf("\n%sRoute Resolution:%s\n", bold, reset)
	fmt.Printf("  %sInput:   ch=%s peer=%s acc=%s guild=%s%s\n", dim, ch, pid, emptyDash(acc), emptyDash(gid), reset)
	fmt.Printf("  %sAgent:   %s (%s)%s\n", cyan, aid, name, reset)
	fmt.Printf("  %sSession: %s%s\n\n", green, sk, reset)
}

func cmdAgents(mgr *AgentManager) {
	agents := mgr.ListAgents()
	if len(agents) == 0 {
		fmt.Printf("  %s(no agents)%s\n", dim, reset)
		return
	}
	fmt.Printf("\n%sAgents (%d):%s\n", bold, len(agents), reset)
	for _, a := range agents {
		fmt.Printf("  %s%s%s (%s)  model=%s  dm_scope=%s\n", cyan, a.ID, reset, a.Name, a.EffectiveModel(), a.DMScope)
		if a.Personality != "" {
			personality := a.Personality
			if len(personality) > 70 {
				personality = personality[:70] + "..."
			}
			fmt.Printf("    %s%s%s\n", dim, personality, reset)
		}
	}
	fmt.Println()
}

func cmdSessions(mgr *AgentManager) {
	sessions := mgr.ListSessions("")
	if len(sessions) == 0 {
		fmt.Printf("  %s(no sessions)%s\n", dim, reset)
		return
	}
	fmt.Printf("\n%sSessions (%d):%s\n", bold, len(sessions), reset)
	keys := make([]string, 0, len(sessions))
	for k := range sessions {
		keys = append(keys, k)
	}
	sortStrings(keys)
	for _, k := range keys {
		fmt.Printf("  %s%s%s (%d msgs)\n", green, k, reset, sessions[k])
	}
	fmt.Println()
}

func setupDemo() (*AgentManager, *BindingTable) {
	mgr := NewAgentManager(agentsDir)
	mgr.Register(AgentConfig{
		ID:          "luna",
		Name:        "Luna",
		Personality: "warm, curious, and encouraging. You love asking follow-up questions.",
	})
	mgr.Register(AgentConfig{
		ID:          "sage",
		Name:        "Sage",
		Personality: "direct, analytical, and concise. You prefer facts over opinions.",
	})
	bt := NewBindingTable()
	bt.Add(Binding{AgentID: "luna", Tier: 5, MatchKey: "default", MatchValue: "*"})
	bt.Add(Binding{AgentID: "sage", Tier: 4, MatchKey: "channel", MatchValue: "telegram"})
	bt.Add(Binding{AgentID: "sage", Tier: 1, MatchKey: "peer_id", MatchValue: "discord:admin-001", Priority: 10})
	return mgr, bt
}

func repl() {
	mgr, bindings := setupDemo()
	fmt.Printf("%s%s%s\n", dim, strings.Repeat("=", 64), reset)
	fmt.Printf("%s  claw0  |  Section 05: Gateway & Routing%s\n", dim, reset)
	fmt.Printf("%s  Model: %s%s\n", dim, modelID, reset)
	fmt.Printf("%s%s%s\n", dim, strings.Repeat("=", 64), reset)
	fmt.Printf("%s  /bindings  /route <ch> <peer>  /agents  /sessions  /switch <id>  /gateway%s\n\n", dim, reset)

	ch := "cli"
	pid := "repl-user"
	forceAgent := ""
	var gateway *GatewayServer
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
			parts := strings.SplitN(userInput, " ", 2)
			cmd := strings.ToLower(parts[0])
			args := ""
			if len(parts) == 2 {
				args = parts[1]
			}
			switch cmd {
			case "/bindings":
				cmdBindings(bindings)
			case "/route":
				cmdRoute(bindings, mgr, args)
			case "/agents":
				cmdAgents(mgr)
			case "/sessions":
				cmdSessions(mgr)
			case "/switch":
				if args == "" {
					fmt.Printf("  %sforce=%s%s\n", dim, emptySwitch(forceAgent), reset)
				} else if strings.EqualFold(args, "off") {
					forceAgent = ""
					fmt.Printf("  %sRouting mode restored.%s\n", dim, reset)
				} else {
					aid := normalizeAgentID(args)
					if mgr.GetAgent(aid) != nil {
						forceAgent = aid
						fmt.Printf("  %sForcing: %s%s\n", green, aid, reset)
					} else {
						fmt.Printf("  %sNot found: %s%s\n", yellow, aid, reset)
					}
				}
			case "/gateway":
				if gateway != nil && gateway.running {
					fmt.Printf("  %sAlready running.%s\n", dim, reset)
				} else {
					gateway = NewGatewayServer(mgr, bindings, "localhost", 8765)
					go gateway.Start()
					fmt.Printf("%sGateway running in background on ws://localhost:8765%s\n\n", green, reset)
				}
			default:
				fmt.Printf("  %sUnknown: %s%s\n", yellow, cmd, reset)
			}
			continue
		}

		agentID := forceAgent
		sessionKey := ""
		if agentID != "" {
			a := mgr.GetAgent(agentID)
			dmScope := "per-peer"
			if a != nil {
				dmScope = a.DMScope
			}
			sessionKey = buildSessionKey(agentID, ch, "", pid, dmScope)
		} else {
			agentID, sessionKey = resolveRoute(bindings, mgr, ch, pid, "", "")
		}

		agent := mgr.GetAgent(agentID)
		name := agentID
		if agent != nil {
			name = agent.Name
		}
		fmt.Printf("  %s-> %s (%s) | %s%s\n", dim, name, agentID, sessionKey, reset)

		reply, err := runAgent(mgr, agentID, sessionKey, userInput, nil)
		if err != nil {
			fmt.Printf("\n%sError: %v%s\n\n", red, err, reset)
			continue
		}
		fmt.Printf("\n%s%s%s: %s\n\n", green, bold, name, reply)
	}

	if gateway != nil {
		gateway.Stop()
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
	agentsDir = filepath.Join(workspaceDir, ".agents")
	modelID = os.Getenv("MODEL_ID")
	if modelID == "" {
		modelID = "claude-sonnet-4-20250514"
	}
	_ = os.MkdirAll(workspaceDir, 0o755)
	_ = os.MkdirAll(agentsDir, 0o755)

	if os.Getenv("ANTHROPIC_API_KEY") == "" {
		fmt.Printf("%sError: ANTHROPIC_API_KEY not set.%s\n", yellow, reset)
		fmt.Printf("%sCopy .env.example to .env and fill in your key.%s\n", dim, reset)
		os.Exit(1)
	}

	repl()
}

func emptyDash(v string) string {
	if v == "" {
		return "-"
	}
	return v
}

func emptySwitch(v string) string {
	if v == "" {
		return "(off)"
	}
	return v
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
