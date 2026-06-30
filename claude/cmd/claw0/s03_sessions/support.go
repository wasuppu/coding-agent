package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"claude/llm"
)

type SessionMeta struct {
	Label        string `json:"label"`
	CreatedAt    string `json:"created_at"`
	LastActive   string `json:"last_active"`
	MessageCount int    `json:"message_count"`
}

type SessionItem struct {
	ID   string
	Meta SessionMeta
}

type SessionStore struct {
	agentID          string
	baseDir          string
	indexPath        string
	index            map[string]SessionMeta
	currentSessionID string
}

func NewSessionStore(agentID string) *SessionStore {
	baseDir := filepath.Join(workspaceDir, ".sessions", "agents", agentID, "sessions")
	_ = os.MkdirAll(baseDir, 0o755)
	store := &SessionStore{
		agentID:   agentID,
		baseDir:   baseDir,
		indexPath: filepath.Join(filepath.Dir(baseDir), "sessions.json"),
	}
	store.index = store.loadIndex()
	return store
}

func (s *SessionStore) loadIndex() map[string]SessionMeta {
	data, err := os.ReadFile(s.indexPath)
	if err != nil {
		return map[string]SessionMeta{}
	}
	index := map[string]SessionMeta{}
	if err := json.Unmarshal(data, &index); err != nil {
		return map[string]SessionMeta{}
	}
	return index
}

func (s *SessionStore) saveIndex() {
	data, _ := json.MarshalIndent(s.index, "", "  ")
	_ = os.WriteFile(s.indexPath, data, 0o644)
}

func (s *SessionStore) sessionPath(sessionID string) string {
	return filepath.Join(s.baseDir, sessionID+".jsonl")
}

func (s *SessionStore) CreateSession(label string) string {
	sessionID := randomID(12)
	now := time.Now().UTC().Format(time.RFC3339)
	s.index[sessionID] = SessionMeta{
		Label:        label,
		CreatedAt:    now,
		LastActive:   now,
		MessageCount: 0,
	}
	s.saveIndex()
	file, _ := os.Create(s.sessionPath(sessionID))
	_ = file.Close()
	s.currentSessionID = sessionID
	return sessionID
}

func (s *SessionStore) LoadSession(sessionID string) []llm.Message {
	path := s.sessionPath(sessionID)
	if _, err := os.Stat(path); err != nil {
		return []llm.Message{}
	}
	s.currentSessionID = sessionID
	return s.rebuildHistory(path)
}

func (s *SessionStore) SaveTurn(role string, content any) {
	if s.currentSessionID == "" {
		return
	}
	s.AppendTranscript(s.currentSessionID, map[string]any{
		"type":    role,
		"content": content,
		"ts":      float64(time.Now().UnixNano()) / 1e9,
	})
}

func (s *SessionStore) SaveToolResult(toolUseID, name string, toolInput map[string]any, result string) {
	if s.currentSessionID == "" {
		return
	}
	ts := float64(time.Now().UnixNano()) / 1e9
	s.AppendTranscript(s.currentSessionID, map[string]any{
		"type":        "tool_use",
		"tool_use_id": toolUseID,
		"name":        name,
		"input":       toolInput,
		"ts":          ts,
	})
	s.AppendTranscript(s.currentSessionID, map[string]any{
		"type":        "tool_result",
		"tool_use_id": toolUseID,
		"content":     result,
		"ts":          ts,
	})
}

func (s *SessionStore) AppendTranscript(sessionID string, record map[string]any) {
	path := s.sessionPath(sessionID)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	defer file.Close()
	data, _ := json.Marshal(record)
	_, _ = file.Write(append(data, '\n'))
	if meta, ok := s.index[sessionID]; ok {
		meta.LastActive = time.Now().UTC().Format(time.RFC3339)
		meta.MessageCount++
		s.index[sessionID] = meta
		s.saveIndex()
	}
}

func mapsToBlocks(items []any) []llm.ContentBlock {
	blocks := make([]llm.ContentBlock, 0, len(items))
	for _, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		switch asString(item["type"]) {
		case "text":
			blocks = append(blocks, llm.Text(asString(item["text"])))
		case "tool_use":
			blocks = append(blocks, llm.ToolUse(asString(item["id"]), asString(item["name"]), asMap(item["input"])))
		case "tool_result":
			blocks = append(blocks, llm.ToolResult(asString(item["tool_use_id"]), asString(item["content"])))
		}
	}
	return blocks
}

func (s *SessionStore) rebuildHistory(path string) []llm.Message {
	data, err := os.ReadFile(path)
	if err != nil {
		return []llm.Message{}
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	messages := make([]llm.Message, 0)
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		record := map[string]any{}
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			continue
		}
		switch asString(record["type"]) {
		case "user":
			messages = append(messages, llm.Message{
				Role:    "user",
				Content: record["content"],
			})
		case "assistant":
			switch content := record["content"].(type) {
			case string:
				messages = append(messages, llm.AssistantBlocks([]llm.ContentBlock{llm.Text(content)}))
			case []any:
				messages = append(messages, llm.AssistantBlocks(mapsToBlocks(content)))
			default:
				messages = append(messages, llm.AssistantBlocks([]llm.ContentBlock{}))
			}
		case "tool_use":
			block := llm.ToolUse(asString(record["tool_use_id"]), asString(record["name"]), asMap(record["input"]))
			if len(messages) > 0 && messages[len(messages)-1].Role == "assistant" {
				if blocks, ok := messages[len(messages)-1].Content.([]llm.ContentBlock); ok {
					blocks = append(blocks, block)
					messages[len(messages)-1].Content = blocks
				}
			} else {
				messages = append(messages, llm.AssistantBlocks([]llm.ContentBlock{block}))
			}
		case "tool_result":
			resultBlock := llm.ToolResult(asString(record["tool_use_id"]), asString(record["content"]))
			if len(messages) > 0 && messages[len(messages)-1].Role == "user" {
				if blocks, ok := messages[len(messages)-1].Content.([]llm.ContentBlock); ok && len(blocks) > 0 && blocks[0].Type == "tool_result" {
					blocks = append(blocks, resultBlock)
					messages[len(messages)-1].Content = blocks
					continue
				}
			}
			messages = append(messages, llm.UserBlocks([]llm.ContentBlock{resultBlock}))
		}
	}
	return messages
}

func (s *SessionStore) ListSessions() []SessionItem {
	items := make([]SessionItem, 0, len(s.index))
	for id, meta := range s.index {
		items = append(items, SessionItem{ID: id, Meta: meta})
	}
	slices.SortFunc(items, func(a, b SessionItem) int {
		if a.Meta.LastActive > b.Meta.LastActive {
			return -1
		}
		if a.Meta.LastActive < b.Meta.LastActive {
			return 1
		}
		return 0
	})
	return items
}

func serializeMessagesForSummary(messages []llm.Message) string {
	parts := make([]string, 0)
	for _, msg := range messages {
		switch content := msg.Content.(type) {
		case string:
			parts = append(parts, fmt.Sprintf("[%s]: %s", msg.Role, content))
		case []llm.ContentBlock:
			for _, block := range content {
				switch block.Type {
				case "text":
					parts = append(parts, fmt.Sprintf("[%s]: %s", msg.Role, block.Text))
				case "tool_use":
					data, _ := json.Marshal(block.Input)
					parts = append(parts, fmt.Sprintf("[%s called %s]: %s", msg.Role, block.Name, string(data)))
				case "tool_result":
					preview := truncate(block.Content, 500)
					parts = append(parts, "[tool_result]: "+preview)
				}
			}
		}
	}
	return strings.Join(parts, "\n")
}

type ContextGuard struct {
	maxTokens int
}

func NewContextGuard(maxTokens int) *ContextGuard {
	return &ContextGuard{maxTokens: maxTokens}
}

func (g *ContextGuard) EstimateTokens(text string) int {
	return len(text) / 4
}

func (g *ContextGuard) EstimateMessagesTokens(messages []llm.Message) int {
	total := 0
	for _, msg := range messages {
		switch content := msg.Content.(type) {
		case string:
			total += g.EstimateTokens(content)
		case []llm.ContentBlock:
			for _, block := range content {
				switch block.Type {
				case "text":
					total += g.EstimateTokens(block.Text)
				case "tool_result":
					total += g.EstimateTokens(block.Content)
				case "tool_use":
					data, _ := json.Marshal(block.Input)
					total += g.EstimateTokens(string(data))
				}
			}
		}
	}
	return total
}

func (g *ContextGuard) TruncateToolResult(result string, maxFraction float64) string {
	maxChars := int(float64(g.maxTokens*4) * maxFraction)
	if len(result) <= maxChars {
		return result
	}
	cut := strings.LastIndex(result[:maxChars], "\n")
	if cut <= 0 {
		cut = maxChars
	}
	head := result[:cut]
	return head + fmt.Sprintf("\n\n[... truncated (%d chars total, showing first %d) ...]", len(result), len(head))
}

func (g *ContextGuard) CompactHistory(client llm.Client, model string, messages []llm.Message) []llm.Message {
	total := len(messages)
	if total <= 4 {
		return messages
	}
	keepCount := maxInt(4, int(float64(total)*0.2))
	compressCount := min(maxInt(2, int(float64(total)*0.5)), total-keepCount)
	if compressCount < 2 {
		return messages
	}
	oldMessages := messages[:compressCount]
	recentMessages := messages[compressCount:]
	oldText := serializeMessagesForSummary(oldMessages)
	summaryPrompt := "Summarize the following conversation concisely, preserving key facts and decisions. Output only the summary, no preamble.\n\n" + oldText
	resp, err := client.CreateMessage(llm.Request{
		Model:     model,
		System:    "You are a conversation summarizer. Be concise and factual.",
		Messages:  []llm.Message{llm.UserText(summaryPrompt)},
		MaxTokens: 2048,
	})
	if err != nil {
		printWarn("  [compact] Summary failed (" + err.Error() + "), dropping old messages")
		return recentMessages
	}
	summaryText := joinText(resp.Content)
	printSession(fmt.Sprintf("  [compact] %d messages -> summary (%d chars)", len(oldMessages), len(summaryText)))
	compacted := []llm.Message{
		llm.UserText("[Previous conversation summary]\n" + summaryText),
		llm.AssistantBlocks([]llm.ContentBlock{llm.Text("Understood, I have the context from our previous conversation.")}),
	}
	compacted = append(compacted, recentMessages...)
	return compacted
}

func (g *ContextGuard) truncateLargeToolResults(messages []llm.Message) []llm.Message {
	out := make([]llm.Message, 0, len(messages))
	for _, msg := range messages {
		blocks, ok := msg.Content.([]llm.ContentBlock)
		if !ok {
			out = append(out, msg)
			continue
		}
		newBlocks := make([]llm.ContentBlock, 0, len(blocks))
		for _, block := range blocks {
			if block.Type == "tool_result" {
				block.Content = g.TruncateToolResult(block.Content, 0.3)
			}
			newBlocks = append(newBlocks, block)
		}
		out = append(out, llm.Message{Role: msg.Role, Content: newBlocks})
	}
	return out
}

func (g *ContextGuard) GuardAPICall(client llm.Client, model, system string, messages []llm.Message, tools []llm.Tool) (llm.Response, []llm.Message, error) {
	currentMessages := messages
	for attempt := 0; attempt <= 2; attempt++ {
		resp, err := client.CreateMessage(llm.Request{
			Model:     model,
			System:    system,
			Messages:  currentMessages,
			Tools:     tools,
			MaxTokens: 8096,
		})
		if err == nil {
			return resp, currentMessages, nil
		}
		errText := strings.ToLower(err.Error())
		isOverflow := strings.Contains(errText, "context") || strings.Contains(errText, "token")
		if !isOverflow || attempt >= 2 {
			return llm.Response{}, currentMessages, err
		}
		switch attempt {
		case 0:
			printWarn("  [guard] Context overflow detected, truncating large tool results...")
			currentMessages = g.truncateLargeToolResults(currentMessages)
		case 1:
			printWarn("  [guard] Still overflowing, compacting conversation history...")
			currentMessages = g.CompactHistory(client, model, currentMessages)
		}
	}
	return llm.Response{}, currentMessages, fmt.Errorf("guard_api_call: exhausted retries")
}

func handleREPLCommand(client llm.Client, command string, store *SessionStore, guard *ContextGuard, messages []llm.Message) (bool, []llm.Message) {
	parts := strings.SplitN(strings.TrimSpace(command), " ", 2)
	cmd := strings.ToLower(parts[0])
	arg := ""
	if len(parts) == 2 {
		arg = parts[1]
	}

	switch cmd {
	case "/new":
		label := arg
		sid := store.CreateSession(label)
		if label != "" {
			printSession(fmt.Sprintf("  Created new session: %s (%s)", sid, label))
		} else {
			printSession("  Created new session: " + sid)
		}
		return true, []llm.Message{}
	case "/list":
		sessions := store.ListSessions()
		if len(sessions) == 0 {
			printInfo("  No sessions found.")
			return true, messages
		}
		printInfo("  Sessions:")
		for _, item := range sessions {
			active := ""
			if item.ID == store.currentSessionID {
				active = " <-- current"
			}
			label := ""
			if item.Meta.Label != "" {
				label = " (" + item.Meta.Label + ")"
			}
			last := item.Meta.LastActive
			if len(last) > 19 {
				last = last[:19]
			}
			printInfo(fmt.Sprintf("    %s%s  msgs=%d  last=%s%s", item.ID, label, item.Meta.MessageCount, last, active))
		}
		return true, messages
	case "/switch":
		if arg == "" {
			printWarn("  Usage: /switch <session_id>")
			return true, messages
		}
		matched := make([]string, 0)
		for id := range store.index {
			if strings.HasPrefix(id, strings.TrimSpace(arg)) {
				matched = append(matched, id)
			}
		}
		if len(matched) == 0 {
			printWarn("  Session not found: " + strings.TrimSpace(arg))
			return true, messages
		}
		if len(matched) > 1 {
			slices.Sort(matched)
			printWarn("  Ambiguous prefix, matches: " + strings.Join(matched, ", "))
			return true, messages
		}
		newMessages := store.LoadSession(matched[0])
		printSession(fmt.Sprintf("  Switched to session: %s (%d messages)", matched[0], len(newMessages)))
		return true, newMessages
	case "/context":
		estimated := guard.EstimateMessagesTokens(messages)
		pct := (float64(estimated) / float64(guard.maxTokens)) * 100
		barLen := 30
		filled := int(float64(barLen) * minFloat(pct, 100) / 100)
		bar := strings.Repeat("#", filled) + strings.Repeat("-", barLen-filled)
		color := green
		if pct >= 80 {
			color = red
		} else if pct >= 50 {
			color = yellow
		}
		printInfo(fmt.Sprintf("  Context usage: ~%d / %d tokens", estimated, guard.maxTokens))
		fmt.Printf("  %s[%s] %.1f%%%s\n", color, bar, pct, reset)
		printInfo(fmt.Sprintf("  Messages: %d", len(messages)))
		return true, messages
	case "/compact":
		if len(messages) <= 4 {
			printInfo("  Too few messages to compact (need > 4).")
			return true, messages
		}
		printSession("  Compacting history...")
		newMessages := guard.CompactHistory(client, modelID, messages)
		printSession(fmt.Sprintf("  %d -> %d messages", len(messages), len(newMessages)))
		return true, newMessages
	case "/help":
		printInfo("  Commands:")
		printInfo("    /new [label]       Create a new session")
		printInfo("    /list              List all sessions")
		printInfo("    /switch <id>       Switch to a session (prefix match)")
		printInfo("    /context           Show context token usage")
		printInfo("    /compact           Manually compact conversation history")
		printInfo("    /help              Show this help")
		printInfo("    quit / exit        Exit the REPL")
		return true, messages
	default:
		return false, messages
	}
}

func safePath(raw string) (string, error) {
	target := filepath.Clean(filepath.Join(workspaceDir, raw))
	root := filepath.Clean(workspaceDir)
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return "", err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("Path traversal blocked: %s", raw)
	}
	return target, nil
}

func mustGetwd() string {
	wd, err := os.Getwd()
	if err != nil {
		panic(err)
	}
	return filepath.Clean(wd)
}

func truncate(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return text[:limit]
}

func randomID(n int) string {
	const alphabet = "0123456789abcdef"
	buf := make([]byte, n)
	if _, err := os.ReadFile("/dev/urandom"); err == nil {
	}
	_, _ = time.Now().UTC().MarshalText()
	for i := range buf {
		buf[i] = alphabet[int(time.Now().UnixNano()+int64(i))%len(alphabet)]
	}
	return string(buf)
}

func asString(value any) string {
	text, _ := value.(string)
	return text
}

func asMap(value any) map[string]any {
	out, _ := value.(map[string]any)
	if out == nil {
		return map[string]any{}
	}
	return out
}

func minFloat(a, b float64) float64 {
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
