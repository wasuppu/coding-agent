package main

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	backoffDurations = []time.Duration{
		5 * time.Second,
		25 * time.Second,
		2 * time.Minute,
		10 * time.Minute,
	}
	channelLimits = map[string]int{
		"telegram":         4096,
		"telegram_caption": 1024,
		"discord":          2000,
		"whatsapp":         4096,
		"default":          4096,
		"console":          4096,
	}
	maxRetries = 5
)

type QueuedDelivery struct {
	ID          string  `json:"id"`
	Channel     string  `json:"channel"`
	To          string  `json:"to"`
	Text        string  `json:"text"`
	RetryCount  int     `json:"retry_count"`
	LastError   string  `json:"last_error,omitempty"`
	EnqueuedAt  float64 `json:"enqueued_at"`
	NextRetryAt float64 `json:"next_retry_at"`
}

func computeBackoff(retryCount int) time.Duration {
	if retryCount <= 0 {
		return 0
	}
	idx := retryCount - 1
	if idx >= len(backoffDurations) {
		idx = len(backoffDurations) - 1
	}
	base := backoffDurations[idx]
	jitterRange := int64(base / 5)
	jitter := time.Duration(rand.Int63n(jitterRange*2+1)-jitterRange) * time.Nanosecond
	return base + jitter
}

type DeliveryQueue struct {
	queueDir  string
	failedDir string
	lock      sync.Mutex
}

func NewDeliveryQueue(queueDir string) *DeliveryQueue {
	failedDir := filepath.Join(queueDir, "failed")
	_ = os.MkdirAll(queueDir, 0o755)
	_ = os.MkdirAll(failedDir, 0o755)
	return &DeliveryQueue{queueDir: queueDir, failedDir: failedDir}
}

func (q *DeliveryQueue) Enqueue(channel, to, text string) string {
	q.lock.Lock()
	defer q.lock.Unlock()
	deliveryID := randomID(12)
	entry := QueuedDelivery{
		ID:          deliveryID,
		Channel:     channel,
		To:          to,
		Text:        text,
		RetryCount:  0,
		EnqueuedAt:  float64(time.Now().Unix()),
		NextRetryAt: 0,
	}
	q.writeEntry(entry)
	return deliveryID
}

func (q *DeliveryQueue) writeEntry(entry QueuedDelivery) {
	finalPath := filepath.Join(q.queueDir, entry.ID+".json")
	tmpPath := filepath.Join(q.queueDir, fmt.Sprintf(".tmp.%d.%s.json", os.Getpid(), entry.ID))
	data, _ := json.MarshalIndent(entry, "", "  ")
	file, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return
	}
	_, _ = file.Write(data)
	_ = file.Sync()
	_ = file.Close()
	_ = os.Rename(tmpPath, finalPath)
}

func (q *DeliveryQueue) readEntry(deliveryID string) *QueuedDelivery {
	path := filepath.Join(q.queueDir, deliveryID+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var entry QueuedDelivery
	if err := json.Unmarshal(data, &entry); err != nil {
		return nil
	}
	return &entry
}

func (q *DeliveryQueue) Ack(deliveryID string) {
	_ = os.Remove(filepath.Join(q.queueDir, deliveryID+".json"))
}

func (q *DeliveryQueue) Fail(deliveryID, errorText string) {
	q.lock.Lock()
	defer q.lock.Unlock()
	entry := q.readEntry(deliveryID)
	if entry == nil {
		return
	}
	entry.RetryCount++
	entry.LastError = errorText
	if entry.RetryCount >= maxRetries {
		q.moveToFailed(deliveryID)
		return
	}
	backoff := computeBackoff(entry.RetryCount)
	entry.NextRetryAt = float64(time.Now().Add(backoff).Unix())
	q.writeEntry(*entry)
}

func (q *DeliveryQueue) moveToFailed(deliveryID string) {
	src := filepath.Join(q.queueDir, deliveryID+".json")
	dst := filepath.Join(q.failedDir, deliveryID+".json")
	_ = os.Rename(src, dst)
}

func (q *DeliveryQueue) LoadPending() []QueuedDelivery {
	return q.loadDir(q.queueDir)
}

func (q *DeliveryQueue) LoadFailed() []QueuedDelivery {
	return q.loadDir(q.failedDir)
}

func (q *DeliveryQueue) loadDir(dir string) []QueuedDelivery {
	entries := make([]QueuedDelivery, 0)
	files, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		var entry QueuedDelivery
		if err := json.Unmarshal(data, &entry); err != nil {
			continue
		}
		entries = append(entries, entry)
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].EnqueuedAt < entries[j].EnqueuedAt
	})
	return entries
}

func (q *DeliveryQueue) RetryFailed() int {
	count := 0
	files, _ := filepath.Glob(filepath.Join(q.failedDir, "*.json"))
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		var entry QueuedDelivery
		if err := json.Unmarshal(data, &entry); err != nil {
			continue
		}
		entry.RetryCount = 0
		entry.LastError = ""
		entry.NextRetryAt = 0
		q.writeEntry(entry)
		_ = os.Remove(file)
		count++
	}
	return count
}

func ChunkMessage(text, channel string) []string {
	if text == "" {
		return []string{}
	}
	limit := channelLimits[channel]
	if limit == 0 {
		limit = channelLimits["default"]
	}
	if len(text) <= limit {
		return []string{text}
	}
	chunks := make([]string, 0)
	for _, para := range strings.Split(text, "\n\n") {
		if len(chunks) > 0 && len(chunks[len(chunks)-1])+len(para)+2 <= limit {
			chunks[len(chunks)-1] += "\n\n" + para
			continue
		}
		for len(para) > limit {
			chunks = append(chunks, para[:limit])
			para = para[limit:]
		}
		if para != "" {
			chunks = append(chunks, para)
		}
	}
	if len(chunks) == 0 {
		return []string{truncate(text, limit)}
	}
	return chunks
}

type DeliveryRunner struct {
	queue          *DeliveryQueue
	deliverFn      func(channel, to, text string) error
	stopCh         chan struct{}
	totalAttempted int
	totalSucceeded int
	totalFailed    int
}

type DeliveryStats struct {
	Pending        int
	Failed         int
	TotalAttempted int
	TotalSucceeded int
	TotalFailed    int
}

func NewDeliveryRunner(queue *DeliveryQueue, deliverFn func(channel, to, text string) error) *DeliveryRunner {
	return &DeliveryRunner{
		queue:     queue,
		deliverFn: deliverFn,
	}
}

func (r *DeliveryRunner) Start() {
	r.recoveryScan()
	r.stopCh = make(chan struct{})
	go r.backgroundLoop()
}

func (r *DeliveryRunner) recoveryScan() {
	pending := r.queue.LoadPending()
	failed := r.queue.LoadFailed()
	parts := make([]string, 0)
	if len(pending) > 0 {
		parts = append(parts, fmt.Sprintf("%d pending", len(pending)))
	}
	if len(failed) > 0 {
		parts = append(parts, fmt.Sprintf("%d failed", len(failed)))
	}
	if len(parts) == 0 {
		printDelivery("Recovery: queue is clean")
		return
	}
	printDelivery("Recovery: " + strings.Join(parts, ", "))
}

func (r *DeliveryRunner) backgroundLoop() {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			r.processPending()
		case <-r.stopCh:
			return
		}
	}
}

func (r *DeliveryRunner) processPending() {
	pending := r.queue.LoadPending()
	now := nowUnix()
	for _, entry := range pending {
		if entry.NextRetryAt > now {
			continue
		}
		r.totalAttempted++
		if err := r.deliverFn(entry.Channel, entry.To, entry.Text); err != nil {
			r.queue.Fail(entry.ID, err.Error())
			r.totalFailed++
			retryInfo := fmt.Sprintf("retry %d/%d", entry.RetryCount+1, maxRetries)
			if entry.RetryCount+1 >= maxRetries {
				printWarn(fmt.Sprintf("Delivery %s... -> failed/ (%s): %s", truncate(entry.ID, 8), retryInfo, err.Error()))
			} else {
				backoff := computeBackoff(entry.RetryCount + 1)
				printWarn(fmt.Sprintf("Delivery %s... failed (%s), next retry in %.0fs: %s",
					truncate(entry.ID, 8), retryInfo, backoff.Seconds(), err.Error()))
			}
			continue
		}
		r.queue.Ack(entry.ID)
		r.totalSucceeded++
	}
}

func (r *DeliveryRunner) Stop() {
	if r.stopCh != nil {
		close(r.stopCh)
		r.stopCh = nil
	}
}

func (r *DeliveryRunner) GetStats() DeliveryStats {
	return DeliveryStats{
		Pending:        len(r.queue.LoadPending()),
		Failed:         len(r.queue.LoadFailed()),
		TotalAttempted: r.totalAttempted,
		TotalSucceeded: r.totalSucceeded,
		TotalFailed:    r.totalFailed,
	}
}

type MockDeliveryChannel struct {
	name     string
	failRate float64
	sent     []map[string]any
}

func NewMockDeliveryChannel(name string, failRate float64) *MockDeliveryChannel {
	return &MockDeliveryChannel{name: name, failRate: failRate, sent: []map[string]any{}}
}

func (m *MockDeliveryChannel) Send(to, text string) error {
	if rand.Float64() < m.failRate {
		return fmt.Errorf("[%s] simulated delivery failure to %s", m.name, to)
	}
	m.sent = append(m.sent, map[string]any{
		"to":   to,
		"text": text,
		"time": nowUnix(),
	})
	preview := strings.ReplaceAll(truncate(text, 60), "\n", " ")
	printDelivery(fmt.Sprintf("[%s] -> %s: %s...", m.name, to, preview))
	return nil
}

func (m *MockDeliveryChannel) SetFailRate(rate float64) {
	if rate < 0 {
		rate = 0
	}
	if rate > 1 {
		rate = 1
	}
	m.failRate = rate
}

type HeartbeatRunner struct {
	queue    *DeliveryQueue
	channel  string
	to       string
	interval time.Duration
	stopCh   chan struct{}
	laneLock sync.Mutex
	lastRun  time.Time
	runCount int
	enabled  bool
}

type HeartbeatStatus struct {
	Enabled  bool
	Interval float64
	RunCount int
	LastRun  string
}

func NewHeartbeatRunner(queue *DeliveryQueue, channel, to string, intervalSeconds float64) *HeartbeatRunner {
	if intervalSeconds <= 0 {
		intervalSeconds = 60
	}
	return &HeartbeatRunner{
		queue:    queue,
		channel:  channel,
		to:       to,
		interval: time.Duration(intervalSeconds * float64(time.Second)),
	}
}

func (h *HeartbeatRunner) Start() {
	h.enabled = true
	h.stopCh = make(chan struct{})
	go h.loop()
}

func (h *HeartbeatRunner) loop() {
	timer := time.NewTicker(h.interval)
	defer timer.Stop()
	for {
		select {
		case <-timer.C:
			if h.enabled {
				h.Trigger()
			}
		case <-h.stopCh:
			return
		}
	}
}

func (h *HeartbeatRunner) Trigger() {
	h.laneLock.Lock()
	defer h.laneLock.Unlock()
	h.lastRun = time.Now()
	h.runCount++
	text := fmt.Sprintf("[Heartbeat #%d] System check at %s -- all OK.", h.runCount, h.lastRun.Format("15:04:05"))
	for _, chunk := range ChunkMessage(text, h.channel) {
		h.queue.Enqueue(h.channel, h.to, chunk)
	}
	printInfo(fmt.Sprintf("  %s[heartbeat]%s triggered #%d", magenta, reset, h.runCount))
}

func (h *HeartbeatRunner) Stop() {
	if h.stopCh != nil {
		close(h.stopCh)
		h.stopCh = nil
	}
}

func (h *HeartbeatRunner) GetStatus() HeartbeatStatus {
	lastRun := "never"
	if !h.lastRun.IsZero() {
		lastRun = h.lastRun.Format("15:04:05")
	}
	return HeartbeatStatus{
		Enabled:  h.enabled,
		Interval: h.interval.Seconds(),
		RunCount: h.runCount,
		LastRun:  lastRun,
	}
}

func randomID(n int) string {
	const alphabet = "0123456789abcdef"
	buf := make([]byte, n)
	for i := range buf {
		buf[i] = alphabet[rand.Intn(len(alphabet))]
	}
	return string(buf)
}
