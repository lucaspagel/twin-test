package replay

import (
	"encoding/csv"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestProfileSeparatesEmptyAndZeroAndReportsTiming(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sample.csv")
	data := `timestamp,Active_Power,Weather_Temperature_Celsius
2019-12-01 10:00:00,0,20
2019-12-01 10:05:00,,21
2019-12-01 10:05:00,1,22
2019-12-01 10:20:00,2,23
2019-12-01 10:15:00,3,24
`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}

	profile, err := CreateProfile(path, "asset-test")
	if err != nil {
		t.Fatalf("CreateProfile returned an error: %v", err)
	}
	if profile.Rows != 5 || profile.DuplicateTimestamps != 1 || profile.OutOfOrderRows != 1 {
		t.Fatalf("unexpected row/timestamp counts: %+v", profile)
	}
	if profile.PredominantCadenceM != 5 || profile.GapCount != 1 {
		t.Fatalf("unexpected cadence/gap profile: %+v", profile)
	}
	power := profile.Monthly["2019-12"]["Active_Power"]
	if power.Present != 4 || power.Empty != 1 || power.Zero != 1 {
		t.Fatalf("power coverage conflates zero and missing: %+v", power)
	}
	if profile.AssetID != "asset-test" || len(profile.File.SHA256) != 64 {
		t.Fatalf("profile must identify the asset and input file: %+v", profile)
	}
}

func TestAnalyzeWritesExpectedArtifactsAndUsesZeroPower(t *testing.T) {
	dir := t.TempDir()
	inputPath := filepath.Join(dir, "synthetic.csv")
	file, err := os.Create(inputPath)
	if err != nil {
		t.Fatal(err)
	}
	writer := csv.NewWriter(file)
	if err := writer.Write([]string{"timestamp", "Active_Power", "Global_Horizontal_Radiation", "Diffuse_Horizontal_Radiation", "Weather_Temperature_Celsius", "Wind_Speed"}); err != nil {
		t.Fatal(err)
	}
	asset := AssetConfig{
		ID: "test-asset", Name: "synthetic", NominalDCKW: 5.6, ACLimitKW: 6,
		Latitude: -30, Longitude: 0, TiltDegrees: 20,
		AzimuthDegrees: 0, TemperatureCoeffPerC: -0.0025, NOCTC: 45,
		Albedo: 0.2, Timezone: "UTC", IrradianceSource: "ghi_dhi_transposition_isotropic",
	}
	start := time.Date(2022, 1, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2022, 1, 9, 0, 0, 0, 0, time.UTC)
	for at := start; at.Before(end); at = at.Add(5 * time.Minute) {
		ghi, dhi, ambient := 800.0, 100.0, 24+float64(at.Hour())/24
		poa := transposedPOA(at, ghi, dhi, asset)
		cellTemp := ambient + (asset.NOCTC-20)/800*poa
		power := predictPhysical(poa, cellTemp, 1, asset)
		if solarElevation(at, asset.Latitude, asset.Longitude) <= 5 {
			ghi, dhi, power = 0, 0, 0
		}
		if at.Equal(time.Date(2022, 1, 6, 12, 0, 0, 0, time.UTC)) {
			power = 0
		}
		record := []string{
			at.Format("2006-01-02 15:04:05"), fmtFloat(power), fmtFloat(ghi),
			fmtFloat(dhi), fmtFloat(ambient), "",
		}
		if err := writer.Write(record); err != nil {
			t.Fatal(err)
		}
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	config := Config{
		Asset: asset,
		Periods: Periods{
			Calibration: Period{Start: "2022-01-01", End: "2022-01-03"},
			Validation:  Period{Start: "2022-01-03", End: "2022-01-05"},
			Test:        Period{Start: "2022-01-05", End: "2022-01-09"},
		},
		ComparisonPeriods: []ComparisonPeriod{{
			Name: "late_test", Period: Period{Start: "2022-01-06", End: "2022-01-09"},
		}},
		Analysis: AnalysisConfig{
			DaylightThresholdWM2: 50, MinDailyCoveragePercent: 40,
			PersistenceDays: 2, TargetAlertsPer30Days: 0,
		},
	}
	outputDir := filepath.Join(dir, "results")
	summary, err := Analyze(inputPath, outputDir, config)
	if err != nil {
		t.Fatalf("Analyze returned an error: %v", err)
	}
	if summary.CalibrationIntervals < 100 || summary.File.Name != "synthetic.csv" {
		t.Fatalf("unexpected calibration/file summary: %+v", summary)
	}
	if len(summary.PeriodComparisons["late_test"]) != 2 || summary.RepairAtLocal != "" {
		t.Fatalf("configured comparisons or optional repair missing from summary: %+v", summary)
	}
	for _, name := range []string{"profile.json", "daily.csv", "events.csv", "summary.json", "chart.png"} {
		if _, err := os.Stat(filepath.Join(outputDir, name)); err != nil {
			t.Errorf("expected artifact %s: %v", name, err)
		}
	}
	chartFile, err := os.Open(filepath.Join(outputDir, "chart.png"))
	if err != nil {
		t.Fatal(err)
	}
	chart, err := png.Decode(chartFile)
	if closeErr := chartFile.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil {
		t.Fatalf("decode generated chart: %v", err)
	}
	labelPixels := 0
	for y := 880; y < 890; y++ {
		for x := 600; x < 800; x++ {
			r, g, b, _ := chart.At(x, y).RGBA()
			if r < 0x8000 && g < 0x8000 && b < 0x8000 {
				labelPixels++
			}
		}
	}
	if labelPixels == 0 {
		t.Fatal("chart is missing the x-axis label")
	}
	daily, err := os.ReadFile(filepath.Join(outputDir, "daily.csv"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(daily), "2022-01-06,test") {
		t.Fatalf("daily output is missing test dates: %s", daily[:minInt(len(daily), 500)])
	}
	if !strings.Contains(string(daily), "2022-01-06,test,") {
		t.Fatal("daily output omitted date with a valid zero-power sample")
	}
}

func TestAnalyzeCSVOnlyWritesStatisticalOutputsWithoutAssetConfig(t *testing.T) {
	dir := t.TempDir()
	inputPath := filepath.Join(dir, "generic.csv")
	file, err := os.Create(inputPath)
	if err != nil {
		t.Fatal(err)
	}
	writer := csv.NewWriter(file)
	if err := writer.Write([]string{"timestamp", "Active_Power", "Global_Horizontal_Radiation", "Weather_Temperature_Celsius"}); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 8)
	for at := start; at.Before(end); at = at.Add(5 * time.Minute) {
		day := float64(at.Day() - 1)
		hour := float64(at.Hour()) + float64(at.Minute())/60
		ghi, power := 0.0, 0.0
		ambient := 18 + day/3 + hour/5
		if hour >= 6 && hour <= 18 {
			ghi = 450 + hour*22 + day*7
			irradiance := ghi / 1000
			power = 0.2 + 4*irradiance - 0.02*irradiance*(ambient-25)
		}
		if err := writer.Write([]string{
			at.Format("2006-01-02 15:04:05"), fmtFloat(power), fmtFloat(ghi), fmtFloat(ambient),
		}); err != nil {
			t.Fatal(err)
		}
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	outputDir := filepath.Join(dir, "results")
	summary, err := AnalyzeCSVOnly(inputPath, outputDir, "generic-site")
	if err != nil {
		t.Fatalf("AnalyzeCSVOnly returned an error: %v", err)
	}
	if summary.AssetID != "generic-site" || summary.FitIntervals < 100 || summary.EventLabelsUsed {
		t.Fatalf("unexpected CSV-only summary: %+v", summary)
	}
	for _, name := range []string{"profile.json", "daily.csv", "events.csv", "summary.json", "chart.png"} {
		if _, err := os.Stat(filepath.Join(outputDir, name)); err != nil {
			t.Errorf("expected artifact %s: %v", name, err)
		}
	}
	daily, err := os.ReadFile(filepath.Join(outputDir, "daily.csv"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(daily), "2024-01-01,") || !strings.Contains(string(daily), ",valid") {
		t.Fatalf("daily output is missing expected dates or valid scores: %s", daily[:minInt(len(daily), 500)])
	}
}

func TestTransposedPOAAtSolarNoonForNorthFacingPlane(t *testing.T) {
	location := time.FixedZone("TEST", 10*60*60)
	at := time.Date(2022, 12, 20, 12, 0, 0, 0, location)
	asset := AssetConfig{
		Latitude: -30, Longitude: 151, TiltDegrees: 20,
		AzimuthDegrees: 0, Albedo: 0.2,
	}
	poa := transposedPOA(at, 900, 100, asset)
	if poa < 700 || poa > 1200 {
		t.Fatalf("north-facing summer-noon POA = %v W/m2, outside expected physical range", poa)
	}
}

func TestMakeModelPointPreservesValidZeroPower(t *testing.T) {
	location := time.FixedZone("TEST", 10*60*60)
	config := Config{Asset: AssetConfig{Latitude: -30, Longitude: 151, TiltDegrees: 20, AzimuthDegrees: 0, Albedo: 0.2, NOCTC: 45, ACLimitKW: 6}}
	indexes := map[string]int{
		"timestamp": 0, "Active_Power": 1, "Global_Horizontal_Radiation": 2,
		"Diffuse_Horizontal_Radiation": 3, "Weather_Temperature_Celsius": 4,
	}
	point := makeModelPoint([]string{"2022-12-20 12:00:00", "0", "800", "100", "30"}, indexes, location, config)
	if !point.valid || point.observedKW != 0 {
		t.Fatalf("zero power should be a valid observation, got %+v", point)
	}
}

func TestConfigSupportsOptionalRepairAndNamedComparisonPeriods(t *testing.T) {
	config := Config{
		Asset: AssetConfig{
			ID: "test-asset", Name: "Test Asset", NominalDCKW: 5, ACLimitKW: 5,
			Latitude: 1, Longitude: 2, TiltDegrees: 20, AzimuthDegrees: 0,
			TemperatureCoeffPerC: -0.004, NOCTC: 45, Albedo: 0.2,
			Timezone: "UTC", IrradianceSource: "ghi_dhi_transposition_isotropic",
		},
		Periods: Periods{
			Calibration: Period{Start: "2020-01-01", End: "2020-02-01"},
			Validation:  Period{Start: "2020-02-01", End: "2020-03-01"},
			Test:        Period{Start: "2020-03-01", End: "2020-04-01"},
		},
		ComparisonPeriods: []ComparisonPeriod{{
			Name: "baseline", Period: Period{Start: "2020-03-01", End: "2020-03-15"},
		}},
		Analysis: AnalysisConfig{
			DaylightThresholdWM2: 200, MinDailyCoveragePercent: 70,
			PersistenceDays: 2, TargetAlertsPer30Days: 1,
		},
	}
	if _, err := config.Validate(); err != nil {
		t.Fatalf("valid generic asset config rejected: %v", err)
	}
}

func TestShippedAssetConfigsAreValid(t *testing.T) {
	configPaths, err := filepath.Glob(filepath.Join("..", "..", "configs", "*.json"))
	if err != nil {
		t.Fatalf("find asset configs: %v", err)
	}
	if len(configPaths) == 0 {
		t.Fatal("expected at least one asset configuration")
	}
	for _, configPath := range configPaths {
		config, err := LoadConfig(configPath)
		if err != nil {
			t.Errorf("LoadConfig(%q): %v", configPath, err)
			continue
		}
		if _, err := config.Validate(); err != nil {
			t.Errorf("configuration %q is invalid: %v", configPath, err)
		}
	}
}

func TestCalibrationPeriodMustOverlapCSVDateRange(t *testing.T) {
	profile := Profile{
		FirstTimestamp: "2024-10-02 22:20:00",
		LastTimestamp:  "2025-09-04 12:05:00",
	}
	err := validateCalibrationDateCoverage(profile, Period{
		Start: "2020-01-01",
		End:   "2021-01-01",
	})
	if err == nil || !strings.Contains(err.Error(), "does not overlap CSV timestamps") {
		t.Fatalf("expected a helpful calibration date-range error, got %v", err)
	}
}

func TestKnownExternalInterruptionMakesDailyValueIndeterminate(t *testing.T) {
	location := time.FixedZone("ACST", 9*60*60+30*60)
	day := &DailyResult{Date: "2018-07-10", ExpectedMinutes: 600, CoveredMinutes: 580, PhysicalKWh: 20}
	days := map[string]*DailyResult{day.Date: day}
	event := KnownEvent{
		Kind: "shared_network_outage", Start: "2018-07-09 14:00:00",
		End: "2018-07-12 13:00:00", Description: "external outage",
		ExcludeFromDetection: true,
	}
	applyKnownExclusions(days, []KnownEvent{event}, location)
	if day.ExcludedReason == "" || deficitFor(day, "physical", AnalysisConfig{MinDailyCoveragePercent: 50}) != nil {
		t.Fatalf("known external interruption should invalidate the daily score: %+v", day)
	}
}
