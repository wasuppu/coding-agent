package main

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

type TaskFuture struct {
	done   chan struct{}
	result string
	err    error
	once   sync.Once
}

func NewTaskFuture() *TaskFuture {
	return &TaskFuture{done: make(chan struct{})}
}

func (f *TaskFuture) SetResult(result string) {
	f.once.Do(func() {
		f.result = result
		close(f.done)
	})
}

func (f *TaskFuture) SetError(err error) {
	f.once.Do(func() {
		f.err = err
		close(f.done)
	})
}

func (f *TaskFuture) Result(timeout time.Duration) (string, error) {
	if timeout <= 0 {
		<-f.done
		return f.result, f.err
	}
	select {
	case <-f.done:
		return f.result, f.err
	case <-time.After(timeout):
		return "", fmt.Errorf("timeout waiting for lane result")
	}
}

type laneTask struct {
	fn         func() (string, error)
	future     *TaskFuture
	generation int
}

type LaneStats struct {
	Name           string
	QueueDepth     int
	Active         int
	MaxConcurrency int
	Generation     int
}

type LaneQueue struct {
	name           string
	maxConcurrency int
	deque          []laneTask
	activeCount    int
	generation     int
	cond           *sync.Cond
}

func NewLaneQueue(name string, maxConcurrency int) *LaneQueue {
	if maxConcurrency < 1 {
		maxConcurrency = 1
	}
	return &LaneQueue{
		name:           name,
		maxConcurrency: maxConcurrency,
		deque:          []laneTask{},
		cond:           sync.NewCond(&sync.Mutex{}),
	}
}

func (l *LaneQueue) Enqueue(fn func() (string, error), generation *int) *TaskFuture {
	future := NewTaskFuture()
	l.cond.L.Lock()
	gen := l.generation
	if generation != nil {
		gen = *generation
	}
	l.deque = append(l.deque, laneTask{fn: fn, future: future, generation: gen})
	l.pumpLocked()
	l.cond.L.Unlock()
	return future
}

func (l *LaneQueue) pumpLocked() {
	for l.activeCount < l.maxConcurrency && len(l.deque) > 0 {
		task := l.deque[0]
		l.deque = l.deque[1:]
		l.activeCount++
		go l.runTask(task)
	}
}

func (l *LaneQueue) runTask(task laneTask) {
	result, err := task.fn()
	if err != nil {
		task.future.SetError(err)
	} else {
		task.future.SetResult(result)
	}
	l.taskDone(task.generation)
}

func (l *LaneQueue) taskDone(generation int) {
	l.cond.L.Lock()
	l.activeCount--
	if generation == l.generation {
		l.pumpLocked()
	}
	l.cond.Broadcast()
	l.cond.L.Unlock()
}

func (l *LaneQueue) WaitForIdle(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		l.cond.L.Lock()
		idle := l.activeCount == 0 && len(l.deque) == 0
		l.cond.L.Unlock()
		if idle {
			return true
		}
		if timeout > 0 && time.Now().After(deadline) {
			return false
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (l *LaneQueue) Stats() LaneStats {
	l.cond.L.Lock()
	defer l.cond.L.Unlock()
	return LaneStats{
		Name:           l.name,
		QueueDepth:     len(l.deque),
		Active:         l.activeCount,
		MaxConcurrency: l.maxConcurrency,
		Generation:     l.generation,
	}
}

func (l *LaneQueue) SetMaxConcurrency(newMax int) int {
	if newMax < 1 {
		newMax = 1
	}
	l.cond.L.Lock()
	old := l.maxConcurrency
	l.maxConcurrency = newMax
	l.pumpLocked()
	l.cond.Broadcast()
	l.cond.L.Unlock()
	return old
}

type CommandQueue struct {
	lanes map[string]*LaneQueue
	lock  sync.Mutex
}

func NewCommandQueue() *CommandQueue {
	return &CommandQueue{lanes: map[string]*LaneQueue{}}
}

func (q *CommandQueue) GetOrCreateLane(name string, maxConcurrency int) *LaneQueue {
	q.lock.Lock()
	defer q.lock.Unlock()
	if lane, ok := q.lanes[name]; ok {
		return lane
	}
	lane := NewLaneQueue(name, maxConcurrency)
	q.lanes[name] = lane
	return lane
}

func (q *CommandQueue) Enqueue(laneName string, fn func() (string, error)) *TaskFuture {
	lane := q.GetOrCreateLane(laneName, 1)
	return lane.Enqueue(fn, nil)
}

func (q *CommandQueue) ResetAll() map[string]int {
	q.lock.Lock()
	defer q.lock.Unlock()
	result := map[string]int{}
	for name, lane := range q.lanes {
		lane.cond.L.Lock()
		lane.generation++
		result[name] = lane.generation
		lane.cond.Broadcast()
		lane.cond.L.Unlock()
	}
	return result
}

func (q *CommandQueue) WaitForAll(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	q.lock.Lock()
	lanes := make([]*LaneQueue, 0, len(q.lanes))
	for _, lane := range q.lanes {
		lanes = append(lanes, lane)
	}
	q.lock.Unlock()
	for _, lane := range lanes {
		remaining := time.Until(deadline)
		if timeout > 0 && remaining <= 0 {
			return false
		}
		if !lane.WaitForIdle(remaining) {
			return false
		}
	}
	return true
}

func (q *CommandQueue) Stats() map[string]LaneStats {
	q.lock.Lock()
	defer q.lock.Unlock()
	stats := map[string]LaneStats{}
	for name, lane := range q.lanes {
		stats[name] = lane.Stats()
	}
	return stats
}

type HeartbeatConfig struct {
	Interval    float64
	ActiveStart int
	ActiveEnd   int
}

type HeartbeatStatus struct {
	Enabled     bool
	ShouldRun   bool
	Reason      string
	LastRun     string
	NextIn      string
	Interval    string
	ActiveHours string
	QueueSize   int
}

type HeartbeatRunner struct {
	workspace     string
	heartbeatPath string
	commandQueue  *CommandQueue
	interval      time.Duration
	activeStart   int
	activeEnd     int
	lastRunAt     time.Time
	stopped       bool
	thread        *time.Ticker
	outputQueue   []string
	queueLock     sync.Mutex
	lastOutput    string
	soul          *SoulSystem
	memory        *MemoryStore
	runSingleTurn func(prompt, systemPrompt string) string
	stopCh        chan struct{}
}

func NewHeartbeatRunner(workspace string, commandQueue *CommandQueue, runSingleTurn func(prompt, systemPrompt string) string, cfg HeartbeatConfig) *HeartbeatRunner {
	if cfg.Interval <= 0 {
		cfg.Interval = 1800
	}
	return &HeartbeatRunner{
		workspace:     workspace,
		heartbeatPath: workspace + "/HEARTBEAT.md",
		commandQueue:  commandQueue,
		interval:      time.Duration(cfg.Interval * float64(time.Second)),
		activeStart:   cfg.ActiveStart,
		activeEnd:     cfg.ActiveEnd,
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
	return true, "all checks passed"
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
	extra += "Current time: " + time.Now().Format("2006-01-02 15:04:05")
	return instructions, h.soul.BuildSystemPrompt(extra)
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

func (h *HeartbeatRunner) HeartbeatTick() {
	ok, _ := h.ShouldRun()
	if !ok {
		return
	}
	if h.commandQueue.GetOrCreateLane(laneHeartbeat, 1).Stats().Active > 0 {
		return
	}
	future := h.commandQueue.Enqueue(laneHeartbeat, func() (string, error) {
		instructions, systemPrompt := h.buildHeartbeatPrompt()
		if instructions == "" {
			return "", nil
		}
		return h.parseResponse(h.runSingleTurn(instructions, systemPrompt)), nil
	})
	go func() {
		h.lastRunAt = time.Now()
		meaningful, err := future.Result(0)
		if err != nil {
			h.queueLock.Lock()
			h.outputQueue = append(h.outputQueue, "[heartbeat error: "+err.Error()+"]")
			h.queueLock.Unlock()
			return
		}
		if meaningful == "" || strings.TrimSpace(meaningful) == h.lastOutput {
			return
		}
		h.lastOutput = strings.TrimSpace(meaningful)
		h.queueLock.Lock()
		h.outputQueue = append(h.outputQueue, meaningful)
		h.queueLock.Unlock()
		printLane(laneHeartbeat, fmt.Sprintf("output queued (%d chars)", len(meaningful)))
	}()
}

func (h *HeartbeatRunner) Start() {
	if h.stopCh != nil {
		return
	}
	h.stopCh = make(chan struct{})
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				h.HeartbeatTick()
			case <-h.stopCh:
				return
			}
		}
	}()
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
		fmt.Sprintf("should_run: %t", st.ShouldRun),
		"reason: " + st.Reason,
		"last_run: " + st.LastRun,
		"next_in: " + st.NextIn,
		"interval: " + st.Interval,
		"active_hours: " + st.ActiveHours,
		fmt.Sprintf("queue_size: %d", st.QueueSize),
	}
}

type CronJob struct {
	ID                string
	Name              string
	Enabled           bool
	EverySeconds      int
	Payload           map[string]any
	LastRunAt         time.Time
	NextRunAt         time.Time
	ConsecutiveErrors int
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
	commandQueue  *CommandQueue
	jobs          []*CronJob
	outputQueue   []string
	queueLock     sync.Mutex
	runSingleTurn func(prompt, systemPrompt string) string
}

func NewCronService(cronFile string, commandQueue *CommandQueue, runSingleTurn func(prompt, systemPrompt string) string) *CronService {
	c := &CronService{
		cronFile:      cronFile,
		commandQueue:  commandQueue,
		jobs:          []*CronJob{},
		outputQueue:   []string{},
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
	raw := map[string]any{}
	if err := json.Unmarshal(data, &raw); err != nil {
		return
	}
	now := time.Now()
	for _, item := range asSlice(raw["jobs"]) {
		jd := asMap(item)
		schedule := asMap(jd["schedule"])
		every := asInt(schedule["every_seconds"])
		if every <= 0 {
			continue
		}
		job := &CronJob{
			ID:           asString(jd["id"]),
			Name:         asString(jd["name"]),
			Enabled:      asBoolDefault(jd["enabled"], true),
			EverySeconds: every,
			Payload:      asMap(jd["payload"]),
			NextRunAt:    now.Add(time.Duration(every) * time.Second),
		}
		c.jobs = append(c.jobs, job)
	}
}

func (c *CronService) CronTick() {
	now := time.Now()
	for _, job := range c.jobs {
		if !job.Enabled || now.Before(job.NextRunAt) {
			continue
		}
		c.enqueueJob(job, now)
	}
}

func (c *CronService) enqueueJob(job *CronJob, now time.Time) {
	message := asString(job.Payload["message"])
	jobName := job.Name
	if message == "" {
		job.NextRunAt = now.Add(time.Duration(job.EverySeconds) * time.Second)
		return
	}
	future := c.commandQueue.Enqueue(laneCron, func() (string, error) {
		systemPrompt := "You are performing a scheduled background task. Be concise. Current time: " + time.Now().Format("2006-01-02 15:04:05")
		return c.runSingleTurn(message, systemPrompt), nil
	})
	go func() {
		job.LastRunAt = time.Now()
		job.NextRunAt = time.Now().Add(time.Duration(job.EverySeconds) * time.Second)
		result, err := future.Result(0)
		if err != nil {
			job.ConsecutiveErrors++
			c.queueLock.Lock()
			c.outputQueue = append(c.outputQueue, "["+jobName+"] error: "+err.Error())
			c.queueLock.Unlock()
			if job.ConsecutiveErrors >= 5 {
				job.Enabled = false
				printLane(laneCron, fmt.Sprintf("job '%s' auto-disabled after 5 consecutive errors", jobName))
			}
			return
		}
		job.ConsecutiveErrors = 0
		if result != "" {
			c.queueLock.Lock()
			c.outputQueue = append(c.outputQueue, "["+jobName+"] "+result)
			c.queueLock.Unlock()
			printLane(laneCron, fmt.Sprintf("job '%s' completed", jobName))
		}
	}()
	job.NextRunAt = now.Add(time.Duration(job.EverySeconds) * time.Second)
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

func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

func asSlice(v any) []any {
	if s, ok := v.([]any); ok {
		return s
	}
	return []any{}
}

func asInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case float64:
		return int(n)
	default:
		return 0
	}
}

func asBoolDefault(v any, fallback bool) bool {
	if b, ok := v.(bool); ok {
		return b
	}
	return fallback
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
