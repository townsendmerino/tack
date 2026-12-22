// Command macsoak is G4's Mac soak harness (DESIGN §8.1): it runs sustained decode turns interspersed with long
// prefill bursts against a supervised goinfer-serve child (or an already-running local server) while sampling the
// child's live Darwin physical footprint and cumulative disk reads (proc.Footprint), macOS memory pressure
// (models.MemoryPressure), macOS thermal pressure (models.ThermalPressure), and decode throughput drift.
//
// Supervised child mode:
//
//	go run ./tools/macsoak -goinfer-serve /path/goinfer-serve -model-path /path/model.gguf [-duration 30m]
//
// Running server mode:
//
//	go run ./tools/macsoak -url http://127.0.0.1:8080 -pid 12345 [-kind goinfer|openai] [-turns 20]
//
// It ends with one VERDICT: line (tools/gate).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/townsendmerino/tack/internal/models"
	"github.com/townsendmerino/tack/internal/proc"
	"github.com/townsendmerino/tack/internal/server"
	"github.com/townsendmerino/tack/internal/server/goinfer"
	"github.com/townsendmerino/tack/internal/server/openai"
	"github.com/townsendmerino/tack/tools/gate"
)

const bytesPerMiB = 1024 * 1024

type soakConfig struct {
	model           string
	turns           int
	duration        time.Duration
	burstEvery      int
	burstChars      int
	maxTokens       int
	turnTimeout     time.Duration
	pid             int
	maxFootprintMiB float64
	maxDiskReadMiB  float64
	maxDriftPct     float64
	jsonlPath       string
}

type probes struct {
	now         func() time.Time
	footprint   func(pid int) (proc.Usage, error)
	memPressure func() (models.Pressure, error)
	thermal     func() (models.Thermal, error)
}

func defaultProbes() probes {
	return probes{
		now:         time.Now,
		footprint:   proc.Footprint,
		memPressure: models.MemoryPressure,
		thermal:     models.ThermalPressure,
	}
}

type sample struct {
	Turn           int     `json:"turn"`
	Burst          bool    `json:"burst"`
	ElapsedMS      int64   `json:"elapsed_ms"`
	TTFTMS         int64   `json:"ttft_ms"`
	PromptTokens   int     `json:"prompt_tokens"`
	ReusedTokens   int     `json:"reused_tokens"`
	OutputTokens   int     `json:"output_tokens"`
	DecodeTPS      float64 `json:"decode_tps"`
	PhysMiB        float64 `json:"phys_mib,omitempty"`
	LifetimeMaxMiB float64 `json:"lifetime_max_mib,omitempty"`
	DiskReadBytes  uint64  `json:"disk_read_bytes,omitempty"`
	HasFootprint   bool    `json:"has_footprint"`
	MemoryPressure string  `json:"memory_pressure"`
	Thermal        string  `json:"thermal"`
	memLevel       models.Pressure
	thermalLevel   models.Thermal
	Err            string `json:"error,omitempty"`
}

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, w, logw io.Writer) int {
	fs := flag.NewFlagSet("macsoak", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	bin := fs.String("goinfer-serve", "", "path to goinfer-serve binary (supervised child mode)")
	modelPath := fs.String("model-path", "", "path to model file (required with -goinfer-serve)")
	extraArgs := fs.String("args", "", "extra space-separated flags passed to goinfer-serve")
	ctxWin := fs.Int("ctx", 16384, "context window for supervised goinfer-serve")
	allowDevel := fs.Bool("allow-devel", false, "allow a devel goinfer-serve binary")

	rawURL := fs.String("url", "", "base URL of an already-running local server")
	kind := fs.String("kind", "goinfer", "wire kind for -url: goinfer or openai")
	pid := fs.Int("pid", 0, "process id to sample via proc.Footprint when using -url")
	model := fs.String("model", "", "model id for requests (default: server's first listed model, or 'soak' in child mode)")

	turns := fs.Int("turns", 0, "number of turns to run (0 = run for -duration)")
	duration := fs.Duration("duration", 30*time.Minute, "soak wall-clock duration when -turns is 0")
	burstEvery := fs.Int("burst-every", 5, "send a long prefill burst every Nth turn (0 disables bursts)")
	burstChars := fs.Int("burst-chars", 28000, "approximate prompt size in bytes for prefill bursts (~8k tokens)")
	maxTokens := fs.Int("max-tokens", 256, "max output tokens per turn")
	turnTimeout := fs.Duration("turn-timeout", 3*time.Minute, "per-turn request timeout")

	maxFootprintMiB := fs.Float64("max-footprint-mib", 0, "peak phys_footprint ceiling in MiB (0 = parse from goinfer fit plan)")
	maxDiskReadMiB := fs.Float64("max-disk-read-mib", 256, "cumulative diskio_bytesread delta ceiling after turn 1 in MiB (0 disables)")
	maxDriftPct := fs.Float64("max-drift-pct", 20, "max allowed decode tok/s drop from first 3 to last 3 turns in % (0 disables)")
	jsonlPath := fs.String("jsonl", "", "optional path to write one JSON sample per turn")

	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		fmt.Fprintln(w, gate.Verdict(gate.Inconclusive, "macsoak: usage: (-goinfer-serve BIN -model-path FILE | -url URL) [flags]"))
		return 2
	}
	if (*bin == "" && *rawURL == "") || (*bin != "" && *rawURL != "") {
		fmt.Fprintln(w, gate.Verdict(gate.Inconclusive, "macsoak: pass either -goinfer-serve or -url (not both)"))
		return 2
	}
	if *bin != "" && *modelPath == "" {
		fmt.Fprintln(w, gate.Verdict(gate.Inconclusive, "macsoak: -goinfer-serve requires -model-path"))
		return 2
	}
	if *turns == 0 && *duration <= 0 {
		fmt.Fprintln(w, gate.Verdict(gate.Inconclusive, "macsoak: set -turns > 0 or -duration > 0"))
		return 2
	}

	ctx := context.Background()
	cfg := soakConfig{
		model:           *model,
		turns:           *turns,
		duration:        *duration,
		burstEvery:      *burstEvery,
		burstChars:      *burstChars,
		maxTokens:       *maxTokens,
		turnTimeout:     *turnTimeout,
		pid:             *pid,
		maxFootprintMiB: *maxFootprintMiB,
		maxDiskReadMiB:  *maxDiskReadMiB,
		maxDriftPct:     *maxDriftPct,
		jsonlPath:       *jsonlPath,
	}

	var srv server.Server
	if *bin != "" {
		dir, err := os.MkdirTemp("", "tkmacsoak-")
		if err != nil {
			fmt.Fprintln(w, gate.Verdict(gate.Fail, "macsoak: temp dir: "+err.Error()))
			return 1
		}
		defer os.RemoveAll(dir)
		if cfg.model == "" {
			cfg.model = "soak"
		}
		sup, err := models.NewSupervisor(models.ChildConfig{
			Binary:     *bin,
			ModelPath:  *modelPath,
			Model:      cfg.model,
			Ctx:        *ctxWin,
			Args:       strings.Fields(*extraArgs),
			Dir:        dir,
			IdleUnload: 2 * time.Hour,
			IdleExit:   3 * time.Hour,
			Admission:  true,
			AllowDevel: *allowDevel,
		})
		if err != nil {
			fmt.Fprintln(w, gate.Verdict(gate.Fail, "macsoak: supervisor: "+err.Error()))
			return 1
		}
		defer sup.Stop()
		loadCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		srv, err = sup.Ensure(loadCtx)
		cancel()
		if err != nil {
			fmt.Fprintln(w, gate.Verdict(gate.Fail, "macsoak: ensure child: "+err.Error()))
			return 1
		}
		cfg.pid = sup.ChildPID()
		if plan, ok := sup.Plan(); ok {
			fmt.Fprintf(logw, "plan: %s (ctx=%d pid=%d)\n", plan.FitLine, plan.ContextWindow, cfg.pid)
			if cfg.maxFootprintMiB == 0 {
				cfg.maxFootprintMiB = parseFitBudgetMiB(plan.FitLine)
			}
		}
	} else {
		hc := &http.Client{}
		switch *kind {
		case "goinfer":
			srv = goinfer.New("soak", *rawURL, "", hc)
		case "openai":
			srv = openai.New("soak", *rawURL, "", hc)
		default:
			fmt.Fprintln(w, gate.Verdict(gate.Inconclusive, fmt.Sprintf("macsoak: unknown -kind %q (want goinfer or openai)", *kind)))
			return 2
		}
		if cfg.model == "" {
			mctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			ms, err := srv.Models(mctx)
			cancel()
			if err != nil || len(ms) == 0 {
				fmt.Fprintln(w, gate.Verdict(gate.Fail, fmt.Sprintf("macsoak: list models: %v (pass -model explicitly)", err)))
				return 1
			}
			cfg.model = ms[0].ID
		}
	}

	samples, err := runSoak(ctx, srv, cfg, defaultProbes(), logw)
	if err != nil {
		fmt.Fprintln(w, gate.Verdict(gate.Fail, "macsoak: "+err.Error()))
		return 1
	}
	cells := evaluate(samples, cfg)
	rep := gate.Print(w, "macsoak", cells)
	return rep.Exit
}

func runSoak(ctx context.Context, srv server.Server, cfg soakConfig, p probes, logw io.Writer) ([]sample, error) {
	var jf *os.File
	if cfg.jsonlPath != "" {
		f, err := os.Create(cfg.jsonlPath)
		if err != nil {
			return nil, fmt.Errorf("create jsonl: %w", err)
		}
		defer f.Close()
		jf = f
	}
	enc := json.NewEncoder(jf)

	startAll := p.now()
	var samples []sample
	for turn := 1; ; turn++ {
		if cfg.turns > 0 && turn > cfg.turns {
			break
		}
		if cfg.turns == 0 && p.now().Sub(startAll) >= cfg.duration {
			break
		}
		if ctx.Err() != nil {
			break
		}
		burst := cfg.burstEvery > 0 && turn%cfg.burstEvery == 0
		s := runTurn(ctx, srv, cfg, p, turn, burst)
		samples = append(samples, s)
		if logw != nil {
			fmt.Fprintf(logw, "turn=%d burst=%v elapsed=%dms ttft=%dms out=%d tps=%.1f phys=%.1fMiB mem=%s thermal=%s err=%q\n",
				s.Turn, s.Burst, s.ElapsedMS, s.TTFTMS, s.OutputTokens, s.DecodeTPS, s.PhysMiB, s.MemoryPressure, s.Thermal, s.Err)
		}
		if jf != nil {
			if err := enc.Encode(s); err != nil {
				return samples, fmt.Errorf("write jsonl: %w", err)
			}
		}
		if s.memLevel >= models.PressureCritical {
			// Stop before making the Mac swap (DESIGN §8.1).
			break
		}
	}
	return samples, nil
}

func runTurn(ctx context.Context, srv server.Server, cfg soakConfig, p probes, turn int, burst bool) sample {
	s := sample{Turn: turn, Burst: burst}

	preMem, _ := p.memPressure()
	req := server.Request{
		Model:     cfg.model,
		System:    "You are a concise Go systems engineer. Reply clearly in plain text.",
		Messages:  []server.Message{{Role: server.User, Content: []server.Block{{Type: "text", Text: turnPrompt(turn, burst, cfg.burstChars)}}}},
		MaxTokens: cfg.maxTokens,
		RequestID: fmt.Sprintf("macsoak.%d", turn),
	}

	tctx, cancel := context.WithTimeout(ctx, cfg.turnTimeout)
	defer cancel()

	start := p.now()
	var firstDelta time.Time
	resp, err := srv.Stream(tctx, req, func(d server.Delta) {
		if firstDelta.IsZero() && d.Text != "" {
			firstDelta = p.now()
		}
	})
	end := p.now()

	s.ElapsedMS = end.Sub(start).Milliseconds()
	if !firstDelta.IsZero() {
		s.TTFTMS = firstDelta.Sub(start).Milliseconds()
	}
	if err != nil {
		s.Err = err.Error()
	} else if resp != nil {
		if resp.Usage.Reused != nil {
			s.ReusedTokens = *resp.Usage.Reused
		}
		s.PromptTokens = resp.Usage.InputTokens + s.ReusedTokens
		s.OutputTokens = resp.Usage.OutputTokens
		decodeDur := end.Sub(start)
		if resp.Usage.DecodeMS != nil && *resp.Usage.DecodeMS > 0 {
			decodeDur = time.Duration(*resp.Usage.DecodeMS) * time.Millisecond
		} else if !firstDelta.IsZero() && end.After(firstDelta) {
			decodeDur = end.Sub(firstDelta)
		}
		if s.OutputTokens > 0 && decodeDur > 0 {
			s.DecodeTPS = float64(s.OutputTokens) / decodeDur.Seconds()
		}
	}

	postMem, _ := p.memPressure()
	s.memLevel = max(preMem, postMem)
	s.MemoryPressure = s.memLevel.String()

	th, _ := p.thermal()
	s.thermalLevel = th
	s.Thermal = th.String()

	if cfg.pid > 0 {
		if u, ferr := p.footprint(cfg.pid); ferr == nil {
			s.HasFootprint = true
			s.PhysMiB = float64(u.PhysFootprint) / bytesPerMiB
			s.LifetimeMaxMiB = float64(u.LifetimeMax) / bytesPerMiB
			s.DiskReadBytes = u.DiskReadBytes
		} else if !errors.Is(ferr, proc.ErrFootprintUnsupported) && s.Err == "" {
			s.Err = "footprint: " + ferr.Error()
		}
	}
	return s
}

func turnPrompt(turn int, burst bool, burstChars int) string {
	if !burst || burstChars <= 0 {
		return fmt.Sprintf("Turn %d: explain in three short paragraphs how Go's sync.Mutex prevents data races when protecting a bounded ring buffer.", turn)
	}
	var b strings.Builder
	b.Grow(burstChars + 256)
	fmt.Fprintf(&b, "Turn %d prefill burst. Read this synthetic Go file and summarize its exported functions in 3 bullets.\n\n```go\npackage soak%d\n\n", turn, turn)
	for i := 0; b.Len() < burstChars; i++ {
		fmt.Fprintf(&b, "// Compute%d adds an offset to its inputs for soak turn %d.\nfunc Compute%d(a, b int) int { return a + b + %d }\n\n", i, turn, i, i)
	}
	b.WriteString("```\n")
	return b.String()
}

func evaluate(samples []sample, cfg soakConfig) []gate.Cell {
	var cells []gate.Cell

	// 1. Requests
	var errs []string
	for _, s := range samples {
		if s.Err != "" {
			errs = append(errs, fmt.Sprintf("turn %d: %s", s.Turn, s.Err))
		}
	}
	reqCell := gate.Cell{
		Name:   "requests",
		Fields: []gate.Field{{Key: "turns", Value: strconv.Itoa(len(samples))}, {Key: "errors", Value: strconv.Itoa(len(errs))}},
	}
	switch {
	case len(samples) == 0:
		reqCell.Outcome = gate.Fail
		reqCell.Detail = "no soak turns ran"
	case len(errs) > 0:
		reqCell.Outcome = gate.Fail
		reqCell.Detail = strings.Join(errs, "\n")
	default:
		reqCell.Outcome = gate.OK
	}
	cells = append(cells, reqCell)

	// 2. Memory pressure (DESIGN §8.1: warning or critical fails G4)
	worstMem := models.PressureUnknown
	for _, s := range samples {
		if s.memLevel > worstMem {
			worstMem = s.memLevel
		}
	}
	memCell := gate.Cell{
		Name:   "memory-pressure",
		Fields: []gate.Field{{Key: "worst", Value: worstMem.String()}},
	}
	switch {
	case worstMem == models.PressureUnknown:
		memCell.Outcome = gate.NA
	case worstMem >= models.PressureWarning:
		memCell.Outcome = gate.Fail
		memCell.Detail = fmt.Sprintf("macOS memory pressure reached %s during soak", worstMem)
	default:
		memCell.Outcome = gate.OK
	}
	cells = append(cells, memCell)

	// 3. Live Darwin physical footprint vs fit plan
	var hasFP bool
	var peakPhys, peakLife float64
	for _, s := range samples {
		if !s.HasFootprint {
			continue
		}
		hasFP = true
		if s.PhysMiB > peakPhys {
			peakPhys = s.PhysMiB
		}
		if s.LifetimeMaxMiB > peakLife {
			peakLife = s.LifetimeMaxMiB
		}
	}
	fpCell := gate.Cell{Name: "footprint"}
	if !hasFP {
		fpCell.Outcome = gate.NA
	} else {
		fpCell.Fields = []gate.Field{
			{Key: "peak_mib", Value: fmt.Sprintf("%.1f", peakPhys)},
			{Key: "lifetime_max_mib", Value: fmt.Sprintf("%.1f", peakLife)},
		}
		if cfg.maxFootprintMiB > 0 {
			fpCell.Fields = append(fpCell.Fields, gate.Field{Key: "ceiling_mib", Value: fmt.Sprintf("%.1f", cfg.maxFootprintMiB)})
		}
		if cfg.maxFootprintMiB > 0 && peakPhys > cfg.maxFootprintMiB {
			fpCell.Outcome = gate.Fail
			fpCell.Detail = fmt.Sprintf("peak phys_footprint %.1f MiB exceeded ceiling %.1f MiB", peakPhys, cfg.maxFootprintMiB)
		} else {
			fpCell.Outcome = gate.OK
		}
	}
	cells = append(cells, fpCell)

	// 4. Cumulative disk reads after warmup turn 1 (silent mmap thrashing check)
	var fpSamples []sample
	for _, s := range samples {
		if s.HasFootprint {
			fpSamples = append(fpSamples, s)
		}
	}
	diskCell := gate.Cell{Name: "disk-thrash"}
	if len(fpSamples) < 2 {
		diskCell.Outcome = gate.NA
	} else {
		base := fpSamples[0].DiskReadBytes
		last := fpSamples[len(fpSamples)-1].DiskReadBytes
		var deltaBytes uint64
		if last > base {
			deltaBytes = last - base
		}
		deltaMiB := float64(deltaBytes) / bytesPerMiB
		diskCell.Fields = []gate.Field{{Key: "read_delta_mib", Value: fmt.Sprintf("%.1f", deltaMiB)}}
		if cfg.maxDiskReadMiB > 0 {
			diskCell.Fields = append(diskCell.Fields, gate.Field{Key: "ceiling_mib", Value: fmt.Sprintf("%.1f", cfg.maxDiskReadMiB)})
		}
		if cfg.maxDiskReadMiB > 0 && deltaMiB > cfg.maxDiskReadMiB {
			diskCell.Outcome = gate.Fail
			diskCell.Detail = fmt.Sprintf("post-warmup disk reads %.1f MiB exceeded %.1f MiB (possible mmap thrashing)", deltaMiB, cfg.maxDiskReadMiB)
		} else {
			diskCell.Outcome = gate.OK
		}
	}
	cells = append(cells, diskCell)

	// 5. Thermal pressure
	worstThermal := models.ThermalUnknown
	for _, s := range samples {
		if s.thermalLevel > worstThermal {
			worstThermal = s.thermalLevel
		}
	}
	thCell := gate.Cell{
		Name:   "thermal",
		Fields: []gate.Field{{Key: "worst", Value: worstThermal.String()}},
	}
	switch {
	case worstThermal == models.ThermalUnknown:
		thCell.Outcome = gate.NA
	case worstThermal >= models.ThermalTrapping:
		thCell.Outcome = gate.Fail
		thCell.Detail = fmt.Sprintf("macOS thermal pressure reached %s during soak", worstThermal)
	default:
		thCell.Outcome = gate.OK
	}
	cells = append(cells, thCell)

	// 6. Decode throughput drift (first 3 vs last 3 non-burst turns when >= 6, else all turns with decode tok/s)
	var nonBurstTPS, allTPS []float64
	for _, s := range samples {
		if s.Err == "" && s.DecodeTPS > 0 {
			allTPS = append(allTPS, s.DecodeTPS)
			if !s.Burst {
				nonBurstTPS = append(nonBurstTPS, s.DecodeTPS)
			}
		}
	}
	series := nonBurstTPS
	if len(series) < 6 {
		series = allTPS
	}
	driftCell := gate.Cell{Name: "throughput-drift"}
	if len(series) < 6 {
		driftCell.Outcome = gate.NA
	} else {
		first := mean(series[:3])
		last := mean(series[len(series)-3:])
		driftPct := 0.0
		if first > 0 {
			driftPct = (first - last) / first * 100
		}
		driftCell.Fields = []gate.Field{
			{Key: "first_tps", Value: fmt.Sprintf("%.1f", first)},
			{Key: "last_tps", Value: fmt.Sprintf("%.1f", last)},
			{Key: "drift_pct", Value: fmt.Sprintf("%.1f", driftPct)},
			{Key: "worst_thermal", Value: worstThermal.String()},
		}
		if cfg.maxDriftPct > 0 && driftPct > cfg.maxDriftPct {
			driftCell.Outcome = gate.Fail
			driftCell.Detail = fmt.Sprintf("decode throughput dropped %.1f%% (%.1f -> %.1f tok/s, ceiling %.1f%%, thermal %s)",
				driftPct, first, last, cfg.maxDriftPct, worstThermal)
		} else {
			driftCell.Outcome = gate.OK
		}
	}
	cells = append(cells, driftCell)

	return cells
}

func mean(xs []float64) float64 {
	var sum float64
	for _, x := range xs {
		sum += x
	}
	return sum / float64(len(xs))
}

var fitBudgetRe = regexp.MustCompile(`(?i)\bbudget\s+([0-9]+(?:\.[0-9]+)?)\s*(GiB|GB|MiB|MB)\b`)

// parseFitBudgetMiB extracts the memory budget in MiB from goinfer's fit banner line, e.g.
// "fit: 16384-token cap needs 0.9 GB KV (weights 4.4 GB, budget 9.1 GB, …)". Returns 0 if absent.
func parseFitBudgetMiB(fitLine string) float64 {
	m := fitBudgetRe.FindStringSubmatch(fitLine)
	if len(m) != 3 {
		return 0
	}
	v, err := strconv.ParseFloat(m[1], 64)
	if err != nil || v <= 0 {
		return 0
	}
	switch strings.ToLower(m[2]) {
	case "gb", "gib":
		return v * 1024
	case "mb", "mib":
		return v
	default:
		return 0
	}
}
