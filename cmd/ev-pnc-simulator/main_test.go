package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"testing"
	"time"
)

func TestParseConfigDefaultsEnvAndFailClosed(t *testing.T) {
	// Default mode is cpo so Dockerfile CMD works out of the box
	cfg, err := ParseConfig([]string{"--host", "0.0.0.0", "--port", "8080"}, func(string) string { return "" })
	if err != nil {
		t.Fatalf("ParseConfig default error: %v", err)
	}
	if cfg.Mode != "cpo" || cfg.Host != "0.0.0.0" || cfg.Port != 8080 {
		t.Fatalf("unexpected default cfg: %+v", cfg)
	}

	// Env overrides (Twelve-Factor)
	env := map[string]string{
		"SIMULATOR_MODE":              "cpo",
		"SIMULATOR_HOST":              "127.0.0.1",
		"SIMULATOR_PORT":              "8099",
		"SIMULATOR_SCENARIO":          "late_cdr",
		"SIMULATOR_LATE_CDR_DELAY_MS": "250",
		"SIMULATOR_BASE_URL":          "http://sim.internal:8099",
	}
	cfgEnv, err := ParseConfig(nil, func(k string) string { return env[k] })
	if err != nil {
		t.Fatalf("ParseConfig env error: %v", err)
	}
	if cfgEnv.Port != 8099 || cfgEnv.Scenario != "late_cdr" || cfgEnv.LateCDRDelayMS != 250 || cfgEnv.BaseURL != "http://sim.internal:8099" {
		t.Fatalf("unexpected env cfg: %+v", cfgEnv)
	}

	// Fail closed on conflicting modes, invalid port, or unknown scenario
	badCases := [][]string{
		{"--cpo", "--hubject"},
		{"--port", "0"},
		{"--port", "70000"},
		{"--cpo", "--scenario", "invalid_name"},
		{"--cpo", "--late-cdr-delay-ms", "-5"},
	}
	for _, args := range badCases {
		if _, err := ParseConfig(args, func(string) string { return "" }); err == nil {
			t.Fatalf("expected error for args %v", args)
		}
	}
}

func TestRunCPOScenariosCLIAllAndSingle(t *testing.T) {
	var stdout, stderr bytes.Buffer
	cfg, err := ParseConfig([]string{"--cpo", "--scenario", "all"}, func(string) string { return "" })
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if err := Run(context.Background(), cfg, &stdout, &stderr); err != nil {
		t.Fatalf("Run --scenario all error: %v stderr=%s", err, stderr.String())
	}
	var report struct {
		Status  string           `json:"status"`
		Results []map[string]any `json:"results"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatalf("unmarshal stdout %q: %v", stdout.String(), err)
	}
	if report.Status != "passed" || len(report.Results) != 3 {
		t.Fatalf("unexpected CLI scenario report: %+v", report)
	}
}

func TestRunCPOHTTPServerHealthAndGracefulShutdown(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen ephemeral: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cfg, err := ParseConfig([]string{"--cpo", "--host", "127.0.0.1", "--port", fmt.Sprintf("%d", port)}, func(string) string { return "" })
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	var stdout, stderr bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, cfg, &stdout, &stderr)
	}()

	url := fmt.Sprintf("http://127.0.0.1:%d/_mock/health", port)
	var ok bool
	for i := 0; i < 40; i++ {
		resp, err := http.Get(url)
		if err == nil && resp.StatusCode == http.StatusOK {
			_ = resp.Body.Close()
			ok = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !ok {
		cancel()
		t.Fatalf("CPO server failed to become healthy at %s; stderr=%s", url, stderr.String())
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("server returned error on shutdown: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("server did not shut down cleanly")
	}
}
