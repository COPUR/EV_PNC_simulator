// Package launchload implements the P6-01 / PLT-52 launch-volume simulator load test,
// P99 latency SLO enforcement, and bottleneck disposition gate.
package launchload

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// Bottleneck records a performance bottleneck observed during launch-volume testing.
type Bottleneck struct {
	ID            string `json:"id"`
	Component     string `json:"component"`
	Summary       string `json:"summary"`
	Status        string `json:"status"` // "fixed" | "carded"
	ResolutionRef string `json:"resolution_ref"`
}

// Profile defines the P6-01 launch-volume target throughput, SLOs, and bottleneck register.
type Profile struct {
	SchemaVersion          string       `json:"schema_version"`
	CardID                 string       `json:"card_id"`
	BacklogCode            string       `json:"backlog_code"`
	UseCaseID              string       `json:"use_case_id"`
	FeatureSetID           string       `json:"feature_set_id"`
	FeatureID              string       `json:"feature_id"`
	WorkflowID             string       `json:"workflow_id"`
	BusinessModelReference string       `json:"business_model_reference"`
	TargetSessionsPerSec   float64      `json:"target_sessions_per_sec"`
	P99SLOMs               float64      `json:"p99_slo_ms"`
	MaxErrorRatePct        float64      `json:"max_error_rate_pct"`
	Concurrency            int          `json:"concurrency"`
	TotalSessions          int          `json:"total_sessions"`
	Bottlenecks            []Bottleneck `json:"bottlenecks"`
}

// Clone returns a deep copy of Profile for safe mutation tests.
func (p Profile) Clone() Profile {
	cp := p
	cp.Bottlenecks = slices.Clone(p.Bottlenecks)
	return cp
}

// LoadResult summarizes a live concurrent launch-volume test run.
type LoadResult struct {
	TotalSessions          int
	ErrorCount             int
	ErrorRatePct           float64
	ElapsedSeconds         float64
	AchievedSessionsPerSec float64
	P50LatencyMs           float64
	P95LatencyMs           float64
	P99LatencyMs           float64
}

// LoadProfile reads and strictly decodes load/p6-01-launch-volume-profile.json.
func LoadProfile(path string) (Profile, error) {
	var p Profile
	raw, err := os.ReadFile(path)
	if err != nil {
		return p, fmt.Errorf("read launch load profile %s: %w", path, err)
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return p, fmt.Errorf("decode launch load profile %s: %w", path, err)
	}
	return p, nil
}

// ValidateProfile checks business-model target thresholds and verifies every bottleneck is fixed or carded.
func ValidateProfile(p Profile) error {
	if p.TargetSessionsPerSec <= 0 {
		return fmt.Errorf("target_sessions_per_sec must be positive, got %v", p.TargetSessionsPerSec)
	}
	if p.P99SLOMs <= 0 {
		return fmt.Errorf("p99_slo_ms must be positive, got %v", p.P99SLOMs)
	}
	if p.MaxErrorRatePct < 0 || p.MaxErrorRatePct > 5.0 {
		return fmt.Errorf("max_error_rate_pct %v out of safe bounds [0, 5]", p.MaxErrorRatePct)
	}
	if p.Concurrency <= 0 || p.TotalSessions <= 0 {
		return fmt.Errorf("concurrency (%d) and total_sessions (%d) must be positive", p.Concurrency, p.TotalSessions)
	}
	for _, b := range p.Bottlenecks {
		if b.Status != "fixed" && b.Status != "carded" {
			return fmt.Errorf("bottleneck %q (%s) has status %q; every bottleneck must be fixed or carded", b.ID, b.Component, b.Status)
		}
		if strings.TrimSpace(b.ResolutionRef) == "" {
			return fmt.Errorf("bottleneck %q (%s) missing resolution_ref", b.ID, b.Component)
		}
	}
	return nil
}

// RunLaunchLoadTest executes concurrent HTTP session requests against targetHandler
// and enforces target sessions/sec, P99 latency SLO, and error-rate budget.
func RunLaunchLoadTest(p Profile, targetHandler http.Handler) (LoadResult, error) {
	var res LoadResult
	if err := ValidateProfile(p); err != nil {
		return res, err
	}
	if targetHandler == nil {
		return res, fmt.Errorf("targetHandler is required")
	}

	srv := httptest.NewServer(targetHandler)
	defer srv.Close()

	client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			MaxIdleConns:        p.Concurrency * 2,
			MaxIdleConnsPerHost: p.Concurrency * 2,
		},
	}
	defer client.CloseIdleConnections()

	jobs := make(chan int, p.TotalSessions)
	for i := 0; i < p.TotalSessions; i++ {
		jobs <- i
	}
	close(jobs)

	var mu sync.Mutex
	latencies := make([]float64, 0, p.TotalSessions)
	errCount := 0

	startAll := time.Now()
	var wg sync.WaitGroup
	for w := 0; w < p.Concurrency; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for seq := range jobs {
				payload, _ := json.Marshal(map[string]any{
					"session_id": fmt.Sprintf("SES-LAUNCH-%06d", seq),
					"command":    "START_SESSION",
				})
				t0 := time.Now()
				resp, err := client.Post(srv.URL+"/ocpi/2.2.1/commands/START_SESSION", "application/json", bytes.NewReader(payload))
				elapsedMs := float64(time.Since(t0).Nanoseconds()) / 1e6
				failed := false
				if err != nil {
					failed = true
				} else {
					resp.Body.Close()
					if resp.StatusCode < 200 || resp.StatusCode >= 300 {
						failed = true
					}
				}
				mu.Lock()
				latencies = append(latencies, elapsedMs)
				if failed {
					errCount++
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	elapsedSec := time.Since(startAll).Seconds()
	if elapsedSec <= 0 {
		elapsedSec = 0.0001
	}

	sort.Float64s(latencies)
	res = LoadResult{
		TotalSessions:          len(latencies),
		ErrorCount:             errCount,
		ErrorRatePct:           (float64(errCount) / float64(len(latencies))) * 100.0,
		ElapsedSeconds:         elapsedSec,
		AchievedSessionsPerSec: float64(len(latencies)) / elapsedSec,
		P50LatencyMs:           percentile(latencies, 0.50),
		P95LatencyMs:           percentile(latencies, 0.95),
		P99LatencyMs:           percentile(latencies, 0.99),
	}

	if res.ErrorRatePct > p.MaxErrorRatePct {
		return res, fmt.Errorf("error rate %.2f%% exceeds budget %.2f%%", res.ErrorRatePct, p.MaxErrorRatePct)
	}
	if res.P99LatencyMs > p.P99SLOMs {
		return res, fmt.Errorf("P99 latency %.2fms exceeds SLO %.2fms", res.P99LatencyMs, p.P99SLOMs)
	}
	if res.AchievedSessionsPerSec < p.TargetSessionsPerSec {
		return res, fmt.Errorf("achieved %.2f sessions/s below business target %.2f sessions/s", res.AchievedSessionsPerSec, p.TargetSessionsPerSec)
	}
	return res, nil
}

func percentile(sorted []float64, pct float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(math.Ceil(pct*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}
