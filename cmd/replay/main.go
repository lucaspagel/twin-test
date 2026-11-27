package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"pv-digital-twin/internal/replay"
)

func main() {
	inputPath := flag.String("input", "", "DKASC CSV file to replay")
	outputPath := flag.String("output", "replay-results.csv", "output CSV path")
	nominalPowerKW := flag.Float64("nominal-power-kw", 6, "nominal AC power in kW (DKA-M4 estimate)")
	thresholdPct := flag.Float64("threshold-pct", 15, "provisional point-residual threshold in percent")
	flag.Parse()

	if *inputPath == "" {
		log.Fatal("missing required -input path")
	}
	inputAbs, err := filepath.Abs(*inputPath)
	if err != nil {
		log.Fatalf("resolve input path: %v", err)
	}
	outputAbs, err := filepath.Abs(*outputPath)
	if err != nil {
		log.Fatalf("resolve output path: %v", err)
	}
	if inputAbs == outputAbs {
		log.Fatal("input and output paths must be different")
	}

	input, err := os.Open(inputAbs)
	if err != nil {
		log.Fatalf("open input CSV: %v", err)
	}
	defer input.Close()

	output, err := os.Create(outputAbs)
	if err != nil {
		log.Fatalf("create output CSV: %v", err)
	}
	summary, replayErr := replay.Replay(input, output, replay.Config{
		NominalPowerKW:      *nominalPowerKW,
		AnomalyThresholdPct: *thresholdPct,
	})
	closeErr := output.Close()
	if replayErr != nil {
		log.Fatalf("replay failed: %v", replayErr)
	}
	if closeErr != nil {
		log.Fatalf("close output CSV: %v", closeErr)
	}

	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(summary); err != nil {
		log.Fatalf("write replay summary: %v", err)
	}
	fmt.Fprintf(os.Stderr, "Replay output written to %s\n", outputAbs)
}
