package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const cronAutoDisableThreshold = 5

type SoulSystem struct {
	soulPath string
}

func NewSoulSystem(workspaceDir string) *SoulSystem {
	return &SoulSystem{soulPath: filepath.Join(workspaceDir, "SOUL.md")}
}

func (s *SoulSystem) Load() string {
	data, err := os.ReadFile(s.soulPath)
	if err != nil {
		return "You are a helpful AI assistant."
	}
	text := strings.TrimSpace(string(data))
	if text == "" {
		return "You are a helpful AI assistant."
	}
	return text
}

func (s *SoulSystem) BuildSystemPrompt(extra string) string {
	parts := []string{s.Load()}
	if strings.TrimSpace(extra) != "" {
		parts = append(parts, extra)
	}
	return strings.Join(parts, "\n\n")
}

type HeartbeatConfig struct {
	Interval    float64
	ActiveStart int
	ActiveEnd   int
	MaxQueue    int
}

type HeartbeatStatus struct {
	Enabled     bool
	Running     bool
	ShouldRun   bool
	Reason      string
	LastRun     string
	NextIn      string
	Interval    string
	ActiveHours string
	QueueSize   int
}

type HeartbeatRunner struct {
	heartbeatPath string
	laneLock      *sync.Mutex
	interval      time.Duration
	activeStart   int
	activeEnd     int
	maxQueueSize  int
	lastRunAt     time.Time
	running       bool
	stopCh        chan struct{}
	outputQueue   []string
	queueLock     sync.Mutex
	lastOutput    string
	soul          *SoulSystem
	memory        *MemoryStore
	runSingleTurn func(prompt, systemPrompt string) string
}

func NewHeartbeatRunner(workspace string, laneLock *sync.Mutex, runSingleTurn func(prompt, systemPrompt string) string, cfg HeartbeatConfig) *HeartbeatRunner {
	if cfg.Interval <= 0 {
		cfg.Interval = 1800
	}
	if cfg.MaxQueue <= 0 {
		cfg.MaxQueue = 10
	}
	return &HeartbeatRunner{
		heartbeatPath: filepath.Join(workspace, "HEARTBEAT.md"),
		laneLock:      laneLock,
		interval:      time.Duration(cfg.Interval * float64(time.Second)),
		activeStart:   cfg.ActiveStart,
		activeEnd:     cfg.ActiveEnd,
		maxQueueSize:  cfg.MaxQueue,
		outputQueue:   []string{},
		soul:          NewSoulSystem(workspace),
		memory:        NewMemoryStore(workspace),
		runSingleTurn: runSingleTurn,
	}
}

func (h *HeartbeatRunner) ShouldRun() (bool, string) {
	data, err := os.ReadFile(h.heartbeatPath)
	if err != nil {
		return false, "HEARTBEAT.md not found"
	}
	if strings.TrimSpace(string(data)) == "" {
		return false, "HEARTBEAT.md is empty"
	}
	if !h.lastRunAt.IsZero() {
		elapsed := time.Since(h.lastRunAt)
		if elapsed < h.interval {
			return false, fmt.Sprintf("interval not elapsed (%.0fs remaining)", (h.interval - elapsed).Seconds())
		}
	}
	hour := time.Now().Hour()
	if !inActiveHours(hour, h.activeStart, h.activeEnd) {
		return false, fmt.Sprintf("outside active hours (%d:00-%d:00)", h.activeStart, h.activeEnd)
	}
	if h.running {
		return false, "already running"
	}
	return true, "all checks passed"
}

func (h *HeartbeatRunner) parseResponse(response string) string {
	if strings.Contains(response, "HEARTBEAT_OK") {
		stripped := strings.TrimSpace(strings.ReplaceAll(response, "HEARTBEAT_OK", ""))
		if len(stripped) <= 5 {
			return ""
		}
		return stripped
	}
	return strings.TrimSpace(response)
}

func (h *HeartbeatRunner) buildHeartbeatPrompt() (string, string) {
	data, err := os.ReadFile(h.heartbeatPath)
	if err != nil {
		return "", h.soul.BuildSystemPrompt("")
	}
	instructions := strings.TrimSpace(string(data))
	extra := ""
	if mem := h.memory.LoadEvergreen(); mem != "" {
		extra = "## Known Context\n\n" + mem + "\n\n"
	}
	extra += "Current time: " + nowString()
	return instructions, h.soul.BuildSystemPrompt(extra)
}

func (h *HeartbeatRunner) execute() {
	if !h.laneLock.TryLock() {
		return
	}
	h.running = true
	defer func() {
		h.running = false
		h.lastRunAt = time.Now()
		h.laneLock.Unlock()
	}()

	instructions, systemPrompt := h.buildHeartbeatPrompt()
	if instructions == "" {
		return
	}
	response := h.runSingleTurn(instructions, systemPrompt)
	meaningful := h.parseResponse(response)
	if meaningful == "" {
		return
	}
	if strings.TrimSpace(meaningful) == h.lastOutput {
		return
	}
	h.lastOutput = strings.TrimSpace(meaningful)
	h.enqueue(meaningful)
}

func (h *HeartbeatRunner) loop(stop <-chan struct{}) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			ok, _ := h.ShouldRun()
			if ok {
				h.execute()
			}
		case <-stop:
			return
		}
	}
}

func (h *HeartbeatRunner) Start() {
	if h.stopCh != nil {
		return
	}
	h.stopCh = make(chan struct{})
	go h.loop(h.stopCh)
}

func (h *HeartbeatRunner) Stop() {
	if h.stopCh != nil {
		close(h.stopCh)
		h.stopCh = nil
	}
}

func (h *HeartbeatRunner) DrainOutput() []string {
	h.queueLock.Lock()
	defer h.queueLock.Unlock()
	items := append([]string(nil), h.outputQueue...)
	h.outputQueue = []string{}
	return items
}

func (h *HeartbeatRunner) Trigger() string {
	if !h.laneLock.TryLock() {
		return "main lane occupied, cannot trigger"
	}
	h.running = true
	defer func() {
		h.running = false
		h.lastRunAt = time.Now()
		h.laneLock.Unlock()
	}()

	instructions, systemPrompt := h.buildHeartbeatPrompt()
	if instructions == "" {
		return "HEARTBEAT.md is empty"
	}
	response := h.runSingleTurn(instructions, systemPrompt)
	meaningful := h.parseResponse(response)
	if meaningful == "" {
		return "HEARTBEAT_OK (nothing to report)"
	}
	if strings.TrimSpace(meaningful) == h.lastOutput {
		return "duplicate content (skipped)"
	}
	h.lastOutput = strings.TrimSpace(meaningful)
	h.enqueue(meaningful)
	return fmt.Sprintf("triggered, output queued (%d chars)", len(meaningful))
}

func (h *HeartbeatRunner) Status() HeartbeatStatus {
	ok, reason := h.ShouldRun()
	nextIn := h.interval
	if !h.lastRunAt.IsZero() {
		remaining := h.interval - time.Since(h.lastRunAt)
		if remaining > 0 {
			nextIn = remaining
		} else {
			nextIn = 0
		}
	}
	h.queueLock.Lock()
	queueSize := len(h.outputQueue)
	h.queueLock.Unlock()
	lastRun := "never"
	if !h.lastRunAt.IsZero() {
		lastRun = h.lastRunAt.Format(time.RFC3339)
	}
	return HeartbeatStatus{
		Enabled:     fileExists(h.heartbeatPath),
		Running:     h.running,
		ShouldRun:   ok,
		Reason:      reason,
		LastRun:     lastRun,
		NextIn:      fmt.Sprintf("%.0fs", nextIn.Seconds()),
		Interval:    fmt.Sprintf("%.0fs", h.interval.Seconds()),
		ActiveHours: fmt.Sprintf("%d:00-%d:00", h.activeStart, h.activeEnd),
		QueueSize:   queueSize,
	}
}

func (h *HeartbeatRunner) StatusLines() []string {
	st := h.Status()
	return []string{
		fmt.Sprintf("enabled: %t", st.Enabled),
		fmt.Sprintf("running: %t", st.Running),
		fmt.Sprintf("should_run: %t", st.ShouldRun),
		"reason: " + st.Reason,
		"last_run: " + st.LastRun,
		"next_in: " + st.NextIn,
		"interval: " + st.Interval,
		"active_hours: " + st.ActiveHours,
		fmt.Sprintf("queue_size: %d", st.QueueSize),
	}
}

func (h *HeartbeatRunner) enqueue(text string) {
	h.queueLock.Lock()
	defer h.queueLock.Unlock()
	h.outputQueue = append(h.outputQueue, text)
	if len(h.outputQueue) > h.maxQueueSize {
		h.outputQueue = h.outputQueue[len(h.outputQueue)-h.maxQueueSize:]
	}
}

type CronJob struct {
	ID                string         `json:"id"`
	Name              string         `json:"name"`
	Enabled           bool           `json:"enabled"`
	ScheduleKind      string         `json:"schedule_kind"`
	ScheduleConfig    map[string]any `json:"schedule_config"`
	Payload           map[string]any `json:"payload"`
	DeleteAfterRun    bool           `json:"delete_after_run"`
	ConsecutiveErrors int            `json:"consecutive_errors"`
	LastRunAt         time.Time      `json:"last_run_at"`
	NextRunAt         time.Time      `json:"next_run_at"`
}

type cronJobFile struct {
	Jobs []map[string]any `json:"jobs"`
}

type CronListItem struct {
	ID      string
	Name    string
	Enabled bool
	Errors  int
	NextIn  string
}

type CronService struct {
	cronFile      string
	jobs          []*CronJob
	soul          *SoulSystem
	outputQueue   []string
	queueLock     sync.Mutex
	runLog        string
	runSingleTurn func(prompt, systemPrompt string) string
}

func NewCronService(cronFile string, runSingleTurn func(prompt, systemPrompt string) string) *CronService {
	_ = os.MkdirAll(cronDir, 0o755)
	c := &CronService{
		cronFile:      cronFile,
		jobs:          []*CronJob{},
		soul:          NewSoulSystem(workspaceDir),
		outputQueue:   []string{},
		runLog:        filepath.Join(cronDir, "cron-runs.jsonl"),
		runSingleTurn: runSingleTurn,
	}
	c.LoadJobs()
	return c
}

func (c *CronService) LoadJobs() {
	c.jobs = []*CronJob{}
	data, err := os.ReadFile(c.cronFile)
	if err != nil {
		return
	}
	var raw cronJobFile
	if err := json.Unmarshal(data, &raw); err != nil {
		fmt.Printf("%sCRON.json load error: %v%s\n", yellow, err, reset)
		return
	}
	now := time.Now()
	for _, jd := range raw.Jobs {
		schedule, _ := jd["schedule"].(map[string]any)
		kind := asString(schedule["kind"])
		if kind != "at" && kind != "every" && kind != "cron" {
			continue
		}
		job := &CronJob{
			ID:             asString(jd["id"]),
			Name:           asString(jd["name"]),
			Enabled:        asBoolDefault(jd["enabled"], true),
			ScheduleKind:   kind,
			ScheduleConfig: schedule,
			Payload:        asMap(jd["payload"]),
			DeleteAfterRun: asBoolDefault(jd["delete_after_run"], false),
		}
		job.NextRunAt = c.computeNext(job, now)
		c.jobs = append(c.jobs, job)
	}
}

func (c *CronService) computeNext(job *CronJob, now time.Time) time.Time {
	cfg := job.ScheduleConfig
	switch job.ScheduleKind {
	case "at":
		ts, err := time.Parse(time.RFC3339, asString(cfg["at"]))
		if err != nil {
			if ts2, err2 := time.ParseInLocation("2006-01-02 15:04:05", asString(cfg["at"]), time.Local); err2 == nil {
				ts = ts2
			} else {
				return time.Time{}
			}
		}
		if ts.After(now) {
			return ts
		}
		return time.Time{}
	case "every":
		every := time.Duration(asIntDefault(cfg["every_seconds"], 3600)) * time.Second
		if every <= 0 {
			every = time.Hour
		}
		anchor := now
		if raw := asString(cfg["anchor"]); raw != "" {
			if t, err := time.Parse(time.RFC3339, raw); err == nil {
				anchor = t
			} else if t2, err2 := time.ParseInLocation("2006-01-02 15:04:05", raw, time.Local); err2 == nil {
				anchor = t2
			}
		}
		if now.Before(anchor) {
			return anchor
		}
		steps := int(now.Sub(anchor)/every) + 1
		return anchor.Add(time.Duration(steps) * every)
	case "cron":
		return nextCronTime(asString(cfg["expr"]), now)
	default:
		return time.Time{}
	}
}

func (c *CronService) Tick() {
	now := time.Now()
	removeIDs := map[string]bool{}
	for _, job := range c.jobs {
		if !job.Enabled || job.NextRunAt.IsZero() || now.Before(job.NextRunAt) {
			continue
		}
		c.runJob(job, now)
		if job.DeleteAfterRun && job.ScheduleKind == "at" {
			removeIDs[job.ID] = true
		}
	}
	if len(removeIDs) == 0 {
		return
	}
	kept := make([]*CronJob, 0, len(c.jobs))
	for _, job := range c.jobs {
		if !removeIDs[job.ID] {
			kept = append(kept, job)
		}
	}
	c.jobs = kept
}

func (c *CronService) runJob(job *CronJob, now time.Time) {
	payload := job.Payload
	kind := asString(payload["kind"])
	output, status, errText := "", "ok", ""

	switch kind {
	case "agent_turn":
		message := asString(payload["message"])
		if message == "" {
			output, status = "[empty message]", "skipped"
		} else {
			systemPrompt := "You are performing a scheduled background task. Be concise. Current time: " + nowString()
			output = c.runSingleTurn(message, systemPrompt)
		}
	case "system_event":
		output = asString(payload["text"])
		if output == "" {
			status = "skipped"
		}
	default:
		output = "[unknown kind: " + kind + "]"
		status = "error"
		errText = "unknown kind: " + kind
	}

	job.LastRunAt = now
	if status == "error" {
		job.ConsecutiveErrors++
		if job.ConsecutiveErrors >= cronAutoDisableThreshold {
			job.Enabled = false
			msg := fmt.Sprintf("Job '%s' auto-disabled after %d consecutive errors: %s", job.Name, job.ConsecutiveErrors, errText)
			fmt.Printf("%s%s%s\n", red, msg, reset)
			c.enqueue(msg)
		}
	} else {
		job.ConsecutiveErrors = 0
	}
	job.NextRunAt = c.computeNext(job, now)
	c.appendRunLog(job, now, status, output, errText)
	if output != "" && status != "skipped" {
		c.enqueue("[" + job.Name + "] " + output)
	}
}

func (c *CronService) appendRunLog(job *CronJob, now time.Time, status, output, errText string) {
	entry := map[string]any{
		"job_id":         job.ID,
		"run_at":         now.UTC().Format(time.RFC3339),
		"status":         status,
		"output_preview": truncate(output, 200),
	}
	if errText != "" {
		entry["error"] = errText
	}
	file, err := os.OpenFile(c.runLog, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	defer file.Close()
	data, _ := json.Marshal(entry)
	_, _ = file.Write(append(data, '\n'))
}

func (c *CronService) TriggerJob(jobID string) string {
	for _, job := range c.jobs {
		if job.ID == jobID {
			c.runJob(job, time.Now())
			return fmt.Sprintf("'%s' triggered (errors=%d)", job.Name, job.ConsecutiveErrors)
		}
	}
	return fmt.Sprintf("Job '%s' not found", jobID)
}

func (c *CronService) DrainOutput() []string {
	c.queueLock.Lock()
	defer c.queueLock.Unlock()
	items := append([]string(nil), c.outputQueue...)
	c.outputQueue = []string{}
	return items
}

func (c *CronService) ListJobs() []CronListItem {
	now := time.Now()
	items := make([]CronListItem, 0, len(c.jobs))
	for _, job := range c.jobs {
		nextIn := ""
		if !job.NextRunAt.IsZero() {
			remaining := job.NextRunAt.Sub(now)
			if remaining < 0 {
				remaining = 0
			}
			nextIn = fmt.Sprintf("%.0fs", remaining.Seconds())
		}
		items = append(items, CronListItem{
			ID:      job.ID,
			Name:    job.Name,
			Enabled: job.Enabled,
			Errors:  job.ConsecutiveErrors,
			NextIn:  nextIn,
		})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	return items
}

func (c *CronService) enqueue(text string) {
	c.queueLock.Lock()
	defer c.queueLock.Unlock()
	c.outputQueue = append(c.outputQueue, text)
}

func inActiveHours(hour, start, end int) bool {
	if start <= end {
		return start <= hour && hour < end
	}
	return !(end <= hour && hour < start)
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func truncate(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return text[:limit]
}

func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

func asBoolDefault(v any, fallback bool) bool {
	if b, ok := v.(bool); ok {
		return b
	}
	return fallback
}

func asIntDefault(v any, fallback int) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case string:
		i, err := strconv.Atoi(strings.TrimSpace(n))
		if err == nil {
			return i
		}
	}
	return fallback
}

func nextCronTime(expr string, now time.Time) time.Time {
	fields := strings.Fields(strings.TrimSpace(expr))
	if len(fields) != 5 {
		return time.Time{}
	}
	start := now.Truncate(time.Minute).Add(time.Minute)
	limit := start.AddDate(1, 0, 0)
	for t := start; !t.After(limit); t = t.Add(time.Minute) {
		if cronFieldMatch(fields[0], t.Minute(), 0, 59) &&
			cronFieldMatch(fields[1], t.Hour(), 0, 23) &&
			cronFieldMatch(fields[2], t.Day(), 1, 31) &&
			cronFieldMatch(fields[3], int(t.Month()), 1, 12) &&
			cronFieldMatch(fields[4], weekdayValue(t.Weekday()), 0, 6) {
			return t
		}
	}
	return time.Time{}
}

func cronFieldMatch(expr string, value, minValue, maxValue int) bool {
	parts := strings.Split(expr, ",")
	for _, part := range parts {
		if cronPartMatch(strings.TrimSpace(part), value, minValue, maxValue) {
			return true
		}
	}
	return false
}

func cronPartMatch(expr string, value, minValue, maxValue int) bool {
	if expr == "*" {
		return true
	}
	base := expr
	step := 1
	if strings.Contains(expr, "/") {
		items := strings.SplitN(expr, "/", 2)
		base = items[0]
		n, err := strconv.Atoi(items[1])
		if err != nil || n <= 0 {
			return false
		}
		step = n
	}

	start, end := minValue, maxValue
	switch {
	case base == "*" || base == "":
	case strings.Contains(base, "-"):
		items := strings.SplitN(base, "-", 2)
		s, err1 := strconv.Atoi(items[0])
		e, err2 := strconv.Atoi(items[1])
		if err1 != nil || err2 != nil {
			return false
		}
		start, end = s, e
	default:
		n, err := strconv.Atoi(base)
		if err != nil {
			return false
		}
		start, end = n, n
	}

	if value < start || value > end {
		return false
	}
	if step == 1 {
		return true
	}
	return (value-start)%step == 0
}

func weekdayValue(day time.Weekday) int {
	if day == time.Sunday {
		return 0
	}
	return int(day)
}
