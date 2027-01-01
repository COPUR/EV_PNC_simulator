// Command ev-pnc-simulator runs the EV PnC Hubject, GIREVE, or OCPI 2.2.1 CPO simulator
// in HTTP server mode (including inside CI containers) or executes scripted CPO CI scenarios.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/COPUR/EV_PNC_simulator/internal/contracts"
	"github.com/COPUR/EV_PNC_simulator/internal/cpo"
	"github.com/COPUR/EV_PNC_simulator/internal/gireve"
	"github.com/COPUR/EV_PNC_simulator/internal/hubject"
)

// Config holds Twelve-Factor runtime settings parsed from CLI flags and environment variables.
type Config struct {
	Mode           string
	Host           string
	Port           int
	BaseURL        string
	Scenario       string
	LateCDRDelayMS int
	ContractsDir   string
}

// ParseConfig parses CLI flags and SIMULATOR_* environment overrides and validates them fail-closed.
func ParseConfig(args []string, getenv func(string) string) (Config, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	cfg := Config{
		Mode:         strings.ToLower(strings.TrimSpace(getenv("SIMULATOR_MODE"))),
		Host:         strings.TrimSpace(getenv("SIMULATOR_HOST")),
		Port:         8080,
		BaseURL:      strings.TrimSpace(getenv("SIMULATOR_BASE_URL")),
		Scenario:     strings.ToLower(strings.TrimSpace(getenv("SIMULATOR_SCENARIO"))),
		ContractsDir: strings.TrimSpace(getenv("EV_PNC_CONTRACTS_DIR")),
	}
	if cfg.Host == "" {
		cfg.Host = "0.0.0.0"
	}
	if rawPort := strings.TrimSpace(getenv("SIMULATOR_PORT")); rawPort != "" {
		p, err := strconv.Atoi(rawPort)
		if err != nil {
			return Config{}, fmt.Errorf("invalid SIMULATOR_PORT %q: %w", rawPort, err)
		}
		cfg.Port = p
	}
	if rawDelay := strings.TrimSpace(getenv("SIMULATOR_LATE_CDR_DELAY_MS")); rawDelay != "" {
		d, err := strconv.Atoi(rawDelay)
		if err != nil {
			return Config{}, fmt.Errorf("invalid SIMULATOR_LATE_CDR_DELAY_MS %q: %w", rawDelay, err)
		}
		cfg.LateCDRDelayMS = d
	}

	fs := flag.NewFlagSet("ev-pnc-simulator", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var useCPO, useHubject, useGireve bool
	fs.BoolVar(&useCPO, "cpo", false, "run OCPI 2.2.1 CPO simulator")
	fs.BoolVar(&useHubject, "hubject", false, "run Hubject OICP/OPCP mock")
	fs.BoolVar(&useGireve, "gireve", false, "run GIREVE OCPI/PNCP mock")
	fs.StringVar(&cfg.Host, "host", cfg.Host, "listen host")
	fs.IntVar(&cfg.Port, "port", cfg.Port, "listen port")
	fs.StringVar(&cfg.BaseURL, "base-url", cfg.BaseURL, "advertised base URL")
	fs.StringVar(&cfg.Scenario, "scenario", cfg.Scenario, "scripted CPO scenario to run (happy_path, rejected_start, late_cdr, all)")
	fs.IntVar(&cfg.LateCDRDelayMS, "late-cdr-delay-ms", cfg.LateCDRDelayMS, "late CDR emission delay in milliseconds")
	fs.StringVar(&cfg.ContractsDir, "contracts-dir", cfg.ContractsDir, "path to pinned hub contracts directory")

	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}

	modeFlags := 0
	if useCPO {
		modeFlags++
		cfg.Mode = "cpo"
	}
	if useHubject {
		modeFlags++
		cfg.Mode = "hubject"
	}
	if useGireve {
		modeFlags++
		cfg.Mode = "gireve"
	}
	if modeFlags > 1 {
		return Config{}, errors.New("specify at most one of --cpo, --hubject, --gireve")
	}
	if cfg.Mode == "" {
		cfg.Mode = "cpo"
	}
	switch cfg.Mode {
	case "cpo", "hubject", "gireve":
	default:
		return Config{}, fmt.Errorf("unsupported mode %q (valid: cpo, hubject, gireve)", cfg.Mode)
	}
	if cfg.Port < 1 || cfg.Port > 65535 {
		return Config{}, fmt.Errorf("port %d out of range [1, 65535]", cfg.Port)
	}
	if cfg.LateCDRDelayMS < 0 {
		return Config{}, fmt.Errorf("late-cdr-delay-ms %d must be >= 0", cfg.LateCDRDelayMS)
	}
	cfg.Scenario = strings.ToLower(strings.TrimSpace(cfg.Scenario))
	if cfg.Scenario != "" {
		if cfg.Mode != "cpo" {
			return Config{}, errors.New("--scenario is only supported in --cpo mode")
		}
		valid := map[string]bool{
			"all":                     true,
			cpo.ScenarioHappyPath:     true,
			cpo.ScenarioRejectedStart: true,
			cpo.ScenarioLateCDR:       true,
		}
		if !valid[cfg.Scenario] {
			return Config{}, fmt.Errorf("unknown scenario %q", cfg.Scenario)
		}
	}
	if cfg.BaseURL == "" {
		host := cfg.Host
		if host == "0.0.0.0" || host == "" {
			host = "127.0.0.1"
		}
		cfg.BaseURL = fmt.Sprintf("http://%s:%d", host, cfg.Port)
	}
	return cfg, nil
}

// Run executes either the scripted CPO CI scenarios or the configured HTTP simulator server until ctx is cancelled.
func Run(ctx context.Context, cfg Config, stdout, stderr io.Writer) error {
	if cfg.Scenario != "" {
		var toRun []string
		if cfg.Scenario == "all" {
			toRun = cpo.AvailableScenarios()
		} else {
			toRun = []string{cfg.Scenario}
		}
		results := make([]cpo.ScenarioResult, 0, len(toRun))
		for _, name := range toRun {
			h, sim, _ := cpo.NewHandler(cfg.BaseURL)
			if cfg.LateCDRDelayMS > 0 {
				sim.SetLateCDRDelay(time.Duration(cfg.LateCDRDelayMS) * time.Millisecond)
			}
			res, err := cpo.RunScenario(h, sim, name)
			if err != nil {
				return err
			}
			results = append(results, res)
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(map[string]any{
			"status":      "passed",
			"workflow_id": cpo.WorkflowIDPattern,
			"results":     results,
		})
	}

	handler, err := buildHandler(cfg)
	if err != nil {
		return err
	}

	addr := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	srv := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stderr, "ev-pnc-simulator mode=%s addr=%s\n", cfg.Mode, ln.Addr().String())

	errCh := make(chan error, 1)
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	select {
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
		return <-errCh
	case err := <-errCh:
		return err
	}
}

func buildHandler(cfg Config) (http.Handler, error) {
	switch cfg.Mode {
	case "cpo":
		h, sim, _ := cpo.NewHandler(cfg.BaseURL)
		if cfg.LateCDRDelayMS > 0 {
			sim.SetLateCDRDelay(time.Duration(cfg.LateCDRDelayMS) * time.Millisecond)
		}
		return h, nil
	case "hubject":
		store, err := contracts.Open(cfg.ContractsDir)
		if err != nil {
			return nil, err
		}
		h, _, err := hubject.NewHandler(store, hubject.Options{})
		return h, err
	case "gireve":
		store, err := contracts.Open(cfg.ContractsDir)
		if err != nil {
			return nil, err
		}
		h, _, err := gireve.NewHandler(store, gireve.Options{BaseURL: cfg.BaseURL})
		return h, err
	default:
		return nil, fmt.Errorf("unsupported mode %q", cfg.Mode)
	}
}

func runCLI(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	cfg, err := ParseConfig(args, getenv)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "config error: %v\n", err)
		return 2
	}
	if err := Run(ctx, cfg, stdout, stderr); err != nil {
		_, _ = fmt.Fprintf(stderr, "simulator error: %v\n", err)
		return 1
	}
	return 0
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(runCLI(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}
