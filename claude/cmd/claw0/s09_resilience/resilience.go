package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"claude/llm"
)

type FailoverReason string

const (
	FailoverRateLimit FailoverReason = "rate_limit"
	FailoverAuth      FailoverReason = "auth"
	FailoverTimeout   FailoverReason = "timeout"
	FailoverBilling   FailoverReason = "billing"
	FailoverOverflow  FailoverReason = "overflow"
	FailoverUnknown   FailoverReason = "unknown"
)

func classifyFailure(err error) FailoverReason {
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "rate") || strings.Contains(msg, "429"):
		return FailoverRateLimit
	case strings.Contains(msg, "auth") || strings.Contains(msg, "401") || strings.Contains(msg, "key"):
		return FailoverAuth
	case strings.Contains(msg, "timeout") || strings.Contains(msg, "timed out"):
		return FailoverTimeout
	case strings.Contains(msg, "billing") || strings.Contains(msg, "quota") || strings.Contains(msg, "402"):
		return FailoverBilling
	case strings.Contains(msg, "context") || strings.Contains(msg, "token") || strings.Contains(msg, "overflow"):
		return FailoverOverflow
	default:
		return FailoverUnknown
	}
}

type AuthProfile struct {
	Name          string
	Provider      string
	APIKey        string
	CooldownUntil time.Time
	FailureReason string
	LastGoodAt    time.Time
}

func NewAuthProfile(name, provider, apiKey string) *AuthProfile {
	return &AuthProfile{Name: name, Provider: provider, APIKey: apiKey}
}

func (p *AuthProfile) Available() bool {
	return time.Now().After(p.CooldownUntil) || time.Now().Equal(p.CooldownUntil)
}

func (p *AuthProfile) CooldownRemaining() time.Duration {
	if p.Available() {
		return 0
	}
	return time.Until(p.CooldownUntil)
}

type ProfileView struct {
	Name          string
	Provider      string
	Status        string
	FailureReason string
	LastGood      string
}

type ProfileManager struct {
	profiles []*AuthProfile
}

func NewProfileManager(profiles []*AuthProfile) *ProfileManager {
	return &ProfileManager{profiles: profiles}
}

func (m *ProfileManager) SelectProfile() *AuthProfile {
	for _, profile := range m.profiles {
		if profile.Available() {
			return profile
		}
	}
	return nil
}

func (m *ProfileManager) MarkFailure(profile *AuthProfile, reason FailoverReason, cooldown time.Duration) {
	profile.CooldownUntil = time.Now().Add(cooldown)
	profile.FailureReason = string(reason)
	printResilience(fmt.Sprintf("Profile '%s' -> cooldown %.0fs (reason: %s)", profile.Name, cooldown.Seconds(), reason))
}

func (m *ProfileManager) MarkSuccess(profile *AuthProfile) {
	profile.FailureReason = ""
	profile.LastGoodAt = time.Now()
}

func (m *ProfileManager) ListProfiles() []ProfileView {
	out := make([]ProfileView, 0, len(m.profiles))
	for _, p := range m.profiles {
		status := "available"
		if remaining := p.CooldownRemaining(); remaining > 0 {
			status = fmt.Sprintf("cooldown (%.0fs)", remaining.Seconds())
		}
		lastGood := "never"
		if !p.LastGoodAt.IsZero() {
			lastGood = p.LastGoodAt.Format("15:04:05")
		}
		out = append(out, ProfileView{
			Name:          p.Name,
			Provider:      p.Provider,
			Status:        status,
			FailureReason: p.FailureReason,
			LastGood:      lastGood,
		})
	}
	return out
}

type ContextGuard struct {
	maxTokens int
}

func NewContextGuard(maxTokens int) *ContextGuard {
	return &ContextGuard{maxTokens: maxTokens}
}

func (g *ContextGuard) estimateTokens(text string) int {
	return len(text) / 4
}

func (g *ContextGuard) estimateMessagesTokens(messages []llm.Message) int {
	total := 0
	for _, msg := range messages {
		switch content := msg.Content.(type) {
		case string:
			total += g.estimateTokens(content)
		case []llm.ContentBlock:
			for _, block := range content {
				switch block.Type {
				case "text":
					total += g.estimateTokens(block.Text)
				case "tool_result":
					total += g.estimateTokens(block.Content)
				case "tool_use":
					raw, _ := json.Marshal(block.Input)
					total += g.estimateTokens(string(raw))
				}
			}
		}
	}
	return total
}

func (g *ContextGuard) TruncateToolResults(messages []llm.Message) []llm.Message {
	maxChars := int(float64(g.maxTokens*4) * 0.3)
	result := make([]llm.Message, 0, len(messages))
	for _, msg := range messages {
		blocks, ok := msg.Content.([]llm.ContentBlock)
		if !ok {
			result = append(result, msg)
			continue
		}
		newBlocks := make([]llm.ContentBlock, 0, len(blocks))
		for _, block := range blocks {
			if block.Type == "tool_result" && len(block.Content) > maxChars {
				originalLen := len(block.Content)
				block.Content = block.Content[:maxChars] +
					fmt.Sprintf("\n\n[... truncated (%d chars total, showing first %d) ...]", originalLen, maxChars)
			}
			newBlocks = append(newBlocks, block)
		}
		result = append(result, llm.Message{Role: msg.Role, Content: newBlocks})
	}
	return result
}

func (g *ContextGuard) CompactHistory(messages []llm.Message, client llm.Client, model string) []llm.Message {
	total := len(messages)
	if total <= 4 {
		return messages
	}
	keepCount := max(4, int(float64(total)*0.2))
	compressCount := max(2, int(float64(total)*0.5))
	if compressCount > total-keepCount {
		compressCount = total - keepCount
	}
	if compressCount < 2 {
		return messages
	}

	oldMessages := messages[:compressCount]
	recentMessages := messages[compressCount:]
	parts := make([]string, 0)
	for _, msg := range oldMessages {
		switch content := msg.Content.(type) {
		case string:
			parts = append(parts, fmt.Sprintf("[%s]: %s", msg.Role, content))
		case []llm.ContentBlock:
			for _, block := range content {
				switch block.Type {
				case "text":
					parts = append(parts, fmt.Sprintf("[%s]: %s", msg.Role, block.Text))
				case "tool_use":
					raw, _ := json.Marshal(block.Input)
					parts = append(parts, fmt.Sprintf("[%s called %s]: %s", msg.Role, block.Name, string(raw)))
				case "tool_result":
					preview := block.Content
					if len(preview) > 500 {
						preview = preview[:500]
					}
					parts = append(parts, "[tool_result]: "+preview)
				}
			}
		}
	}

	summaryPrompt := "Summarize the following conversation concisely, preserving key facts and decisions. Output only the summary, no preamble.\n\n" + strings.Join(parts, "\n")
	resp, err := client.CreateMessage(llm.Request{
		Model:     model,
		MaxTokens: 2048,
		System:    "You are a conversation summarizer. Be concise and factual.",
		Messages:  []llm.Message{llm.UserText(summaryPrompt)},
	})
	if err != nil {
		printWarn(fmt.Sprintf("Summary failed (%v), dropping old messages", err))
		return recentMessages
	}
	summaryText := joinContent(resp.Content)
	printResilience(fmt.Sprintf("Compacted %d messages -> summary (%d chars)", len(oldMessages), len(summaryText)))

	compacted := []llm.Message{
		llm.UserText("[Previous conversation summary]\n" + summaryText),
		llm.AssistantBlocks([]llm.ContentBlock{llm.Text("Understood, I have the context from our previous conversation.")}),
	}
	compacted = append(compacted, recentMessages...)
	return compacted
}

type SimulatedFailure struct {
	pending string
}

var simulatedFailureTemplates = map[string]string{
	"rate_limit": "Error code: 429 -- rate limit exceeded",
	"auth":       "Error code: 401 -- authentication failed, invalid API key",
	"timeout":    "Request timed out after 30s",
	"billing":    "Error code: 402 -- billing quota exceeded",
	"overflow":   "Error: context window token overflow, too many tokens",
	"unknown":    "Error: unexpected internal server error",
}

func NewSimulatedFailure() *SimulatedFailure {
	return &SimulatedFailure{}
}

func (s *SimulatedFailure) Arm(reason string) string {
	if _, ok := simulatedFailureTemplates[reason]; !ok {
		return "Unknown reason '" + reason + "'. Valid: " + strings.Join(s.ValidReasons(), ", ")
	}
	s.pending = reason
	return "Armed: next API call will fail with '" + reason + "'"
}

func (s *SimulatedFailure) CheckAndFire() error {
	if s.pending == "" {
		return nil
	}
	reason := s.pending
	s.pending = ""
	return fmt.Errorf(simulatedFailureTemplates[reason])
}

func (s *SimulatedFailure) IsArmed() bool {
	return s.pending != ""
}

func (s *SimulatedFailure) PendingReason() string {
	return s.pending
}

func (s *SimulatedFailure) ValidReasons() []string {
	return []string{"rate_limit", "auth", "timeout", "billing", "overflow", "unknown"}
}

type RunStats struct {
	TotalAttempts    int
	TotalSuccesses   int
	TotalFailures    int
	TotalCompactions int
	TotalRotations   int
	MaxIterations    int
}

type ResilienceRunner struct {
	profileManager   *ProfileManager
	modelID          string
	fallbackModels   []string
	guard            *ContextGuard
	simulatedFailure *SimulatedFailure
	maxIterations    int
	totalAttempts    int
	totalSuccesses   int
	totalFailures    int
	totalCompactions int
	totalRotations   int
}

func NewResilienceRunner(profileManager *ProfileManager, modelID string, fallbackModels []string, guard *ContextGuard, simulatedFailure *SimulatedFailure) *ResilienceRunner {
	numProfiles := len(profileManager.profiles)
	maxIterations := baseRetry + perProfile*numProfiles
	if maxIterations < 32 {
		maxIterations = 32
	}
	if maxIterations > 160 {
		maxIterations = 160
	}
	return &ResilienceRunner{
		profileManager:   profileManager,
		modelID:          modelID,
		fallbackModels:   fallbackModels,
		guard:            guard,
		simulatedFailure: simulatedFailure,
		maxIterations:    maxIterations,
	}
}

func (r *ResilienceRunner) Run(system string, messages []llm.Message, tools []llm.Tool) (llm.Response, []llm.Message, error) {
	currentMessages := append([]llm.Message(nil), messages...)
	profilesTried := map[string]bool{}

	for range r.profileManager.profiles {
		profile := r.profileManager.SelectProfile()
		if profile == nil {
			printWarn("All profiles on cooldown")
			break
		}
		if profilesTried[profile.Name] {
			break
		}
		profilesTried[profile.Name] = true
		if len(profilesTried) > 1 {
			r.totalRotations++
			printResilience("Rotating to profile '" + profile.Name + "'")
		}
		client, err := r.newClient(profile)
		if err != nil {
			return llm.Response{}, currentMessages, err
		}

		layer2Messages := append([]llm.Message(nil), currentMessages...)
		for compactAttempt := 0; compactAttempt < maxOverflowCompaction; compactAttempt++ {
			r.totalAttempts++
			if r.simulatedFailure != nil {
				if err := r.simulatedFailure.CheckAndFire(); err != nil {
					reason := classifyFailure(err)
					r.totalFailures++
					if reason == FailoverOverflow && compactAttempt < maxOverflowCompaction-1 {
						r.totalCompactions++
						printResilience(fmt.Sprintf("Context overflow (attempt %d/%d), compacting...", compactAttempt+1, maxOverflowCompaction))
						layer2Messages = r.guard.TruncateToolResults(layer2Messages)
						layer2Messages = r.guard.CompactHistory(layer2Messages, client, r.modelID)
						continue
					}
					r.markProfileFailure(profile, reason)
					break
				}
			}

			resp, updated, err := r.runAttempt(client, r.modelID, system, layer2Messages, tools)
			if err == nil {
				r.profileManager.MarkSuccess(profile)
				r.totalSuccesses++
				return resp, updated, nil
			}

			reason := classifyFailure(err)
			r.totalFailures++
			if reason == FailoverOverflow {
				if compactAttempt < maxOverflowCompaction-1 {
					r.totalCompactions++
					printResilience(fmt.Sprintf("Context overflow (attempt %d/%d), compacting...", compactAttempt+1, maxOverflowCompaction))
					layer2Messages = r.guard.TruncateToolResults(layer2Messages)
					layer2Messages = r.guard.CompactHistory(layer2Messages, client, r.modelID)
					continue
				}
				printError(fmt.Sprintf("Overflow not resolved after %d compaction attempts", maxOverflowCompaction))
				r.profileManager.MarkFailure(profile, reason, 10*time.Minute)
				break
			}
			r.markProfileFailure(profile, reason)
			break
		}
	}

	if len(r.fallbackModels) > 0 {
		printResilience("Primary profiles exhausted, trying fallback models...")
		for _, fallbackModel := range r.fallbackModels {
			profile := r.profileManager.SelectProfile()
			if profile == nil {
				for _, p := range r.profileManager.profiles {
					if p.FailureReason == string(FailoverRateLimit) || p.FailureReason == string(FailoverTimeout) {
						p.CooldownUntil = time.Time{}
					}
				}
				profile = r.profileManager.SelectProfile()
			}
			if profile == nil {
				continue
			}
			printResilience(fmt.Sprintf("Fallback: model='%s', profile='%s'", fallbackModel, profile.Name))
			client, err := r.newClient(profile)
			if err != nil {
				continue
			}
			r.totalAttempts++
			if r.simulatedFailure != nil {
				if err := r.simulatedFailure.CheckAndFire(); err != nil {
					r.totalFailures++
					printWarn(fmt.Sprintf("Fallback model '%s' failed: %s -- %v", fallbackModel, classifyFailure(err), err))
					continue
				}
			}
			resp, updated, err := r.runAttempt(client, fallbackModel, system, currentMessages, tools)
			if err == nil {
				r.profileManager.MarkSuccess(profile)
				r.totalSuccesses++
				return resp, updated, nil
			}
			r.totalFailures++
			printWarn(fmt.Sprintf("Fallback model '%s' failed: %s -- %v", fallbackModel, classifyFailure(err), err))
		}
	}

	return llm.Response{}, currentMessages, fmt.Errorf("All profiles and fallback models exhausted. Tried %d profiles, %d fallback models.", len(profilesTried), len(r.fallbackModels))
}

func (r *ResilienceRunner) runAttempt(client llm.Client, model, system string, messages []llm.Message, tools []llm.Tool) (llm.Response, []llm.Message, error) {
	currentMessages := append([]llm.Message(nil), messages...)
	iteration := 0
	for iteration < r.maxIterations {
		iteration++
		response, err := client.CreateMessage(llm.Request{
			Model:     model,
			MaxTokens: 8096,
			System:    system,
			Tools:     tools,
			Messages:  currentMessages,
		})
		if err != nil {
			return llm.Response{}, currentMessages, err
		}
		currentMessages = append(currentMessages, llm.AssistantBlocks(response.Content))
		if response.StopReason == "end_turn" {
			return response, currentMessages, nil
		}
		if response.StopReason == "tool_use" {
			results := make([]llm.ContentBlock, 0)
			for _, block := range response.Content {
				if block.Type != "tool_use" {
					continue
				}
				results = append(results, llm.ToolResult(block.ID, processToolCall(block.Name, block.Input)))
			}
			currentMessages = append(currentMessages, llm.UserBlocks(results))
			continue
		}
		return response, currentMessages, nil
	}
	return llm.Response{}, currentMessages, fmt.Errorf("Tool-use loop exceeded %d iterations", r.maxIterations)
}

func (r *ResilienceRunner) markProfileFailure(profile *AuthProfile, reason FailoverReason) {
	switch reason {
	case FailoverAuth, FailoverBilling:
		r.profileManager.MarkFailure(profile, reason, 5*time.Minute)
	case FailoverRateLimit:
		r.profileManager.MarkFailure(profile, reason, 2*time.Minute)
	case FailoverTimeout:
		r.profileManager.MarkFailure(profile, reason, 1*time.Minute)
	default:
		r.profileManager.MarkFailure(profile, reason, 2*time.Minute)
	}
}

func (r *ResilienceRunner) newClient(profile *AuthProfile) (llm.Client, error) {
	cfg := llm.ConfigFromEnv()
	cfg.Provider = llm.Provider(profile.Provider)
	cfg.APIKey = profile.APIKey
	cfg.Model = r.modelID
	return llm.NewClient(cfg)
}

func (r *ResilienceRunner) GetStats() RunStats {
	return RunStats{
		TotalAttempts:    r.totalAttempts,
		TotalSuccesses:   r.totalSuccesses,
		TotalFailures:    r.totalFailures,
		TotalCompactions: r.totalCompactions,
		TotalRotations:   r.totalRotations,
		MaxIterations:    r.maxIterations,
	}
}

func joinContent(blocks []llm.ContentBlock) string {
	var b strings.Builder
	for _, block := range blocks {
		if block.Type == "text" {
			b.WriteString(block.Text)
		}
	}
	return strings.TrimSpace(b.String())
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}
