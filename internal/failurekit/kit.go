// Package failurekit provides a reusable Kafka-style redelivery and consumer failure
// injection kit for EV PnC services: duplicate, reorder, crash-before-commit, poison
// message (with DLQ + debug consumer), slow consumer, and stopped-Kafka local read-model
// Plug&Charge authorization drills.
//
// Trace: PLT-4 / X-07 / UC-PLT-14 / PLT-FS-06 / PLT-F16
// WorkflowIdPattern: /plt/simulator-failure-kit/evpnc-platform-infra/mvp-1/consumer-redelivery-drills/v01/run-failure-kit
package failurekit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"
)

// WorkflowIDPattern is the canonical PLT-4 / UC-PLT-14 workflow trace identifier.
const WorkflowIDPattern = "/plt/simulator-failure-kit/evpnc-platform-infra/mvp-1/consumer-redelivery-drills/v01/run-failure-kit"

const (
	DrillDuplicate         = "duplicate"
	DrillReorder           = "reorder"
	DrillCrashBeforeCommit = "crash_before_commit"
	DrillPoisonMessage     = "poison_message"
	DrillSlowConsumer      = "slow_consumer"
	DrillStoppedKafka      = "stopped_kafka"
)

// ErrBrokerStopped indicates that the simulated Kafka broker is currently stopped.
var ErrBrokerStopped = errors.New("kafka broker is stopped")

// ErrPoisonMessage indicates an unprocessable payload that must be routed to DLQ.
var ErrPoisonMessage = errors.New("poison message")

// ErrSlowConsumerTimeout indicates consumer processing exceeded the configured poll SLA.
var ErrSlowConsumerTimeout = errors.New("slow consumer exceeded poll timeout")

// Message represents a single Kafka-style event record.
type Message struct {
	Topic    string
	Offset   int64
	Key      string
	EventID  string
	Sequence int64
	Headers  map[string]string
	Payload  []byte
}

// DLQRecord captures a dead-lettered message with its original headers and failure reason.
type DLQRecord struct {
	OriginalTopic string            `json:"original_topic"`
	Offset        int64             `json:"offset"`
	Key           string            `json:"key"`
	EventID       string            `json:"event_id"`
	Headers       map[string]string `json:"headers"`
	Reason        string            `json:"dead_letter_reason"`
	Payload       string            `json:"payload"`
}

// Consumer is the interface any EV PnC Kafka consumer implements to run under failurekit in CI.
type Consumer interface {
	Handle(ctx context.Context, msg Message) error
	Authorize(emaid string) string
	AppliedCount() int
	Reset()
}

// Broker simulates a single-partition Kafka topic with explicit commit, redelivery, DLQ, and stop/start.
type Broker struct {
	mu      sync.Mutex
	stopped bool
	queue   []Message
	cursor  int
	nextOff int64
	dlq     []DLQRecord
}

// NewBroker creates an empty running simulated Kafka broker.
func NewBroker() *Broker {
	return &Broker{}
}

// Stop halts the simulated Kafka broker (subsequent Publish/Poll fail with ErrBrokerStopped).
func (b *Broker) Stop() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.stopped = true
}

// Start resumes the simulated Kafka broker.
func (b *Broker) Start() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.stopped = false
}

// IsStopped reports whether the simulated Kafka broker is currently stopped.
func (b *Broker) IsStopped() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.stopped
}

// Publish appends a message to the broker queue unless stopped.
func (b *Broker) Publish(msg Message) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stopped {
		return ErrBrokerStopped
	}
	b.nextOff++
	msg.Offset = b.nextOff
	if msg.Headers == nil {
		msg.Headers = map[string]string{}
	}
	b.queue = append(b.queue, msg)
	return nil
}

// Poll returns the next uncommitted message without advancing the committed offset.
func (b *Broker) Poll() (*Message, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stopped {
		return nil, ErrBrokerStopped
	}
	if b.cursor >= len(b.queue) {
		return nil, nil
	}
	m := b.queue[b.cursor]
	return &m, nil
}

// Commit advances the committed offset cursor by one message.
func (b *Broker) Commit() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cursor < len(b.queue) {
		b.cursor++
	}
}

// RouteToDLQ records a dead-lettered message with enriched diagnostic headers and commits past it.
func (b *Broker) RouteToDLQ(msg Message, reason string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	hdrs := make(map[string]string, len(msg.Headers)+3)
	for k, v := range msg.Headers {
		hdrs[k] = v
	}
	hdrs["X-DLQ-Reason"] = reason
	hdrs["X-Original-Topic"] = msg.Topic
	if msg.EventID != "" {
		hdrs["X-Event-ID"] = msg.EventID
	}
	b.dlq = append(b.dlq, DLQRecord{
		OriginalTopic: msg.Topic,
		Offset:        msg.Offset,
		Key:           msg.Key,
		EventID:       msg.EventID,
		Headers:       hdrs,
		Reason:        reason,
		Payload:       string(msg.Payload),
	})
	if b.cursor < len(b.queue) {
		b.cursor++
	}
}

// DLQ returns a snapshot of all dead-lettered records.
func (b *Broker) DLQ() []DLQRecord {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]DLQRecord, len(b.dlq))
	copy(out, b.dlq)
	return out
}

// DrainBroker consumes all queued messages, routing poison errors to DLQ and committing healthy ones.
func DrainBroker(b *Broker, c Consumer) (int, error) {
	processed := 0
	for {
		msg, err := b.Poll()
		if err != nil {
			return processed, err
		}
		if msg == nil {
			return processed, nil
		}
		if err := c.Handle(context.Background(), *msg); err != nil {
			if errors.Is(err, ErrPoisonMessage) {
				b.RouteToDLQ(*msg, err.Error())
				processed++
				continue
			}
			return processed, err
		}
		b.Commit()
		processed++
	}
}

// PnCAuthorizeConsumer is a reference idempotent, sequence-guarded Plug&Charge consumer
// backed by a local read model that keeps answering Authorize() even when Kafka is stopped.
type PnCAuthorizeConsumer struct {
	mu           sync.RWMutex
	seenEvents   map[string]bool
	lastSeqByKey map[string]int64
	readModel    map[string]string // emaid -> "ACTIVE" | "REVOKED"
	appliedCount int
	artDelay     time.Duration
}

// NewPnCAuthorizeConsumer creates a fresh Plug&Charge authorize consumer with local read model.
func NewPnCAuthorizeConsumer() *PnCAuthorizeConsumer {
	c := &PnCAuthorizeConsumer{}
	c.Reset()
	return c
}

// Reset clears consumer state and local read model.
func (c *PnCAuthorizeConsumer) Reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seenEvents = map[string]bool{}
	c.lastSeqByKey = map[string]int64{}
	c.readModel = map[string]string{}
	c.appliedCount = 0
	c.artDelay = 0
}

// SetArtificialDelay configures simulated slow-consumer processing latency for the slow_consumer drill.
func (c *PnCAuthorizeConsumer) SetArtificialDelay(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.artDelay = d
}

// Handle processes one contract event idempotently with monotonic sequence guards and poison detection.
func (c *PnCAuthorizeConsumer) Handle(ctx context.Context, msg Message) error {
	c.mu.RLock()
	delay := c.artDelay
	c.mu.RUnlock()
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return fmt.Errorf("%w: %v", ErrSlowConsumerTimeout, ctx.Err())
		}
	}

	var ev struct {
		EMAID  string `json:"emaid"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(msg.Payload, &ev); err != nil {
		return fmt.Errorf("%w: invalid JSON payload: %v", ErrPoisonMessage, err)
	}
	if strings.TrimSpace(ev.EMAID) == "" || (ev.Status != "ACTIVE" && ev.Status != "REVOKED") {
		return fmt.Errorf("%w: missing emaid or invalid status %q", ErrPoisonMessage, ev.Status)
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if msg.EventID != "" && c.seenEvents[msg.EventID] {
		return nil // idempotent duplicate / post-crash replay
	}
	key := msg.Key
	if key == "" {
		key = ev.EMAID
	}
	if msg.Sequence > 0 && msg.Sequence <= c.lastSeqByKey[key] {
		if msg.EventID != "" {
			c.seenEvents[msg.EventID] = true
		}
		return nil // ignore stale out-of-order event
	}
	if msg.Sequence > 0 {
		c.lastSeqByKey[key] = msg.Sequence
	}
	if msg.EventID != "" {
		c.seenEvents[msg.EventID] = true
	}
	c.readModel[ev.EMAID] = ev.Status
	c.appliedCount++
	return nil
}

// Authorize answers Plug&Charge authorization purely from the local read model (survives Kafka outage).
func (c *PnCAuthorizeConsumer) Authorize(emaid string) string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	st, ok := c.readModel[emaid]
	if !ok {
		return "UNKNOWN"
	}
	if st == "ACTIVE" {
		return "ALLOWED"
	}
	return "BLOCKED"
}

// AppliedCount returns the number of non-duplicate, non-stale state transitions applied.
func (c *PnCAuthorizeConsumer) AppliedCount() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.appliedCount
}

// DebugDLQConsumer prints dead-lettered messages with sorted redacted headers and explicit DLQ reason.
type DebugDLQConsumer struct{}

var sensitiveHeaderSubstrings = []string{"auth", "secret", "token", "password", "api-key", "cookie"}

func redactHeaderValue(k, v string) string {
	lk := strings.ToLower(k)
	for _, sub := range sensitiveHeaderSubstrings {
		if strings.Contains(lk, sub) {
			return "***"
		}
	}
	return v
}

// DrainAndPrint prints each DLQ record's headers (redacted) and dead-letter reason to w.
func (DebugDLQConsumer) DrainAndPrint(records []DLQRecord, w io.Writer) int {
	for _, rec := range records {
		keys := make([]string, 0, len(rec.Headers))
		for k := range rec.Headers {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, fmt.Sprintf("%s=%s", k, redactHeaderValue(k, rec.Headers[k])))
		}
		_, _ = fmt.Fprintf(
			w,
			"TOPIC=%s OFFSET=%d EVENT_ID=%s DLQ_REASON=%q HEADERS=[%s]\n",
			rec.OriginalTopic, rec.Offset, rec.EventID, rec.Reason, strings.Join(parts, ", "),
		)
	}
	return len(records)
}

// SuiteConfig configures a CI failure-injection suite run.
type SuiteConfig struct {
	Drills              []string
	SlowConsumerDelay   time.Duration
	SlowConsumerTimeout time.Duration
}

// DefaultSuiteConfig returns the canonical 6-drill CI failure-injection suite configuration.
func DefaultSuiteConfig() SuiteConfig {
	return SuiteConfig{
		Drills: []string{
			DrillDuplicate,
			DrillReorder,
			DrillCrashBeforeCommit,
			DrillPoisonMessage,
			DrillSlowConsumer,
			DrillStoppedKafka,
		},
		SlowConsumerDelay:   25 * time.Millisecond,
		SlowConsumerTimeout: 5 * time.Millisecond,
	}
}

// DrillOutcome records the result of a single drill.
type DrillOutcome struct {
	Drill  string `json:"drill"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}

// SuiteReport summarizes a full consumer failure-injection CI run.
type SuiteReport struct {
	WorkflowID string         `json:"workflow_id"`
	Passed     int            `json:"passed"`
	Failed     int            `json:"failed"`
	Outcomes   []DrillOutcome `json:"outcomes"`
	DLQRecords []DLQRecord    `json:"dlq_records"`
}

// RunConsumerSuite executes the configured redelivery & failure drills against consumer.
func RunConsumerSuite(consumer Consumer, cfg SuiteConfig) (SuiteReport, error) {
	if consumer == nil {
		return SuiteReport{}, errors.New("consumer must not be nil")
	}
	if cfg.SlowConsumerTimeout <= 0 {
		return SuiteReport{}, errors.New("SlowConsumerTimeout must be > 0")
	}
	if len(cfg.Drills) == 0 {
		cfg.Drills = DefaultSuiteConfig().Drills
	}

	report := SuiteReport{WorkflowID: WorkflowIDPattern}
	for _, drill := range cfg.Drills {
		consumer.Reset()
		var detail string
		var dlq []DLQRecord
		var err error

		switch drill {
		case DrillDuplicate:
			detail, err = runDuplicateDrill(consumer)
		case DrillReorder:
			detail, err = runReorderDrill(consumer)
		case DrillCrashBeforeCommit:
			detail, err = runCrashBeforeCommitDrill(consumer)
		case DrillPoisonMessage:
			detail, dlq, err = runPoisonMessageDrill(consumer)
		case DrillSlowConsumer:
			detail, err = runSlowConsumerDrill(consumer, cfg)
		case DrillStoppedKafka:
			detail, err = runStoppedKafkaDrill(consumer)
		default:
			return SuiteReport{}, fmt.Errorf("unknown failure drill %q", drill)
		}

		report.DLQRecords = append(report.DLQRecords, dlq...)
		if err != nil {
			report.Failed++
			report.Outcomes = append(report.Outcomes, DrillOutcome{Drill: drill, Status: "failed", Detail: err.Error()})
		} else {
			report.Passed++
			report.Outcomes = append(report.Outcomes, DrillOutcome{Drill: drill, Status: "passed", Detail: detail})
		}
	}
	return report, nil
}

func runDuplicateDrill(c Consumer) (string, error) {
	b := NewBroker()
	msg := Message{
		Topic: "ev.pnc.contracts.v1", Key: "TR-TST-DUP-1", EventID: "evt-dup-1", Sequence: 1,
		Payload: []byte(`{"emaid":"TR-TST-DUP-1","status":"ACTIVE"}`),
	}
	_ = b.Publish(msg)
	_ = b.Publish(msg)
	if _, err := DrainBroker(b, c); err != nil {
		return "", err
	}
	if c.AppliedCount() != 1 || c.Authorize("TR-TST-DUP-1") != "ALLOWED" {
		return "", fmt.Errorf("duplicate drill expected 1 applied event and ALLOWED, got applied=%d auth=%s", c.AppliedCount(), c.Authorize("TR-TST-DUP-1"))
	}
	return "duplicate redelivery ignored idempotently", nil
}

func runReorderDrill(c Consumer) (string, error) {
	b := NewBroker()
	// Newer sequence 2 (REVOKED) arrives BEFORE stale sequence 1 (ACTIVE)
	_ = b.Publish(Message{
		Topic: "ev.pnc.contracts.v1", Key: "TR-TST-ORD-1", EventID: "evt-ord-2", Sequence: 2,
		Payload: []byte(`{"emaid":"TR-TST-ORD-1","status":"REVOKED"}`),
	})
	_ = b.Publish(Message{
		Topic: "ev.pnc.contracts.v1", Key: "TR-TST-ORD-1", EventID: "evt-ord-1", Sequence: 1,
		Payload: []byte(`{"emaid":"TR-TST-ORD-1","status":"ACTIVE"}`),
	})
	if _, err := DrainBroker(b, c); err != nil {
		return "", err
	}
	if c.Authorize("TR-TST-ORD-1") != "BLOCKED" || c.AppliedCount() != 1 {
		return "", fmt.Errorf("reorder drill expected BLOCKED and 1 applied, got auth=%s applied=%d", c.Authorize("TR-TST-ORD-1"), c.AppliedCount())
	}
	return "stale out-of-order event rejected without overwriting newer state", nil
}

func runCrashBeforeCommitDrill(c Consumer) (string, error) {
	b := NewBroker()
	_ = b.Publish(Message{
		Topic: "ev.pnc.contracts.v1", Key: "TR-TST-CR-1", EventID: "evt-crash-1", Sequence: 1,
		Payload: []byte(`{"emaid":"TR-TST-CR-1","status":"ACTIVE"}`),
	})
	// First poll: process succeeds, then simulate crash BEFORE b.Commit()
	msg, err := b.Poll()
	if err != nil || msg == nil {
		return "", fmt.Errorf("initial poll failed: %v", err)
	}
	if err := c.Handle(context.Background(), *msg); err != nil {
		return "", err
	}
	// Crash before commit -> broker redelivers the same uncommitted offset on restart
	if _, err := DrainBroker(b, c); err != nil {
		return "", err
	}
	if c.AppliedCount() != 1 || c.Authorize("TR-TST-CR-1") != "ALLOWED" {
		return "", fmt.Errorf("crash_before_commit expected 1 applied and ALLOWED, got applied=%d", c.AppliedCount())
	}
	return "uncommitted replay after crash recovered with zero duplicate effects", nil
}

func runPoisonMessageDrill(c Consumer) (string, []DLQRecord, error) {
	b := NewBroker()
	_ = b.Publish(Message{
		Topic: "ev.pnc.contracts.v1", Key: "TR-TST-BAD-1", EventID: "evt-poison-1", Sequence: 1,
		Headers: map[string]string{
			"X-Correlation-ID": "corr-poison-01",
			"Authorization":    "Bearer dummy-secret-bearer",
		},
		Payload: []byte(`{corrupt-json`),
	})
	_ = b.Publish(Message{
		Topic: "ev.pnc.contracts.v1", Key: "TR-TST-OK-1", EventID: "evt-after-poison", Sequence: 1,
		Payload: []byte(`{"emaid":"TR-TST-OK-1","status":"ACTIVE"}`),
	})
	if _, err := DrainBroker(b, c); err != nil {
		return "", nil, err
	}
	dlq := b.DLQ()
	if len(dlq) != 1 || c.Authorize("TR-TST-OK-1") != "ALLOWED" {
		return "", dlq, fmt.Errorf("poison_message expected 1 DLQ and healthy follow-up ALLOWED, got dlq=%d auth=%s", len(dlq), c.Authorize("TR-TST-OK-1"))
	}
	return "poison message routed to DLQ without blocking healthy follow-up", dlq, nil
}

func runSlowConsumerDrill(c Consumer, cfg SuiteConfig) (string, error) {
	if pnc, ok := c.(*PnCAuthorizeConsumer); ok {
		pnc.SetArtificialDelay(cfg.SlowConsumerDelay)
		defer pnc.SetArtificialDelay(0)
	}
	ctx, cancel := context.WithTimeout(context.Background(), cfg.SlowConsumerTimeout)
	defer cancel()
	err := c.Handle(ctx, Message{
		Topic: "ev.pnc.contracts.v1", Key: "TR-TST-SLOW-1", EventID: "evt-slow-1", Sequence: 1,
		Payload: []byte(`{"emaid":"TR-TST-SLOW-1","status":"ACTIVE"}`),
	})
	if !errors.Is(err, ErrSlowConsumerTimeout) {
		return "", fmt.Errorf("slow_consumer expected ErrSlowConsumerTimeout, got %v", err)
	}
	return "slow consumer timeout detected cleanly within poll SLA", nil
}

func runStoppedKafkaDrill(c Consumer) (string, error) {
	b := NewBroker()
	_ = b.Publish(Message{
		Topic: "ev.pnc.contracts.v1", Key: "TR-TST-OFF-1", EventID: "evt-off-1", Sequence: 1,
		Payload: []byte(`{"emaid":"TR-TST-OFF-1","status":"ACTIVE"}`),
	})
	if _, err := DrainBroker(b, c); err != nil {
		return "", err
	}
	b.Stop()
	if _, err := b.Poll(); !errors.Is(err, ErrBrokerStopped) {
		return "", fmt.Errorf("expected ErrBrokerStopped while Kafka stopped, got %v", err)
	}
	if c.Authorize("TR-TST-OFF-1") != "ALLOWED" {
		return "", fmt.Errorf("stopped_kafka expected ALLOWED from local read model, got %s", c.Authorize("TR-TST-OFF-1"))
	}
	return "Plug&Charge authorize answered from local read model while Kafka stopped", nil
}
