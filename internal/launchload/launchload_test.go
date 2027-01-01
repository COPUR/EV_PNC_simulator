package launchload_test

import (
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/COPUR/EV_PNC_simulator/internal/launchload"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve caller path")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

func TestPLT52GherkinProfileAndLaunchVolumeLoadTest(t *testing.T) {
	root := repoRoot(t)

	featurePath := filepath.Join(root, "features", "plt", "85_launch_volume_load_test.feature")
	rawFeature, err := os.ReadFile(featurePath)
	if err != nil {
		t.Fatalf("expected Gherkin feature at %s: %v", featurePath, err)
	}
	featureText := string(rawFeature)
	for _, token := range []string{
		"@PLT-52",
		"@P6-01",
		"@UC-PLT-15",
		"@PLT-FS-06",
		"@PLT-F85",
		"/plt/baseline-load-sizing/evpnc-platform-infra/mvp-1/launch-volume-load-test/v01/run-launch-load-test",
	} {
		if !strings.Contains(featureText, token) {
			t.Errorf("Gherkin feature missing required traceability token %q", token)
		}
	}

	profilePath := filepath.Join(root, "load", "p6-01-launch-volume-profile.json")
	profile, err := launchload.LoadProfile(profilePath)
	if err != nil {
		t.Fatalf("LoadProfile failed: %v", err)
	}
	if err := launchload.ValidateProfile(profile); err != nil {
		t.Fatalf("ValidateProfile failed: %v", err)
	}

	// Execute live concurrent HTTP load test against a fast mock charging session endpoint.
	var seq atomic.Int64
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seq.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status_code":1000,"data":{"result":"ACCEPTED"}}`))
	})

	result, err := launchload.RunLaunchLoadTest(profile, handler)
	if err != nil {
		t.Fatalf("RunLaunchLoadTest failed: %v", err)
	}
	if result.TotalSessions != profile.TotalSessions || result.ErrorCount != 0 {
		t.Fatalf("unexpected load test counts: %+v", result)
	}
	if result.AchievedSessionsPerSec < profile.TargetSessionsPerSec {
		t.Fatalf("achieved %.2f sess/s below target %.2f sess/s", result.AchievedSessionsPerSec, profile.TargetSessionsPerSec)
	}
	if result.P99LatencyMs > profile.P99SLOMs {
		t.Fatalf("P99 %.2fms exceeds SLO %.2fms", result.P99LatencyMs, profile.P99SLOMs)
	}

	// Idempotency: second run succeeds cleanly with same total sessions and zero errors.
	result2, err := launchload.RunLaunchLoadTest(profile, handler)
	if err != nil || result2.TotalSessions != result.TotalSessions || result2.ErrorCount != 0 {
		t.Fatalf("second RunLaunchLoadTest failed: res=%+v err=%v", result2, err)
	}
}

func TestPLT52FailClosedSLOBreachAndUncardedBottlenecks(t *testing.T) {
	root := repoRoot(t)
	base, err := launchload.LoadProfile(filepath.Join(root, "load", "p6-01-launch-volume-profile.json"))
	if err != nil {
		t.Fatalf("LoadProfile failed: %v", err)
	}

	t.Run("missing or malformed profile fails closed", func(t *testing.T) {
		if _, err := launchload.LoadProfile(filepath.Join(t.TempDir(), "missing.json")); err == nil {
			t.Fatal("expected missing profile to fail closed")
		}
		bad := filepath.Join(t.TempDir(), "bad.json")
		_ = os.WriteFile(bad, []byte(`{"unknown_field":1}`), 0o600)
		if _, err := launchload.LoadProfile(bad); err == nil {
			t.Fatal("expected unknown JSON field to fail closed")
		}
	})

	t.Run("invalid profile parameters or uncarded bottleneck fail closed", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			mutate func(*launchload.Profile)
		}{
			{"zero target sps", func(p *launchload.Profile) { p.TargetSessionsPerSec = 0 }},
			{"zero p99 slo", func(p *launchload.Profile) { p.P99SLOMs = 0 }},
			{"zero concurrency", func(p *launchload.Profile) { p.Concurrency = 0 }},
			{"zero total sessions", func(p *launchload.Profile) { p.TotalSessions = 0 }},
			{"open uncarded bottleneck", func(p *launchload.Profile) {
				p.Bottlenecks = append(p.Bottlenecks, launchload.Bottleneck{
					ID: "BN-99", Component: "hub-gateway", Status: "open",
				})
			}},
			{"carded bottleneck missing ref", func(p *launchload.Profile) {
				p.Bottlenecks[0].Status = "carded"
				p.Bottlenecks[0].ResolutionRef = ""
			}},
		} {
			mut := base.Clone()
			tc.mutate(&mut)
			if err := launchload.ValidateProfile(mut); err == nil {
				t.Errorf("%s: expected ValidateProfile to fail closed", tc.name)
			}
		}
	})

	t.Run("P99 SLO breach fails closed", func(t *testing.T) {
		tight := base.Clone()
		tight.TotalSessions = 12
		tight.Concurrency = 4
		tight.TargetSessionsPerSec = 1.0
		tight.P99SLOMs = 5.0
		slowHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(15 * time.Millisecond)
			w.WriteHeader(http.StatusOK)
		})
		if _, err := launchload.RunLaunchLoadTest(tight, slowHandler); err == nil {
			t.Fatal("expected slow handler breaching P99 SLO to fail closed")
		}
	})

	t.Run("error budget breach and nil handler fail closed", func(t *testing.T) {
		small := base.Clone()
		small.TotalSessions = 10
		small.Concurrency = 2
		small.TargetSessionsPerSec = 1.0
		errHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		})
		if _, err := launchload.RunLaunchLoadTest(small, errHandler); err == nil {
			t.Fatal("expected 503 error storm to fail closed")
		}
		if _, err := launchload.RunLaunchLoadTest(small, nil); err == nil {
			t.Fatal("expected nil handler to fail closed")
		}
	})
}
