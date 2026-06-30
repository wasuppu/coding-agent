package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"claude/llm"

	"github.com/gorilla/websocket"
)

var (
	validIDRe      = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	invalidCharsRe = regexp.MustCompile(`[^a-z0-9_-]+`)
	agentSemaphore = make(chan struct{}, 4)
)

func normalizeAgentID(value string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return defaultAgentID
	}
	lowered := strings.ToLower(trimmed)
	if validIDRe.MatchString(lowered) {
		return lowered
	}
	cleaned := invalidCharsRe.ReplaceAllString(lowered, "-")
	cleaned = strings.Trim(cleaned, "-")
	if len(cleaned) > 64 {
		cleaned = cleaned[:64]
	}
	if cleaned == "" {
		return defaultAgentID
	}
	return cleaned
}

type Binding struct {
	AgentID    string
	Tier       int
	MatchKey   string
	MatchValue string
	Priority   int
}

func (b Binding) Display() string {
	names := map[int]string{1: "peer", 2: "guild", 3: "account", 4: "channel", 5: "default"}
	label := names[b.Tier]
	if label == "" {
		label = fmt.Sprintf("tier-%d", b.Tier)
	}
	return fmt.Sprintf("[%s] %s=%s -> agent:%s (pri=%d)", label, b.MatchKey, b.MatchValue, b.AgentID, b.Priority)
}

type BindingTable struct {
	bindings []Binding
}

func NewBindingTable() *BindingTable {
	return &BindingTable{}
}

func (b *BindingTable) Add(binding Binding) {
	b.bindings = append(b.bindings, binding)
	for i := 0; i < len(b.bindings)-1; i++ {
		for j := i + 1; j < len(b.bindings); j++ {
			left := b.bindings[i]
			right := b.bindings[j]
			swap := left.Tier > right.Tier || (left.Tier == right.Tier && left.Priority < right.Priority)
			if swap {
				b.bindings[i], b.bindings[j] = b.bindings[j], b.bindings[i]
			}
		}
	}
}

func (b *BindingTable) Remove(agentID, matchKey, matchValue string) bool {
	before := len(b.bindings)
	filtered := make([]Binding, 0, before)
	for _, item := range b.bindings {
		if item.AgentID == agentID && item.MatchKey == matchKey && item.MatchValue == matchValue {
			continue
		}
		filtered = append(filtered, item)
	}
	b.bindings = filtered
	return len(filtered) < before
}

func (b *BindingTable) ListAll() []Binding {
	return append([]Binding(nil), b.bindings...)
}

func (b *BindingTable) Resolve(channel, accountID, guildID, peerID string) (string, *Binding) {
	for _, item := range b.bindings {
		switch {
		case item.Tier == 1 && item.MatchKey == "peer_id":
			if strings.Contains(item.MatchValue, ":") {
				if item.MatchValue == channel+":"+peerID {
					return item.AgentID, &item
				}
			} else if item.MatchValue == peerID {
				return item.AgentID, &item
			}
		case item.Tier == 2 && item.MatchKey == "guild_id" && item.MatchValue == guildID:
			return item.AgentID, &item
		case item.Tier == 3 && item.MatchKey == "account_id" && item.MatchValue == accountID:
			return item.AgentID, &item
		case item.Tier == 4 && item.MatchKey == "channel" && item.MatchValue == channel:
			return item.AgentID, &item
		case item.Tier == 5 && item.MatchKey == "default":
			return item.AgentID, &item
		}
	}
	return "", nil
}

func buildSessionKey(agentID, channel, accountID, peerID, dmScope string) string {
	aid := normalizeAgentID(agentID)
	ch := strings.ToLower(strings.TrimSpace(channel))
	if ch == "" {
		ch = "unknown"
	}
	acc := strings.ToLower(strings.TrimSpace(accountID))
	if acc == "" {
		acc = "default"
	}
	pid := strings.ToLower(strings.TrimSpace(peerID))
	switch {
	case dmScope == "per-account-channel-peer" && pid != "":
		return fmt.Sprintf("agent:%s:%s:%s:direct:%s", aid, ch, acc, pid)
	case dmScope == "per-channel-peer" && pid != "":
		return fmt.Sprintf("agent:%s:%s:direct:%s", aid, ch, pid)
	case dmScope == "per-peer" && pid != "":
		return fmt.Sprintf("agent:%s:direct:%s", aid, pid)
	default:
		return fmt.Sprintf("agent:%s:main", aid)
	}
}

type AgentConfig struct {
	ID          string
	Name        string
	Personality string
	Model       string
	DMScope     string
}

func (a AgentConfig) EffectiveModel() string {
	if a.Model != "" {
		return a.Model
	}
	return modelID
}

func (a AgentConfig) SystemPrompt() string {
	parts := []string{fmt.Sprintf("You are %s.", a.Name)}
	if a.Personality != "" {
		parts = append(parts, "Your personality: "+a.Personality)
	}
	parts = append(parts, systemPromptBase)
	return strings.Join(parts, " ")
}

type AgentManager struct {
	agentsBase string
	agents     map[string]AgentConfig
	sessions   map[string][]llm.Message
	mu         sync.Mutex
}

func NewAgentManager(agentsBase string) *AgentManager {
	return &AgentManager{
		agentsBase: agentsBase,
		agents:     map[string]AgentConfig{},
		sessions:   map[string][]llm.Message{},
	}
}

func (m *AgentManager) Register(config AgentConfig) {
	aid := normalizeAgentID(config.ID)
	config.ID = aid
	if config.DMScope == "" {
		config.DMScope = "per-peer"
	}
	m.agents[aid] = config
	agentDir := filepath.Join(m.agentsBase, aid)
	_ = os.MkdirAll(filepath.Join(agentDir, "sessions"), 0o755)
	_ = os.MkdirAll(filepath.Join(workspaceDir, "workspace-"+aid), 0o755)
}

func (m *AgentManager) GetAgent(agentID string) *AgentConfig {
	aid := normalizeAgentID(agentID)
	cfg, ok := m.agents[aid]
	if !ok {
		return nil
	}
	return &cfg
}

func (m *AgentManager) ListAgents() []AgentConfig {
	items := make([]AgentConfig, 0, len(m.agents))
	for _, cfg := range m.agents {
		items = append(items, cfg)
	}
	for i := 0; i < len(items)-1; i++ {
		for j := i + 1; j < len(items); j++ {
			if strings.Compare(items[i].ID, items[j].ID) > 0 {
				items[i], items[j] = items[j], items[i]
			}
		}
	}
	return items
}

func (m *AgentManager) GetSession(sessionKey string) []llm.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.sessions[sessionKey]; !ok {
		m.sessions[sessionKey] = []llm.Message{}
	}
	return append([]llm.Message(nil), m.sessions[sessionKey]...)
}

func (m *AgentManager) SaveSession(sessionKey string, messages []llm.Message) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sessions[sessionKey] = append([]llm.Message(nil), messages...)
}

func (m *AgentManager) ListSessions(agentID string) map[string]int {
	m.mu.Lock()
	defer m.mu.Unlock()
	aid := ""
	if agentID != "" {
		aid = normalizeAgentID(agentID)
	}
	out := map[string]int{}
	for k, v := range m.sessions {
		if aid == "" || strings.HasPrefix(k, "agent:"+aid+":") {
			out[k] = len(v)
		}
	}
	return out
}

func resolveRoute(bindings *BindingTable, mgr *AgentManager, channel, peerID, accountID, guildID string) (string, string) {
	agentID, matched := bindings.Resolve(channel, accountID, guildID, peerID)
	if agentID == "" {
		agentID = defaultAgentID
		fmt.Printf("  %s[route] No binding matched, default: %s%s\n", dim, agentID, reset)
	} else if matched != nil {
		fmt.Printf("  %s[route] Matched: %s%s\n", dim, matched.Display(), reset)
	}
	agent := mgr.GetAgent(agentID)
	dmScope := "per-peer"
	if agent != nil {
		dmScope = agent.DMScope
	}
	return agentID, buildSessionKey(agentID, channel, accountID, peerID, dmScope)
}

func runAgent(mgr *AgentManager, agentID, sessionKey, userText string, onTyping func(string, bool)) (string, error) {
	agent := mgr.GetAgent(agentID)
	if agent == nil {
		return "", fmt.Errorf("agent '%s' not found", agentID)
	}
	messages := mgr.GetSession(sessionKey)
	messages = append(messages, llm.UserText(userText))

	agentSemaphore <- struct{}{}
	if onTyping != nil {
		onTyping(agentID, true)
	}
	defer func() {
		if onTyping != nil {
			onTyping(agentID, false)
		}
		<-agentSemaphore
	}()

	reply, updated := agentLoop(agent.EffectiveModel(), agent.SystemPrompt(), messages)
	mgr.SaveSession(sessionKey, updated)
	return reply, nil
}

func agentLoop(model, system string, messages []llm.Message) (string, []llm.Message) {
	client, err := llm.NewClient(llm.ConfigFromEnv())
	if err != nil {
		return "API Error: " + err.Error(), messages
	}
	for i := 0; i < 15; i++ {
		response, err := client.CreateMessage(llm.Request{
			Model:     model,
			MaxTokens: 4096,
			System:    system,
			Tools:     tools,
			Messages:  messages,
		})
		if err != nil {
			for len(messages) > 0 && messages[len(messages)-1].Role != "user" {
				messages = messages[:len(messages)-1]
			}
			if len(messages) > 0 {
				messages = messages[:len(messages)-1]
			}
			return "API Error: " + err.Error(), messages
		}
		messages = append(messages, llm.AssistantBlocks(response.Content))
		if response.StopReason == "end_turn" {
			text := joinText(response.Content)
			if text == "" {
				text = "[no text]"
			}
			return text, messages
		}
		if response.StopReason == "tool_use" {
			results := make([]llm.ContentBlock, 0)
			for _, block := range response.Content {
				if block.Type != "tool_use" {
					continue
				}
				fmt.Printf("  %s[tool: %s]%s\n", dim, block.Name, reset)
				results = append(results, llm.ToolResult(block.ID, processToolCall(block.Name, block.Input)))
			}
			messages = append(messages, llm.UserBlocks(results))
			continue
		}
		text := joinText(response.Content)
		if text == "" {
			text = "[stop=" + response.StopReason + "]"
		}
		return text, messages
	}
	return "[max iterations reached]", messages
}

type GatewayServer struct {
	mgr       *AgentManager
	bindings  *BindingTable
	host      string
	port      int
	upgrader  websocket.Upgrader
	clients   map[*websocket.Conn]bool
	startTime time.Time
	server    *http.Server
	mu        sync.Mutex
	running   bool
}

func NewGatewayServer(mgr *AgentManager, bindings *BindingTable, host string, port int) *GatewayServer {
	return &GatewayServer{
		mgr:      mgr,
		bindings: bindings,
		host:     host,
		port:     port,
		upgrader: websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return true }},
		clients:  map[*websocket.Conn]bool{},
	}
}

func (g *GatewayServer) Start() {
	if g.running {
		return
	}
	g.startTime = time.Now()
	g.running = true
	mux := http.NewServeMux()
	mux.HandleFunc("/", g.handle)
	addr := fmt.Sprintf("%s:%d", g.host, g.port)
	g.server = &http.Server{Addr: addr, Handler: mux}
	fmt.Printf("%sGateway started ws://%s%s\n", green, addr, reset)
	_ = g.server.ListenAndServe()
}

func (g *GatewayServer) Stop() {
	if g.server != nil {
		_ = g.server.Close()
	}
	g.running = false
}

func (g *GatewayServer) handle(w http.ResponseWriter, r *http.Request) {
	conn, err := g.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	g.mu.Lock()
	g.clients[conn] = true
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		delete(g.clients, conn)
		g.mu.Unlock()
		_ = conn.Close()
	}()

	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		resp := g.dispatch(data)
		if resp != nil {
			payload, _ := json.Marshal(resp)
			_ = conn.WriteMessage(websocket.TextMessage, payload)
		}
	}
}

func (g *GatewayServer) typingCB(agentID string, typing bool) {
	msg, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"method":  "typing",
		"params": map[string]any{
			"agent_id": agentID,
			"typing":   typing,
		},
	})
	g.mu.Lock()
	defer g.mu.Unlock()
	for conn := range g.clients {
		_ = conn.WriteMessage(websocket.TextMessage, msg)
	}
}

func (g *GatewayServer) dispatch(raw []byte) map[string]any {
	req := map[string]any{}
	if err := json.Unmarshal(raw, &req); err != nil {
		return map[string]any{"jsonrpc": "2.0", "error": map[string]any{"code": -32700, "message": "Parse error"}, "id": nil}
	}
	rid := req["id"]
	method := asString(req["method"])
	params, _ := req["params"].(map[string]any)

	var result any
	var err error
	switch method {
	case "send":
		result, err = g.mSend(params)
	case "bindings.set":
		result, err = g.mBindSet(params)
	case "bindings.list":
		result, err = g.mBindList(params)
	case "sessions.list":
		result, err = g.mSessions(params)
	case "agents.list":
		result, err = g.mAgents(params)
	case "status":
		result, err = g.mStatus(params)
	default:
		return map[string]any{"jsonrpc": "2.0", "error": map[string]any{"code": -32601, "message": "Unknown: " + method}, "id": rid}
	}
	if err != nil {
		return map[string]any{"jsonrpc": "2.0", "error": map[string]any{"code": -32000, "message": err.Error()}, "id": rid}
	}
	return map[string]any{"jsonrpc": "2.0", "result": result, "id": rid}
}

func (g *GatewayServer) mSend(p map[string]any) (map[string]any, error) {
	text := asString(p["text"])
	if text == "" {
		return nil, fmt.Errorf("text is required")
	}
	ch := asStringDefault(p["channel"], "websocket")
	pid := asStringDefault(p["peer_id"], "ws-client")
	aid := asString(p["agent_id"])
	sk := ""
	if aid != "" {
		aid = normalizeAgentID(aid)
		a := g.mgr.GetAgent(aid)
		dmScope := "per-peer"
		if a != nil {
			dmScope = a.DMScope
		}
		sk = buildSessionKey(aid, ch, "", pid, dmScope)
	} else {
		aid, sk = resolveRoute(g.bindings, g.mgr, ch, pid, "", "")
	}
	reply, err := runAgent(g.mgr, aid, sk, text, g.typingCB)
	if err != nil {
		return nil, err
	}
	return map[string]any{"agent_id": aid, "session_key": sk, "reply": reply}, nil
}

func (g *GatewayServer) mBindSet(p map[string]any) (map[string]any, error) {
	b := Binding{
		AgentID:    normalizeAgentID(asString(p["agent_id"])),
		Tier:       asInt(p["tier"]),
		MatchKey:   asStringDefault(p["match_key"], "default"),
		MatchValue: asStringDefault(p["match_value"], "*"),
		Priority:   asInt(p["priority"]),
	}
	if b.Tier == 0 {
		b.Tier = 5
	}
	g.bindings.Add(b)
	return map[string]any{"ok": true, "binding": b.Display()}, nil
}

func (g *GatewayServer) mBindList(p map[string]any) ([]map[string]any, error) {
	items := g.bindings.ListAll()
	out := make([]map[string]any, 0, len(items))
	for _, b := range items {
		out = append(out, map[string]any{
			"agent_id":    b.AgentID,
			"tier":        b.Tier,
			"match_key":   b.MatchKey,
			"match_value": b.MatchValue,
			"priority":    b.Priority,
		})
	}
	return out, nil
}

func (g *GatewayServer) mSessions(p map[string]any) (map[string]int, error) {
	return g.mgr.ListSessions(asString(p["agent_id"])), nil
}

func (g *GatewayServer) mAgents(p map[string]any) ([]map[string]any, error) {
	agents := g.mgr.ListAgents()
	out := make([]map[string]any, 0, len(agents))
	for _, a := range agents {
		out = append(out, map[string]any{
			"id":          a.ID,
			"name":        a.Name,
			"model":       a.EffectiveModel(),
			"dm_scope":    a.DMScope,
			"personality": a.Personality,
		})
	}
	return out, nil
}

func (g *GatewayServer) mStatus(p map[string]any) (map[string]any, error) {
	g.mu.Lock()
	clients := len(g.clients)
	g.mu.Unlock()
	return map[string]any{
		"running":           g.running,
		"uptime_seconds":    time.Since(g.startTime).Round(100 * time.Millisecond).Seconds(),
		"connected_clients": clients,
		"agent_count":       len(g.mgr.ListAgents()),
		"binding_count":     len(g.bindings.ListAll()),
	}, nil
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
	if value == nil {
		return ""
	}
	switch v := value.(type) {
	case string:
		return v
	default:
		return fmt.Sprintf("%v", v)
	}
}

func asStringDefault(value any, fallback string) string {
	text := asString(value)
	if text == "" {
		return fallback
	}
	return text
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

func nowUTC() string {
	return time.Now().UTC().Format("2006-01-02 15:04:05 UTC")
}
