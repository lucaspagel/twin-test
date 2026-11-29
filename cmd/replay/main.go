package main

import (
	"encoding/json"
	"flag"
	"log"
	"os"
	"path/filepath"

	"pv-digital-twin/internal/replay"
)

func main() {
	mode := flag.String("mode", "analyze", "CSV processing mode: profile or analyze")
	inputPath := flag.String("input", "", "path to a local time-series CSV")
	configPath := flag.String("config", "", "optional asset and analysis configuration JSON")
	outputDir := flag.String("output", "replay-output", "directory for generated outputs")
	assetID := flag.String("asset-id", "", "asset identifier recorded in generated outputs")
	flag.Parse()

	if *inputPath == "" {
		log.Fatal("missing required -input path")
	}
	input, err := filepath.Abs(*inputPath)
	if err != nil {
		log.Fatalf("resolve input path: %v", err)
	}
	output, err := filepath.Abs(*outputDir)
	if err != nil {
		log.Fatalf("resolve output directory: %v", err)
	}

	switch *mode {
	case "profile":
		profile, err := replay.CreateProfile(input, *assetID)
		if err != nil {
			log.Fatalf("profile CSV: %v", err)
		}
		if err := os.MkdirAll(output, 0755); err != nil {
			log.Fatalf("create output directory: %v", err)
		}
		if err := replay.WriteJSON(filepath.Join(output, "profile.json"), profile); err != nil {
			log.Fatal(err)
		}
		writeJSON(os.Stdout, profile)
	case "analyze":
		if *configPath == "" {
			summary, err := replay.AnalyzeCSVOnly(input, output, *assetID)
			if err != nil {
				log.Fatalf("analyze CSV: %v", err)
			}
			writeJSON(os.Stdout, summary)
			return
		}
		config, err := replay.LoadConfig(*configPath)
		if err != nil {
			log.Fatal(err)
		}
		summary, err := replay.Analyze(input, output, config)
		if err != nil {
			log.Fatalf("analyze CSV: %v", err)
		}
		writeJSON(os.Stdout, summary)
	default:
		log.Fatalf("unsupported -mode %q (use profile or analyze)", *mode)
	}
}

func writeJSON(file *os.File, value any) {
	encoder := json.NewEncoder(file)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(value); err != nil {
		log.Fatalf("write JSON output: %v", err)
	}
}
