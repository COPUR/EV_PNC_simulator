package failurekit

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPLT4GherkinFeatureExistsWithTraceability(t *testing.T) {
	path := filepath.Join("..", "..", "features", "plt", "16_simulator_failure_injection_kit.feature")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read feature: %v", err)
	}
	text := string(raw)
	for _, tok := range []string{
		"@PLT-4", "@UC-PLT-14", "@PLT-FS-06", "@PLT-F16",
		WorkflowIDPattern, "duplicate", "reorder", "crash_before_commit",
		"poison_message", "slow_consumer", "dead-letter", "local read model",
	} {
		if !strings.Contains(text, tok) {
			t.Fatalf("feature missing %q", tok)
		}
	}
	if strings.Contains(text, "is implemented as described") || strings.Contains(text, "handles that input") {
		t.Fatalf("boilerplate Gherkin forbidden")
	}
}

func TestRunAllFiveFailureDrillsAndDebugDLQConsumer(t *testing.T) {
	cfg := DefaultSuiteConfig()
	cfg.SlowConsumerDelay = 15 * time.Millisecond
	cfg.SlowConsumerTimeout = 5 * time.Millisecond

	c1 := NewPnCAuthorizeConsumer()
	rep1, err := RunConsumerSuite(c1, cfg)
	if err != nil {
		t.Fatalf("RunConsumerSuite run 1: %v", err)
	}
	if rep1.Failed != 0 || rep1.Passed != 6 {
		t.Fatalf("expected 6 passed drills (5 redelivery + stopped_kafka), got %+v", rep1)
	}
	if rep1.WorkflowID != WorkflowIDPattern {
		t.Fatalf("unexpected workflow_id: %s", rep1.WorkflowID)
	}

	// Idempotent second run on fresh consumer produces identical counts
	c2 := NewPnCAuthorizeConsumer()
	rep2, err := RunConsumerSuite(c2, cfg)
	if err != nil || rep2.Passed != rep1.Passed || rep2.Failed != 0 {
		t.Fatalf("idempotent re-run mismatch: rep2=%+v err=%v", rep2, err)
	}

	// Debug consumer prints headers (with Authorization redacted) and dead-letter reason
	var buf bytes.Buffer
	printed := DebugDLQConsumer{}.DrainAndPrint(rep1.DLQRecords, &buf)
	if printed < 1 {
		t.Fatalf("expected >= 1 DLQ record printed, got %d", printed)
	}
	out := buf.String()
	for _, want := range []string{"DLQ_REASON=", "X-Correlation-ID=", "X-Event-ID=", "Authorization=***"} {
		if !strings.Contains(out, want) {
			t.Fatalf("debug DLQ output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "dummy-secret-bearer") {
		t.Fatalf("debug DLQ consumer leaked sensitive Authorization header:\n%s", out)
	}
}

func TestStoppedKafkaStillAnswersPnCAuthorizeFromLocalReadModel(t *testing.T) {
	broker := NewBroker()
	consumer := NewPnCAuthorizeConsumer()

	// Project active and revoked contracts while Kafka is healthy
	_ = broker.Publish(Message{
		Topic:    "ev.pnc.contracts.v1",
		Key:      "TR-TST-C00001-1",
		EventID:  "evt-active-1",
		Sequence: 1,
		Payload:  []byte(`{"emaid":"TR-TST-C00001-1","status":"ACTIVE"}`),
	})
	_ = broker.Publish(Message{
		Topic:    "ev.pnc.contracts.v1",
		Key:      "TR-TST-C00002-2",
		EventID:  "evt-revoked-1",
		Sequence: 1,
		Payload:  []byte(`{"emaid":"TR-TST-C00002-2","status":"REVOKED"}`),
	})

	if _, err := DrainBroker(broker, consumer); err != nil {
		t.Fatalf("DrainBroker: %v", err)
	}

	// Stop Kafka broker
	broker.Stop()
	if !broker.IsStopped() {
		t.Fatalf("expected broker stopped")
	}
	if _, err := broker.Poll(); !errors.Is(err, ErrBrokerStopped) {
		t.Fatalf("expected ErrBrokerStopped on Poll, got %v", err)
	}
	if err := broker.Publish(Message{Topic: "ev.pnc.contracts.v1", EventID: "evt-down"}); !errors.Is(err, ErrBrokerStopped) {
		t.Fatalf("expected ErrBrokerStopped on Publish, got %v", err)
	}

	// Plug&Charge authorize MUST still answer from local read model while Kafka is down
	if got := consumer.Authorize("TR-TST-C00001-1"); got != "ALLOWED" {
		t.Fatalf("expected ALLOWED from local read model, got %q", got)
	}
	if got := consumer.Authorize("TR-TST-C00002-2"); got != "BLOCKED" {
		t.Fatalf("expected BLOCKED from local read model, got %q", got)
	}
	if got := consumer.Authorize("TR-TST-UNKNOWN"); got != "UNKNOWN" {
		t.Fatalf("expected UNKNOWN from local read model, got %q", got)
	}

	// Restarting broker restores normal polling
	broker.Start()
	if broker.IsStopped() {
		t.Fatalf("expected broker running after Start")
	}
}

func TestFailureKitFailsClosedOnInvalidInputs(t *testing.T) {
	if _, err := RunConsumerSuite(nil, DefaultSuiteConfig()); err == nil {
		t.Fatalf("expected error for nil consumer")
	}
	badTimeout := DefaultSuiteConfig()
	badTimeout.SlowConsumerTimeout = 0
	if _, err := RunConsumerSuite(NewPnCAuthorizeConsumer(), badTimeout); err == nil {
		t.Fatalf("expected error for non-positive SlowConsumerTimeout")
	}
	badDrill := DefaultSuiteConfig()
	badDrill.Drills = []string{"nonexistent_drill"}
	if _, err := RunConsumerSuite(NewPnCAuthorizeConsumer(), badDrill); err == nil {
		t.Fatalf("expected error for unknown drill name")
	}
}
