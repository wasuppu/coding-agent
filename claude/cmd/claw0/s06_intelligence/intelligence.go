package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

type BootstrapLoader struct {
	workspaceDir string
}

func NewBootstrapLoader(workspaceDir string) *BootstrapLoader {
	return &BootstrapLoader{workspaceDir: workspaceDir}
}

func (b *BootstrapLoader) LoadFile(name string) string {
	path := filepath.Join(b.workspaceDir, name)
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(data)
}

func (b *BootstrapLoader) TruncateFile(content string, maxChars int) string {
	if maxChars <= 0 {
		maxChars = maxFileChars
	}
	if len(content) <= maxChars {
		return content
	}
	cut := strings.LastIndex(content[:maxChars], "\n")
	if cut <= 0 {
		cut = maxChars
	}
	return content[:cut] + fmt.Sprintf("\n\n[... truncated (%d chars total, showing first %d) ...]", len(content), cut)
}

func (b *BootstrapLoader) LoadAll(mode string) map[string]string {
	if mode == "none" {
		return map[string]string{}
	}
	names := bootstrapFiles
	if mode == "minimal" {
		names = []string{"AGENTS.md", "TOOLS.md"}
	}
	out := map[string]string{}
	total := 0
	for _, name := range names {
		raw := b.LoadFile(name)
		if raw == "" {
			continue
		}
		truncated := b.TruncateFile(raw, maxFileChars)
		if total+len(truncated) > maxTotalChars {
			remaining := maxTotalChars - total
			if remaining > 0 {
				truncated = b.TruncateFile(raw, remaining)
			} else {
				break
			}
		}
		out[name] = truncated
		total += len(truncated)
	}
	return out
}

func loadSoul(workspaceDir string) string {
	path := filepath.Join(workspaceDir, "SOUL.md")
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

type Skill struct {
	Name        string
	Description string
	Invocation  string
	Body        string
	Path        string
}

type SkillsManager struct {
	workspaceDir string
	skills       []Skill
}

func NewSkillsManager(workspaceDir string) *SkillsManager {
	return &SkillsManager{workspaceDir: workspaceDir}
}

func (s *SkillsManager) parseFrontmatter(text string) map[string]string {
	meta := map[string]string{}
	if !strings.HasPrefix(text, "---") {
		return meta
	}
	parts := strings.SplitN(text, "---", 3)
	if len(parts) < 3 {
		return meta
	}
	for _, line := range strings.Split(strings.TrimSpace(parts[1]), "\n") {
		if !strings.Contains(line, ":") {
			continue
		}
		items := strings.SplitN(line, ":", 2)
		meta[strings.TrimSpace(items[0])] = strings.TrimSpace(items[1])
	}
	return meta
}

func (s *SkillsManager) scanDir(base string) []Skill {
	found := []Skill{}
	info, err := os.Stat(base)
	if err != nil || !info.IsDir() {
		return found
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		return found
	}
	for _, child := range entries {
		if !child.IsDir() {
			continue
		}
		skillPath := filepath.Join(base, child.Name(), "SKILL.md")
		data, err := os.ReadFile(skillPath)
		if err != nil {
			continue
		}
		content := string(data)
		meta := s.parseFrontmatter(content)
		if meta["name"] == "" {
			continue
		}
		body := ""
		if strings.HasPrefix(content, "---") {
			parts := strings.SplitN(content, "---", 3)
			if len(parts) >= 3 {
				body = strings.TrimSpace(parts[2])
			}
		}
		found = append(found, Skill{
			Name:        meta["name"],
			Description: meta["description"],
			Invocation:  meta["invocation"],
			Body:        body,
			Path:        filepath.Join(base, child.Name()),
		})
	}
	return found
}

func (s *SkillsManager) Discover(extraDirs []string) {
	scanOrder := []string{}
	scanOrder = append(scanOrder, extraDirs...)
	scanOrder = append(scanOrder,
		filepath.Join(s.workspaceDir, "skills"),
		filepath.Join(s.workspaceDir, ".skills"),
		filepath.Join(s.workspaceDir, ".agents", "skills"),
		filepath.Join(projectDir, ".agents", "skills"),
		filepath.Join(projectDir, "skills"),
	)
	seen := map[string]Skill{}
	for _, dir := range scanOrder {
		for _, skill := range s.scanDir(dir) {
			seen[skill.Name] = skill
		}
	}
	s.skills = []Skill{}
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	sortStrings(names)
	for _, name := range names {
		s.skills = append(s.skills, seen[name])
		if len(s.skills) >= maxSkills {
			break
		}
	}
}

func (s *SkillsManager) FormatPromptBlock() string {
	if len(s.skills) == 0 {
		return ""
	}
	lines := []string{"## Available Skills", ""}
	total := 0
	for _, skill := range s.skills {
		block := fmt.Sprintf("### Skill: %s\nDescription: %s\nInvocation: %s\n", skill.Name, skill.Description, skill.Invocation)
		if skill.Body != "" {
			block += "\n" + skill.Body + "\n"
		}
		block += "\n"
		if total+len(block) > maxSkillsPrompt {
			lines = append(lines, "(... more skills truncated)")
			break
		}
		lines = append(lines, block)
		total += len(block)
	}
	return joinLines(lines)
}

type MemoryChunk struct {
	Path string
	Text string
}

type SearchResult struct {
	Path    string
	Score   float64
	Snippet string
}

type ScoredChunk struct {
	Chunk MemoryChunk
	Score float64
}

type MemoryStats struct {
	EvergreenChars int
	DailyFiles     int
	DailyEntries   int
}

type MemoryStore struct {
	workspaceDir string
	memoryDir    string
}

func NewMemoryStore(workspaceDir string) *MemoryStore {
	memoryDir := filepath.Join(workspaceDir, "memory", "daily")
	_ = os.MkdirAll(memoryDir, 0o755)
	return &MemoryStore{workspaceDir: workspaceDir, memoryDir: memoryDir}
}

func (m *MemoryStore) WriteMemory(content, category string) string {
	today := time.Now().UTC().Format("2006-01-02")
	path := filepath.Join(m.memoryDir, today+".jsonl")
	entry := map[string]any{
		"ts":       time.Now().UTC().Format(time.RFC3339),
		"category": category,
		"content":  content,
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return "Error writing memory: " + err.Error()
	}
	defer file.Close()
	data, _ := json.Marshal(entry)
	if _, err := file.Write(append(data, '\n')); err != nil {
		return "Error writing memory: " + err.Error()
	}
	return fmt.Sprintf("Memory saved to %s (%s)", today+".jsonl", category)
}

func (m *MemoryStore) LoadEvergreen() string {
	path := filepath.Join(m.workspaceDir, "MEMORY.md")
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func (m *MemoryStore) loadAllChunks() []MemoryChunk {
	chunks := []MemoryChunk{}
	evergreen := m.LoadEvergreen()
	if evergreen != "" {
		for _, para := range strings.Split(evergreen, "\n\n") {
			para = strings.TrimSpace(para)
			if para != "" {
				chunks = append(chunks, MemoryChunk{Path: "MEMORY.md", Text: para})
			}
		}
	}
	files, _ := filepath.Glob(filepath.Join(m.memoryDir, "*.jsonl"))
	sortStrings(files)
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			entry := map[string]any{}
			if err := json.Unmarshal([]byte(line), &entry); err != nil {
				continue
			}
			text := asString(entry["content"])
			if text == "" {
				continue
			}
			label := filepath.Base(file)
			if cat := asString(entry["category"]); cat != "" {
				label += " [" + cat + "]"
			}
			chunks = append(chunks, MemoryChunk{Path: label, Text: text})
		}
	}
	return chunks
}

var tokenRE = regexp.MustCompile(`[a-z0-9\u4e00-\u9fff]+`)

func tokenize(text string) []string {
	matches := tokenRE.FindAllString(strings.ToLower(text), -1)
	out := make([]string, 0, len(matches))
	for _, t := range matches {
		if len(t) > 1 || isCJK(t) {
			out = append(out, t)
		}
	}
	return out
}

func isCJK(token string) bool {
	if len(token) == 0 {
		return false
	}
	r := []rune(token)[0]
	return r >= '\u4e00' && r <= '\u9fff'
}

func tfidfVectors(chunks [][]string) (map[string]int, int) {
	df := map[string]int{}
	for _, tokens := range chunks {
		seen := map[string]bool{}
		for _, t := range tokens {
			if !seen[t] {
				seen[t] = true
				df[t]++
			}
		}
	}
	return df, len(chunks)
}

func tfidf(tokens []string, df map[string]int, n int) map[string]float64 {
	tf := map[string]int{}
	for _, t := range tokens {
		tf[t]++
	}
	out := map[string]float64{}
	for t, c := range tf {
		out[t] = float64(c) * (math.Log(float64(n+1)/float64(df[t]+1)) + 1)
	}
	return out
}

func cosineMap(a, b map[string]float64) float64 {
	common := 0.0
	na := 0.0
	nb := 0.0
	for _, v := range a {
		na += v * v
	}
	for _, v := range b {
		nb += v * v
	}
	for k, v := range a {
		if bv, ok := b[k]; ok {
			common += v * bv
		}
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return common / (math.Sqrt(na) * math.Sqrt(nb))
}

func (m *MemoryStore) keywordSearch(query string, chunks []MemoryChunk, topK int) []ScoredChunk {
	queryTokens := tokenize(query)
	if len(queryTokens) == 0 {
		return nil
	}
	chunkTokens := make([][]string, 0, len(chunks))
	for _, c := range chunks {
		chunkTokens = append(chunkTokens, tokenize(c.Text))
	}
	df, n := tfidfVectors(chunkTokens)
	qvec := tfidf(queryTokens, df, n)
	out := []ScoredChunk{}
	for i, tokens := range chunkTokens {
		if len(tokens) == 0 {
			continue
		}
		score := cosineMap(qvec, tfidf(tokens, df, n))
		if score > 0 {
			out = append(out, ScoredChunk{Chunk: chunks[i], Score: score})
		}
	}
	sortScored(out)
	if len(out) > topK {
		out = out[:topK]
	}
	return out
}

func hashVector(text string, dim int) []float64 {
	tokens := tokenize(text)
	vec := make([]float64, dim)
	for _, token := range tokens {
		h := stableHash(token)
		for i := 0; i < dim; i++ {
			bit := (h >> (uint(i) % 62)) & 1
			if bit == 1 {
				vec[i] += 1
			} else {
				vec[i] -= 1
			}
		}
	}
	norm := 0.0
	for _, v := range vec {
		norm += v * v
	}
	norm = math.Sqrt(norm)
	if norm == 0 {
		norm = 1
	}
	for i := range vec {
		vec[i] /= norm
	}
	return vec
}

func stableHash(s string) uint64 {
	var h uint64 = 1469598103934665603
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= 1099511628211
	}
	return h
}

func cosineVec(a, b []float64) float64 {
	dot := 0.0
	na := 0.0
	nb := 0.0
	for i := range a {
		dot += a[i] * b[i]
		na += a[i] * a[i]
		nb += b[i] * b[i]
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}

func (m *MemoryStore) vectorSearch(query string, chunks []MemoryChunk, topK int) []ScoredChunk {
	qvec := hashVector(query, 64)
	out := []ScoredChunk{}
	for _, chunk := range chunks {
		score := cosineVec(qvec, hashVector(chunk.Text, 64))
		if score > 0 {
			out = append(out, ScoredChunk{Chunk: chunk, Score: score})
		}
	}
	sortScored(out)
	if len(out) > topK {
		out = out[:topK]
	}
	return out
}

func mergeHybrid(vectorResults, keywordResults []ScoredChunk, vectorWeight, textWeight float64) []ScoredChunk {
	merged := map[string]ScoredChunk{}
	for _, r := range vectorResults {
		key := prefix(r.Chunk.Text, 100)
		merged[key] = ScoredChunk{Chunk: r.Chunk, Score: r.Score * vectorWeight}
	}
	for _, r := range keywordResults {
		key := prefix(r.Chunk.Text, 100)
		if existing, ok := merged[key]; ok {
			existing.Score += r.Score * textWeight
			merged[key] = existing
		} else {
			merged[key] = ScoredChunk{Chunk: r.Chunk, Score: r.Score * textWeight}
		}
	}
	out := make([]ScoredChunk, 0, len(merged))
	for _, item := range merged {
		out = append(out, item)
	}
	sortScored(out)
	return out
}

func temporalDecay(results []ScoredChunk, decayRate float64) []ScoredChunk {
	now := time.Now().UTC()
	dateRe := regexp.MustCompile(`(\d{4}-\d{2}-\d{2})`)
	for i := range results {
		ageDays := 0.0
		match := dateRe.FindStringSubmatch(results[i].Chunk.Path)
		if len(match) == 2 {
			if t, err := time.Parse("2006-01-02", match[1]); err == nil {
				ageDays = now.Sub(t.UTC()).Hours() / 24
			}
		}
		results[i].Score *= math.Exp(-decayRate * ageDays)
	}
	return results
}

func jaccardSimilarity(a, b []string) float64 {
	setA := map[string]bool{}
	setB := map[string]bool{}
	for _, t := range a {
		setA[t] = true
	}
	for _, t := range b {
		setB[t] = true
	}
	inter := 0
	union := 0
	for t := range setA {
		union++
		if setB[t] {
			inter++
		}
	}
	for t := range setB {
		if !setA[t] {
			union++
		}
	}
	if union == 0 {
		return 0
	}
	return float64(inter) / float64(union)
}

func mmrRerank(results []ScoredChunk, lambdaParam float64) []ScoredChunk {
	if len(results) <= 1 {
		return results
	}
	tokenized := make([][]string, 0, len(results))
	for _, r := range results {
		tokenized = append(tokenized, tokenize(r.Chunk.Text))
	}
	selected := []int{}
	remaining := make([]int, 0, len(results))
	for i := range results {
		remaining = append(remaining, i)
	}
	reranked := make([]ScoredChunk, 0, len(results))
	for len(remaining) > 0 {
		bestIdx := -1
		bestMMR := math.Inf(-1)
		for _, idx := range remaining {
			relevance := results[idx].Score
			maxSim := 0.0
			for _, sel := range selected {
				sim := jaccardSimilarity(tokenized[idx], tokenized[sel])
				if sim > maxSim {
					maxSim = sim
				}
			}
			mmr := lambdaParam*relevance - (1-lambdaParam)*maxSim
			if mmr > bestMMR {
				bestMMR = mmr
				bestIdx = idx
			}
		}
		selected = append(selected, bestIdx)
		nextRemaining := make([]int, 0, len(remaining)-1)
		for _, idx := range remaining {
			if idx != bestIdx {
				nextRemaining = append(nextRemaining, idx)
			}
		}
		remaining = nextRemaining
		reranked = append(reranked, results[bestIdx])
	}
	return reranked
}

func (m *MemoryStore) HybridSearch(query string, topK int) []SearchResult {
	chunks := m.loadAllChunks()
	if len(chunks) == 0 {
		return nil
	}
	if topK <= 0 {
		topK = 5
	}
	keywordResults := m.keywordSearch(query, chunks, 10)
	vectorResults := m.vectorSearch(query, chunks, 10)
	merged := mergeHybrid(vectorResults, keywordResults, 0.7, 0.3)
	decayed := temporalDecay(merged, 0.01)
	reranked := mmrRerank(decayed, 0.7)
	if len(reranked) > topK {
		reranked = reranked[:topK]
	}
	out := make([]SearchResult, 0, len(reranked))
	for _, r := range reranked {
		snippet := r.Chunk.Text
		if len(snippet) > 200 {
			snippet = snippet[:200] + "..."
		}
		out = append(out, SearchResult{
			Path:    r.Chunk.Path,
			Score:   round4(r.Score),
			Snippet: snippet,
		})
	}
	return out
}

func (m *MemoryStore) GetStats() MemoryStats {
	evergreen := m.LoadEvergreen()
	files, _ := filepath.Glob(filepath.Join(m.memoryDir, "*.jsonl"))
	totalEntries := 0
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			if strings.TrimSpace(line) != "" {
				totalEntries++
			}
		}
	}
	return MemoryStats{
		EvergreenChars: len(evergreen),
		DailyFiles:     len(files),
		DailyEntries:   totalEntries,
	}
}

func buildSystemPrompt(mode string, bootstrap map[string]string, skillsBlock, memoryContext, agentID, channel string) string {
	sections := []string{}
	identity := strings.TrimSpace(bootstrap["IDENTITY.md"])
	if identity != "" {
		sections = append(sections, identity)
	} else {
		sections = append(sections, "You are a helpful personal AI assistant.")
	}

	if mode == "full" {
		soul := strings.TrimSpace(bootstrap["SOUL.md"])
		if soul != "" {
			sections = append(sections, "## Personality\n\n"+soul)
		}
	}

	if toolsMD := strings.TrimSpace(bootstrap["TOOLS.md"]); toolsMD != "" {
		sections = append(sections, "## Tool Usage Guidelines\n\n"+toolsMD)
	}

	if mode == "full" && skillsBlock != "" {
		sections = append(sections, skillsBlock)
	}

	if mode == "full" {
		parts := []string{}
		if memMD := strings.TrimSpace(bootstrap["MEMORY.md"]); memMD != "" {
			parts = append(parts, "### Evergreen Memory\n\n"+memMD)
		}
		if memoryContext != "" {
			parts = append(parts, "### Recalled Memories (auto-searched)\n\n"+memoryContext)
		}
		if len(parts) > 0 {
			sections = append(sections, "## Memory\n\n"+strings.Join(parts, "\n\n"))
		}
		sections = append(sections, "## Memory Instructions\n\n- Use memory_write to save important user facts and preferences.\n- Reference remembered facts naturally in conversation.\n- Use memory_search to recall specific past information.")
	}

	if mode == "full" || mode == "minimal" {
		for _, name := range []string{"HEARTBEAT.md", "BOOTSTRAP.md", "AGENTS.md", "USER.md"} {
			if content := strings.TrimSpace(bootstrap[name]); content != "" {
				sections = append(sections, "## "+strings.TrimSuffix(name, ".md")+"\n\n"+content)
			}
		}
	}

	now := time.Now().UTC().Format("2006-01-02 15:04 UTC")
	sections = append(sections, fmt.Sprintf("## Runtime Context\n\n- Agent ID: %s\n- Model: %s\n- Channel: %s\n- Current time: %s\n- Prompt mode: %s", agentID, modelID, channel, now, mode))

	hints := map[string]string{
		"terminal": "You are responding via a terminal REPL. Markdown is supported.",
		"telegram": "You are responding via Telegram. Keep messages concise.",
		"discord":  "You are responding via Discord. Keep messages under 2000 characters.",
		"slack":    "You are responding via Slack. Use Slack mrkdwn formatting.",
	}
	hint := hints[channel]
	if hint == "" {
		hint = "You are responding via " + channel + "."
	}
	sections = append(sections, "## Channel\n\n"+hint)
	return strings.Join(sections, "\n\n")
}

func joinLines(lines []string) string {
	return strings.Join(lines, "\n")
}

func asString(value any) string {
	text, _ := value.(string)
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

func prefix(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return text[:limit]
}

func round4(v float64) float64 {
	return math.Round(v*10000) / 10000
}

func sortStrings(items []string) {
	for i := 0; i < len(items)-1; i++ {
		for j := i + 1; j < len(items); j++ {
			if strings.Compare(items[i], items[j]) > 0 {
				items[i], items[j] = items[j], items[i]
			}
		}
	}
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

func sortScored(items []ScoredChunk) {
	for i := 0; i < len(items)-1; i++ {
		for j := i + 1; j < len(items); j++ {
			if items[i].Score < items[j].Score {
				items[i], items[j] = items[j], items[i]
			}
		}
	}
}
