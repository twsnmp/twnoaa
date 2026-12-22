package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"

	"twnoaa/pkg/ai"
	"twnoaa/pkg/datastore"
	"twnoaa/pkg/scanner"
)

type benchmarkCase struct {
	ID             string               `json:"id"`
	Description    string               `json:"description"`
	ExpectedStatus string               `json:"expected_status"`
	Signal         datastore.ScanSignal `json:"signal"`
}

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	subcmd := os.Args[1]
	switch subcmd {
	case "diagnose":
		runDiagnose(os.Args[2:])
	case "eval":
		runEval(os.Args[2:])
	default:
		printUsage()
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Fprintf(os.Stderr, `Usage:
  go run ./cmd/scan-eval diagnose [-db PATH] [-export OUT.json] [-region jp]
  go run ./cmd/scan-eval eval [-bench FILE.json] [-db PATH] [-lang ja] [-run-llm] [-limit N] [-delay 2s]
`)
}

func resolveDefaultDBPath(explicit string) string {
	if explicit != "" {
		return explicit
	}
	if home, err := os.UserHomeDir(); err == nil {
		p := filepath.Join(home, ".twnoaa", "twnoaa.db")
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return "twnoaa.db"
}

func loadDBSignalsReadOnly(dbPath string) ([]*datastore.ScanSignal, datastore.Config, error) {
	var cfg datastore.Config
	db, err := bolt.Open(dbPath, 0600, &bolt.Options{ReadOnly: true, Timeout: 2 * time.Second})
	if err != nil {
		return nil, cfg, fmt.Errorf("failed to open %s: %w", dbPath, err)
	}
	defer db.Close()

	var signals []*datastore.ScanSignal
	err = db.View(func(tx *bolt.Tx) error {
		if cb := tx.Bucket([]byte("config")); cb != nil {
			if raw := cb.Get([]byte("system")); raw != nil {
				_ = json.Unmarshal(raw, &cfg)
			}
		}
		sb := tx.Bucket([]byte("scan_signals"))
		if sb == nil {
			return nil
		}
		return sb.ForEach(func(k, v []byte) error {
			var sig datastore.ScanSignal
			if err := json.Unmarshal(v, &sig); err == nil {
				signals = append(signals, &sig)
			}
			return nil
		})
	})
	if err != nil {
		return nil, cfg, err
	}
	sort.Slice(signals, func(i, j int) bool {
		return signals[i].FreqHz < signals[j].FreqHz
	})
	return signals, cfg, nil
}

func runDiagnose(args []string) {
	fs := flag.NewFlagSet("diagnose", flag.ExitOnError)
	dbFlag := fs.String("db", "", "Path to twnoaa.db (default: ~/.twnoaa/twnoaa.db or ./twnoaa.db)")
	exportFlag := fs.String("export", "", "Optional output path to export signals as benchmark JSON")
	regionFlag := fs.String("region", "", "Override band region (jp, us, eu, itu_r3)")
	_ = fs.Parse(args)

	dbPath := resolveDefaultDBPath(*dbFlag)
	signals, cfg, err := loadDBSignalsReadOnly(dbPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	if *regionFlag != "" {
		cfg.ScanRegion = *regionFlag
	}
	if cfg.ScanRegion == "" {
		cfg.ScanRegion = "auto"
	}

	fmt.Printf("=== Scan Signals Diagnostic Report ===\n")
	fmt.Printf("DB: %s | Total signals: %d | Region: %s (%.3f, %.3f)\n\n",
		dbPath, len(signals), cfg.ScanRegion, cfg.ObserverLat, cfg.ObserverLon)

	if len(signals) == 0 {
		fmt.Println("No scan signals found in database.")
		return
	}

	statusCounts := map[string]int{}
	confCounts := map[string]int{}
	catCounts := map[string]map[string]int{}
	flagCounts := map[string]int{}
	flagUnknownCounts := map[string]int{}
	truncatedCount := 0
	knownChannelMatches := 0

	for _, s := range signals {
		st := s.AIStatus
		if !s.AIAnalyzed {
			st = "unanalyzed"
		} else if st == "" {
			st = "empty"
		}
		statusCounts[st]++
		if s.AIAnalyzed {
			confCounts[s.AIConfidence]++
			if s.AILabel == "AI解析完了" || strings.HasPrefix(strings.TrimSpace(s.AIAnalysis), "{") {
				truncatedCount++
			}
		}

		m := ai.LookupBand(s.FreqHz, cfg.ScanRegion, cfg.ObserverLat, cfg.ObserverLon)
		if catCounts[m.Category] == nil {
			catCounts[m.Category] = map[string]int{}
		}
		catCounts[m.Category]["total"]++
		catCounts[m.Category][st]++

		exp := ai.EvaluateSignalExpectations(s, m, false)
		if exp.KnownChannel != "" {
			knownChannelMatches++
		}
		for _, f := range exp.MismatchFlags {
			key := f
			if idx := strings.Index(key, ":"); idx > 0 {
				key = key[:idx]
			} else if idx := strings.Index(key, "("); idx > 0 {
				key = strings.TrimSpace(key[:idx])
			}
			flagCounts[key]++
			if st == "unknown" {
				flagUnknownCounts[key]++
			}
		}
	}

	fmt.Println("1. Status Distribution:")
	for _, k := range []string{"known", "unknown", "noise", "unanalyzed", "empty"} {
		if c := statusCounts[k]; c > 0 {
			pct := float64(c) * 100 / float64(len(signals))
			fmt.Printf("   %-12s: %4d (%.1f%%)\n", k, c, pct)
		}
	}
	fmt.Printf("   Confidence   : high=%d, medium=%d, low=%d\n", confCounts["high"], confCounts["medium"], confCounts["low"])
	fmt.Printf("   JSON Fallback: %d (AILabel='AI解析完了' or raw JSON)\n", truncatedCount)
	fmt.Printf("   KnownCh Match: %d\n\n", knownChannelMatches)

	fmt.Println("2. Category Breakdown:")
	var cats []string
	for c := range catCounts {
		cats = append(cats, c)
	}
	sort.Strings(cats)
	for _, c := range cats {
		m := catCounts[c]
		fmt.Printf("   %-16s total=%3d | known=%3d | unknown=%3d | noise=%3d | unanalyzed=%3d\n",
			c, m["total"], m["known"], m["unknown"], m["noise"], m["unanalyzed"])
	}

	fmt.Println("\n3. Expectation Hint Flags Triggered:")
	if len(flagCounts) == 0 {
		fmt.Println("   (none)")
	} else {
		var keys []string
		for k := range flagCounts {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Printf("   %-45s total=%3d (unknown=%3d)\n", k, flagCounts[k], flagUnknownCounts[k])
		}
	}

	if *exportFlag != "" {
		var cases []benchmarkCase
		for _, s := range signals {
			expected := s.AIStatus
			if expected == "" {
				expected = "unknown"
			}
			cases = append(cases, benchmarkCase{
				ID:             s.ID,
				Description:    fmt.Sprintf("%.4f MHz (%s)", float64(s.FreqHz)/1e6, s.AILabel),
				ExpectedStatus: expected,
				Signal:         *s,
			})
		}
		out, err := json.MarshalIndent(cases, "", "  ")
		if err != nil {
			fmt.Fprintf(os.Stderr, "Failed to marshal export: %v\n", err)
			os.Exit(1)
		}
		if err := os.WriteFile(*exportFlag, out, 0644); err != nil {
			fmt.Fprintf(os.Stderr, "Failed to write %s: %v\n", *exportFlag, err)
			os.Exit(1)
		}
		fmt.Printf("\nExported %d cases to %s\n", len(cases), *exportFlag)
	}
}

func runEval(args []string) {
	fs := flag.NewFlagSet("eval", flag.ExitOnError)
	benchFlag := fs.String("bench", "pkg/ai/testdata/scan_benchmark_jp.json", "Path to benchmark JSON file")
	dbFlag := fs.String("db", "", "Path to DB for loading LLM config (optional)")
	langFlag := fs.String("lang", "ja", "Analysis language (ja|en)")
	runLLM := fs.Bool("run-llm", false, "Actually call configured LLM API for each benchmark case")
	logicOnly := fs.Bool("logic-only", false, "Run Stage 0-3 deterministic logic classification offline")
	limitFlag := fs.Int("limit", 0, "Max cases to evaluate (0 = all)")
	delayFlag := fs.Duration("delay", 2*time.Second, "Delay between LLM calls")
	_ = fs.Parse(args)

	raw, err := os.ReadFile(*benchFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to read benchmark %s: %v\n", *benchFlag, err)
		os.Exit(1)
	}
	var cases []benchmarkCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		fmt.Fprintf(os.Stderr, "Failed to parse benchmark JSON: %v\n", err)
		os.Exit(1)
	}
	if *limitFlag > 0 && *limitFlag < len(cases) {
		cases = cases[:*limitFlag]
	}

	cfg := datastore.Config{
		ObserverLat:  36.028,
		ObserverLon:  139.533,
		ObserverCity: "Kitamoto, Saitama",
		ScanRegion:   "jp",
	}
	if *runLLM {
		dbPath := resolveDefaultDBPath(*dbFlag)
		store, err := datastore.NewStorePath(filepath.Dir(dbPath))
		if err != nil {
			fmt.Fprintf(os.Stderr, "Failed to load datastore config from %s: %v\n", dbPath, err)
			os.Exit(1)
		}
		cfg = store.GetConfig()
		_ = store.Close()
		if cfg.ScanRegion == "" {
			cfg.ScanRegion = "auto"
		}
		fmt.Printf("Running LLM evaluation using provider=%s\n", cfg.ActiveProvider)
	} else {
		fmt.Printf("Running offline expectation dry-run on %d cases (%s)\n\n", len(cases), *benchFlag)
	}

	isEN := strings.ToLower(*langFlag) == "en"
	if *logicOnly {
		fmt.Printf("Running Stage 0-3 logic-only evaluation on %d cases (%s)\n\n", len(cases), *benchFlag)
		stats := map[string]int{}
		skipLLM := 0
		for _, c := range cases {
			sig := c.Signal
			res := scanner.ClassifySignal(&sig, cfg, nil, nil, *langFlag)
			stats[res.Status]++
			if !res.NeedsLLM {
				skipLLM++
			}
			fmt.Printf("[exp=%-7s -> logic=%-9s (%3d%%) llm=%-5v] %9.4f MHz | %s\n",
				c.ExpectedStatus, res.Status, res.Confidence, res.NeedsLLM, float64(sig.FreqHz)/1e6, res.Label)
		}
		fmt.Printf("\n=== Logic-Only Summary ===\n")
		fmt.Printf("Total: %d | known=%d | candidate=%d | noise=%d | unknown(LLM)=%d\n",
			len(cases), stats["known"], stats["candidate"], stats["noise"], stats["unknown"])
		if len(cases) > 0 {
			fmt.Printf("LLM Calls Avoided: %d / %d (%.1f%%)\n", skipLLM, len(cases), float64(skipLLM)*100/float64(len(cases)))
		}
		return
	}
	if !*runLLM {
		for _, c := range cases {
			sig := c.Signal
			m := ai.LookupBand(sig.FreqHz, cfg.ScanRegion, cfg.ObserverLat, cfg.ObserverLon)
			exp := ai.EvaluateSignalExpectations(&sig, m, isEN)
			fmt.Printf("[%-7s] %9.4f MHz | %-15s | known_ch=%-30s | flags=%d\n",
				c.ExpectedStatus, float64(sig.FreqHz)/1e6, m.Category, exp.KnownChannel, len(exp.MismatchFlags))
			for _, f := range exp.MismatchFlags {
				fmt.Printf("          -> %s\n", f)
			}
		}
		return
	}

	statuses := []string{"known", "unknown", "noise"}
	matrix := map[string]map[string]int{}
	for _, s := range statuses {
		matrix[s] = map[string]int{}
	}

	correct := 0
	total := 0
	falseUnknown := 0
	nonUnknownTotal := 0
	falseKnown := 0
	nonKnownTotal := 0

	fmt.Printf("| ID | Freq (MHz) | Expected | Predicted | Conf | Label |\n")
	fmt.Printf("| :--- | ---: | :--- | :--- | :--- | :--- |\n")

	ctx := context.Background()
	for i, c := range cases {
		if i > 0 && *delayFlag > 0 {
			time.Sleep(*delayFlag)
		}
		sig := c.Signal
		res, err := ai.AnalyzeScanSignal(ctx, cfg, &sig, *langFlag)
		if err != nil {
			fmt.Printf("| %s | %.4f | %s | ERROR | - | %v |\n", c.ID, float64(sig.FreqHz)/1e6, c.ExpectedStatus, err)
			continue
		}
		total++
		if res.Status == c.ExpectedStatus {
			correct++
		}
		if c.ExpectedStatus != "unknown" {
			nonUnknownTotal++
			if res.Status == "unknown" {
				falseUnknown++
			}
		}
		if c.ExpectedStatus != "known" {
			nonKnownTotal++
			if res.Status == "known" {
				falseKnown++
			}
		}
		if matrix[c.ExpectedStatus] != nil {
			matrix[c.ExpectedStatus][res.Status]++
		}
		fmt.Printf("| %s | %.4f | %s | %s | %s | %s |\n",
			c.ID, float64(sig.FreqHz)/1e6, c.ExpectedStatus, res.Status, res.Confidence, res.Label)
	}

	fmt.Printf("\n=== Summary ===\n")
	if total > 0 {
		fmt.Printf("Accuracy          : %d / %d (%.1f%%)\n", correct, total, float64(correct)*100/float64(total))
	}
	if nonUnknownTotal > 0 {
		fmt.Printf("False Unknown Rate: %d / %d (%.1f%%)\n", falseUnknown, nonUnknownTotal, float64(falseUnknown)*100/float64(nonUnknownTotal))
	}
	if nonKnownTotal > 0 {
		fmt.Printf("False Known Rate  : %d / %d (%.1f%%)\n", falseKnown, nonKnownTotal, float64(falseKnown)*100/float64(nonKnownTotal))
	}
	fmt.Println("\nConfusion Matrix (rows=expected, cols=predicted):")
	fmt.Printf("           known  unknown  noise\n")
	for _, exp := range statuses {
		fmt.Printf("  %-8s %5d  %7d  %5d\n", exp, matrix[exp]["known"], matrix[exp]["unknown"], matrix[exp]["noise"])
	}
}
