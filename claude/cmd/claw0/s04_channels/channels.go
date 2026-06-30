package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

type InboundMessage struct {
	Text      string
	SenderID  string
	Channel   string
	AccountID string
	PeerID    string
	IsGroup   bool
	Media     []map[string]any
	Raw       map[string]any
}

type ChannelAccount struct {
	Channel   string
	AccountID string
	Token     string
	Config    map[string]any
}

func buildSessionKey(channel, accountID, peerID string) string {
	return fmt.Sprintf("agent:main:direct:%s:%s", channel, peerID)
}

type Channel interface {
	Name() string
	Receive() *InboundMessage
	Send(to, text string, kwargs map[string]any) bool
	Close()
}

type CLIChannel struct {
	accountID string
	reader    *bufio.Reader
}

func NewCLIChannel() *CLIChannel {
	return &CLIChannel{
		accountID: "cli-local",
		reader:    bufio.NewReader(os.Stdin),
	}
}

func (c *CLIChannel) Name() string { return "cli" }

func (c *CLIChannel) Receive() *InboundMessage {
	fmt.Print(cyan + bold + "You > " + reset)
	text, err := c.reader.ReadString('\n')
	if err != nil && err != io.EOF {
		return nil
	}
	text = strings.TrimSpace(text)
	if text == "" {
		if err == io.EOF {
			return nil
		}
		return &InboundMessage{}
	}
	return &InboundMessage{
		Text:      text,
		SenderID:  "cli-user",
		Channel:   "cli",
		AccountID: c.accountID,
		PeerID:    "cli-user",
	}
}

func (c *CLIChannel) Send(to, text string, kwargs map[string]any) bool {
	printAssistant(text, "cli")
	return true
}

func (c *CLIChannel) Close() {}

func saveOffset(path string, offset int) {
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	_ = os.WriteFile(path, []byte(fmt.Sprintf("%d", offset)), 0o644)
}

func loadOffset(path string) int {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	var offset int
	if _, err := fmt.Sscanf(strings.TrimSpace(string(data)), "%d", &offset); err != nil {
		return 0
	}
	return offset
}

type TelegramChannel struct {
	accountID    string
	baseURL      string
	client       *http.Client
	allowedChats map[string]bool
	offsetPath   string
	offset       int
	seen         map[int]bool
}

func NewTelegramChannel(account ChannelAccount) *TelegramChannel {
	raw := asString(account.Config["allowed_chats"])
	allowed := map[string]bool{}
	if raw != "" {
		for _, part := range strings.Split(raw, ",") {
			part = strings.TrimSpace(part)
			if part != "" {
				allowed[part] = true
			}
		}
	}
	offsetPath := filepath.Join(stateDir, "telegram", "offset-"+account.AccountID+".txt")
	return &TelegramChannel{
		accountID:    account.AccountID,
		baseURL:      "https://api.telegram.org/bot" + account.Token,
		client:       &http.Client{Timeout: 35 * time.Second},
		allowedChats: allowed,
		offsetPath:   offsetPath,
		offset:       loadOffset(offsetPath),
		seen:         map[int]bool{},
	}
}

func (t *TelegramChannel) Name() string { return "telegram" }

func (t *TelegramChannel) api(method string, params map[string]any) any {
	body, _ := json.Marshal(params)
	req, err := http.NewRequest(http.MethodPost, t.baseURL+"/"+method, bytes.NewReader(body))
	if err != nil {
		fmt.Printf("  %s[telegram] %s: %v%s\n", red, method, err, reset)
		return nil
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := t.client.Do(req)
	if err != nil {
		fmt.Printf("  %s[telegram] %s: %v%s\n", red, method, err, reset)
		return nil
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	payload := map[string]any{}
	if err := json.Unmarshal(data, &payload); err != nil {
		fmt.Printf("  %s[telegram] %s: %v%s\n", red, method, err, reset)
		return nil
	}
	if !asBool(payload["ok"]) {
		fmt.Printf("  %s[telegram] %s: %s%s\n", red, method, asString(payload["description"]), reset)
		return nil
	}
	return payload["result"]
}

func (t *TelegramChannel) SendTyping(chatID string) {
	_ = t.api("sendChatAction", map[string]any{
		"chat_id": chatID,
		"action":  "typing",
	})
}

func (t *TelegramChannel) Poll() []InboundMessage {
	result := t.api("getUpdates", map[string]any{
		"offset":          t.offset,
		"timeout":         30,
		"allowed_updates": []string{"message"},
	})
	items, ok := result.([]any)
	if !ok {
		return nil
	}
	ready := make([]InboundMessage, 0)
	for _, raw := range items {
		update, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		uid := asInt(update["update_id"])
		if uid >= t.offset {
			t.offset = uid + 1
			saveOffset(t.offsetPath, t.offset)
		}
		if t.seen[uid] {
			continue
		}
		t.seen[uid] = true
		if len(t.seen) > 5000 {
			t.seen = map[int]bool{}
		}
		msg, _ := update["message"].(map[string]any)
		if msg == nil {
			continue
		}
		inbound := t.parse(msg, update)
		if inbound == nil {
			continue
		}
		if len(t.allowedChats) > 0 && !t.allowedChats[inbound.PeerID] {
			continue
		}
		ready = append(ready, *inbound)
	}
	return ready
}

func (t *TelegramChannel) parse(msg map[string]any, rawUpdate map[string]any) *InboundMessage {
	chat, _ := msg["chat"].(map[string]any)
	from, _ := msg["from"].(map[string]any)
	chatType := asString(chat["type"])
	chatID := fmt.Sprintf("%v", chat["id"])
	userID := fmt.Sprintf("%v", from["id"])
	text := asString(msg["text"])
	if text == "" {
		text = asString(msg["caption"])
	}
	if text == "" {
		return nil
	}
	threadID := asInt(msg["message_thread_id"])
	isForum := asBool(chat["is_forum"])
	isGroup := chatType == "group" || chatType == "supergroup"
	peerID := ""
	if chatType == "private" {
		peerID = userID
	} else if isGroup && isForum && threadID != 0 {
		peerID = fmt.Sprintf("%s:topic:%d", chatID, threadID)
	} else {
		peerID = chatID
	}
	return &InboundMessage{
		Text:      text,
		SenderID:  userID,
		Channel:   "telegram",
		AccountID: t.accountID,
		PeerID:    peerID,
		IsGroup:   isGroup,
		Raw:       rawUpdate,
	}
}

func (t *TelegramChannel) Receive() *InboundMessage {
	msgs := t.Poll()
	if len(msgs) == 0 {
		return nil
	}
	return &msgs[0]
}

func (t *TelegramChannel) chunk(text string) []string {
	const maxMsgLen = 4096
	if len(text) <= maxMsgLen {
		return []string{text}
	}
	chunks := make([]string, 0)
	for len(text) > 0 {
		if len(text) <= maxMsgLen {
			chunks = append(chunks, text)
			break
		}
		cut := strings.LastIndex(text[:maxMsgLen], "\n")
		if cut <= 0 {
			cut = maxMsgLen
		}
		chunks = append(chunks, text[:cut])
		text = strings.TrimLeft(text[cut:], "\n")
	}
	return chunks
}

func (t *TelegramChannel) Send(to, text string, kwargs map[string]any) bool {
	chatID := to
	var threadID any
	if strings.Contains(to, ":topic:") {
		parts := strings.SplitN(to, ":topic:", 2)
		chatID = parts[0]
		threadID = asInt(parts[1])
	}
	ok := true
	for _, chunk := range t.chunk(text) {
		result := t.api("sendMessage", map[string]any{
			"chat_id":           chatID,
			"text":              chunk,
			"message_thread_id": threadID,
		})
		if result == nil {
			ok = false
		}
	}
	return ok
}

func (t *TelegramChannel) Close() {}

type FeishuChannel struct {
	accountID      string
	appID          string
	appSecret      string
	encryptKey     string
	botOpenID      string
	apiBase        string
	tenantToken    string
	tokenExpiresAt time.Time
	client         *http.Client
}

func NewFeishuChannel(account ChannelAccount) *FeishuChannel {
	apiBase := "https://open.feishu.cn/open-apis"
	if asBool(account.Config["is_lark"]) {
		apiBase = "https://open.larksuite.com/open-apis"
	}
	return &FeishuChannel{
		accountID:  account.AccountID,
		appID:      asString(account.Config["app_id"]),
		appSecret:  asString(account.Config["app_secret"]),
		encryptKey: asString(account.Config["encrypt_key"]),
		botOpenID:  asString(account.Config["bot_open_id"]),
		apiBase:    apiBase,
		client:     &http.Client{Timeout: 15 * time.Second},
	}
}

func (f *FeishuChannel) Name() string { return "feishu" }

func (f *FeishuChannel) refreshToken() string {
	if f.tenantToken != "" && time.Now().Before(f.tokenExpiresAt) {
		return f.tenantToken
	}
	body, _ := json.Marshal(map[string]any{
		"app_id":     f.appID,
		"app_secret": f.appSecret,
	})
	req, _ := http.NewRequest(http.MethodPost, f.apiBase+"/auth/v3/tenant_access_token/internal", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := f.client.Do(req)
	if err != nil {
		fmt.Printf("  %s[feishu] Token error: %v%s\n", red, err, reset)
		return ""
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	payload := map[string]any{}
	if err := json.Unmarshal(data, &payload); err != nil {
		fmt.Printf("  %s[feishu] Token error: %v%s\n", red, err, reset)
		return ""
	}
	if asInt(payload["code"]) != 0 {
		fmt.Printf("  %s[feishu] Token error: %s%s\n", red, asString(payload["msg"]), reset)
		return ""
	}
	f.tenantToken = asString(payload["tenant_access_token"])
	expire := asInt(payload["expire"])
	if expire == 0 {
		expire = 7200
	}
	f.tokenExpiresAt = time.Now().Add(time.Duration(expire-300) * time.Second)
	return f.tenantToken
}

func (f *FeishuChannel) Receive() *InboundMessage { return nil }

func (f *FeishuChannel) Send(to, text string, kwargs map[string]any) bool {
	token := f.refreshToken()
	if token == "" {
		return false
	}
	body, _ := json.Marshal(map[string]any{
		"receive_id": to,
		"msg_type":   "text",
		"content":    fmt.Sprintf("{\"text\":%q}", text),
	})
	req, _ := http.NewRequest(http.MethodPost, f.apiBase+"/im/v1/messages?receive_id_type=chat_id", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := f.client.Do(req)
	if err != nil {
		fmt.Printf("  %s[feishu] Send: %v%s\n", red, err, reset)
		return false
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	payload := map[string]any{}
	if err := json.Unmarshal(data, &payload); err != nil {
		fmt.Printf("  %s[feishu] Send: %v%s\n", red, err, reset)
		return false
	}
	if asInt(payload["code"]) != 0 {
		fmt.Printf("  %s[feishu] Send: %s%s\n", red, asString(payload["msg"]), reset)
		return false
	}
	return true
}

func (f *FeishuChannel) Close() {}

type ChannelManager struct {
	channels map[string]Channel
	accounts []ChannelAccount
}

func NewChannelManager() *ChannelManager {
	return &ChannelManager{channels: map[string]Channel{}}
}

func (m *ChannelManager) Register(channel Channel) {
	m.channels[channel.Name()] = channel
	printChannel("  [+] Channel registered: " + channel.Name())
}

func (m *ChannelManager) ListChannels() []string {
	names := make([]string, 0, len(m.channels))
	for name := range m.channels {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func (m *ChannelManager) Get(name string) Channel {
	return m.channels[name]
}

func (m *ChannelManager) CloseAll() {
	for _, ch := range m.channels {
		ch.Close()
	}
}

func telegramPollLoop(ctx context.Context, tg *TelegramChannel, queue *[]InboundMessage, lock *sync.Mutex) {
	printChannel("  [telegram] Polling started for " + tg.accountID)
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		msgs := tg.Poll()
		if len(msgs) > 0 {
			lock.Lock()
			*queue = append(*queue, msgs...)
			lock.Unlock()
		}
	}
}
