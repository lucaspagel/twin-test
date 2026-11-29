package replay

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

type DailyResult struct {
	Date                  string
	Phase                 string
	ExpectedMinutes       float64
	CoveredMinutes        float64
	Intervals             int
	MeasuredKWh           float64
	PhysicalKWh           float64
	RegressionKWh         float64
	CoveragePct           float64
	PhysicalDeficit       *float64
	RegressionDeficit     *float64
	PhysicalAlert         bool
	RegressionAlert       bool
	PhysicalOnset         bool
	RegressionOnset       bool
	PhysicalAlertIssued   string
	RegressionAlertIssued string
	Indeterminate         bool
	ExcludedReason        string
}

type ErrorMetrics struct {
	Intervals int     `json:"intervals"`
	MAEKW     float64 `json:"mae_kw"`
	BiasKW    float64 `json:"bias_kw"`
}

type PeriodMetrics struct {
	Physical   ErrorMetrics `json:"physical_model"`
	Regression ErrorMetrics `json:"regression_model"`
}

type EnergyComparison struct {
	Days          int     `json:"eligible_days"`
	MeasuredKWh   float64 `json:"measured_energy_kwh"`
	ExpectedKWh   float64 `json:"expected_energy_kwh"`
	DeficitPct    float64 `json:"energy_weighted_deficit_percent"`
	AlertDays     int     `json:"alert_days"`
	AlertEpisodes int     `json:"alert_episodes"`
}

type AlertTiming struct {
	FirstDeficitDay string `json:"first_deficit_day"`
	AlertIssuedDay  string `json:"alert_issued_day"`
	EndDay          string `json:"end_day"`
}

type AnalysisSummary struct {
	Classification       string                                 `json:"classification"`
	ExploratoryReasons   []string                               `json:"exploratory_reasons"`
	File                 FileIdentity                           `json:"file"`
	ProfileDiagnostics   ProfileDiagnostics                     `json:"profile_diagnostics"`
	MonthlyCoverage      map[string]map[string]ColumnCoverage   `json:"monthly_coverage"`
	Asset                AssetConfig                            `json:"asset"`
	Periods              Periods                                `json:"periods"`
	ComparisonPeriods    []ComparisonPeriod                     `json:"comparison_periods,omitempty"`
	Analysis             AnalysisConfig                         `json:"analysis"`
	RepairAtLocal        string                                 `json:"repair_at_local,omitempty"`
	Assumptions          []string                               `json:"assumptions"`
	IrradianceMethod     string                                 `json:"irradiance_method"`
	TemperatureMethod    string                                 `json:"temperature_method"`
	PhysicalScale        float64                                `json:"calibrated_physical_scale"`
	Regression           regressionModel                        `json:"calibrated_regression"`
	CalibrationIntervals int                                    `json:"calibration_intervals"`
	ValidationThresholds map[string]float64                     `json:"validation_thresholds_percent"`
	ValidationAlertRates map[string]float64                     `json:"validation_alerts_per_30_days"`
	FirstAlerts          map[string]AlertTiming                 `json:"first_persistent_alerts"`
	Errors               map[string]PeriodMetrics               `json:"power_error_metrics"`
	PeriodComparisons    map[string]map[string]EnergyComparison `json:"period_comparisons,omitempty"`
	KnownEvents          []KnownEvent                           `json:"known_events"`
	ImportantCaveats     []string                               `json:"important_caveats"`
}

type ProfileDiagnostics struct {
	Rows                int   `json:"rows"`
	MalformedRows       int   `json:"malformed_rows"`
	InvalidTimestamps   int   `json:"invalid_timestamps"`
	PredominantCadenceM int64 `json:"predominant_cadence_minutes"`
	DuplicateTimestamps int   `json:"duplicate_timestamps"`
	OutOfOrderRows      int   `json:"out_of_order_rows"`
	GapCount            int   `json:"gaps_over_predominant_cadence"`
}

type errorAccumulator struct {
	count int
	abs   float64
	bias  float64
}

func (a *errorAccumulator) add(observed, expected float64) {
	err := expected - observed
	a.count++
	a.abs += math.Abs(err)
	a.bias += err
}

func (a errorAccumulator) result() ErrorMetrics {
	if a.count == 0 {
		return ErrorMetrics{}
	}
	return ErrorMetrics{Intervals: a.count, MAEKW: a.abs / float64(a.count), BiasKW: a.bias / float64(a.count)}
}

func Analyze(inputPath, outputDir string, config Config) (AnalysisSummary, error) {
	location, err := config.Validate()
	if err != nil {
		return AnalysisSummary{}, err
	}
	if err := os.MkdirAll(outputDir, 0755); err != nil {
		return AnalysisSummary{}, fmt.Errorf("create output directory: %w", err)
	}

	profile, err := CreateProfile(inputPath, config.Asset.ID)
	if err != nil {
		return AnalysisSummary{}, err
	}
	if profile.PredominantCadenceM <= 0 {
		return AnalysisSummary{}, errors.New("could not infer a positive CSV cadence")
	}
	if err := WriteJSON(filepath.Join(outputDir, "profile.json"), profile); err != nil {
		return AnalysisSummary{}, err
	}
	if err := validateCalibrationDateCoverage(profile, config.Periods.Calibration); err != nil {
		return AnalysisSummary{}, fmt.Errorf("calibrate models: %w", err)
	}

	physicalScale, regression, trainingCount, err := fitModels(inputPath, config, location, time.Duration(profile.PredominantCadenceM)*time.Minute)
	if err != nil {
		return AnalysisSummary{}, fmt.Errorf("calibrate models: %w", err)
	}

	daily := make(map[string]*DailyResult)
	createPeriodDays(daily, config.Periods.Calibration, "calibration", config, location, profile.PredominantCadenceM)
	createPeriodDays(daily, config.Periods.Validation, "validation", config, location, profile.PredominantCadenceM)
	createPeriodDays(daily, config.Periods.Test, "test", config, location, profile.PredominantCadenceM)
	applyKnownExclusions(daily, config.KnownEvents, location)

	metrics, err := evaluateHistory(inputPath, config, location, time.Duration(profile.PredominantCadenceM)*time.Minute, physicalScale, regression, daily)
	if err != nil {
		return AnalysisSummary{}, fmt.Errorf("evaluate historical periods: %w", err)
	}
	dailyList := sortedDaily(daily)
	for _, day := range dailyList {
		if day.ExpectedMinutes > 0 {
			day.CoveragePct = math.Min(100, day.CoveredMinutes/day.ExpectedMinutes*100)
		}
		day.PhysicalDeficit = deficitFor(day, "physical", config.Analysis)
		day.RegressionDeficit = deficitFor(day, "regression", config.Analysis)
		day.Indeterminate = day.PhysicalDeficit == nil || day.RegressionDeficit == nil
	}
	physicalThreshold := tuneThreshold(dailyList, "validation", "physical", config.Analysis)
	regressionThreshold := tuneThreshold(dailyList, "validation", "regression", config.Analysis)
	thresholds := map[string]float64{"physical": physicalThreshold, "regression": regressionThreshold}
	setAlerts(dailyList, "test", "physical", physicalThreshold, config.Analysis.PersistenceDays)
	setAlerts(dailyList, "test", "regression", regressionThreshold, config.Analysis.PersistenceDays)
	events := make([]outputEvent, 0)
	events = append(events, detectEvents(dailyList, "test", "physical", physicalThreshold, config.Analysis.PersistenceDays)...)
	events = append(events, detectEvents(dailyList, "test", "regression", regressionThreshold, config.Analysis.PersistenceDays)...)
	firstAlerts := make(map[string]AlertTiming)
	for _, event := range events {
		if event.Kind != "persistent_deficit" {
			continue
		}
		current, exists := firstAlerts[event.Model]
		if !exists || event.AlertIssuedDay < current.AlertIssuedDay {
			firstAlerts[event.Model] = AlertTiming{
				FirstDeficitDay: event.FirstDeficitDay,
				AlertIssuedDay:  event.AlertIssuedDay,
				EndDay:          event.End,
			}
		}
	}
	for _, known := range config.KnownEvents {
		events = append(events, outputEvent{
			Model:             "external",
			Kind:              known.Kind,
			Start:             known.Start,
			End:               known.End,
			Details:           known.Description,
			Source:            known.Source,
			ExcludedFromModel: known.ExcludeFromDetection,
		})
	}

	if err := writeDaily(filepath.Join(outputDir, "daily.csv"), dailyList, thresholds, config); err != nil {
		return AnalysisSummary{}, err
	}
	if err := writeEvents(filepath.Join(outputDir, "events.csv"), events); err != nil {
		return AnalysisSummary{}, err
	}
	if err := writeChart(filepath.Join(outputDir, "chart.png"), dailyList, config, thresholds, location); err != nil {
		return AnalysisSummary{}, err
	}

	summary := AnalysisSummary{
		Classification: "exploratory",
		ExploratoryReasons: []string{
			"Asset coordinates, geometry, and thermal parameters are configuration inputs and should be checked against independent metadata.",
			"Model outputs and alerts require validation against independent operational records.",
		},
		File: profile.File,
		ProfileDiagnostics: ProfileDiagnostics{
			Rows:                profile.Rows,
			MalformedRows:       profile.MalformedRows,
			InvalidTimestamps:   profile.InvalidTimestamps,
			PredominantCadenceM: profile.PredominantCadenceM,
			DuplicateTimestamps: profile.DuplicateTimestamps,
			OutOfOrderRows:      profile.OutOfOrderRows,
			GapCount:            profile.GapCount,
		},
		MonthlyCoverage:      profile.Monthly,
		Asset:                config.Asset,
		Periods:              config.Periods,
		ComparisonPeriods:    config.ComparisonPeriods,
		Analysis:             config.Analysis,
		RepairAtLocal:        config.RepairAt,
		Assumptions:          config.Assumptions,
		IrradianceMethod:     "Isotropic transposition of GHI/DHI using the configured location and plane geometry.",
		TemperatureMethod:    "NOCT cell-temperature estimate using ambient temperature and transposed plane-of-array irradiance.",
		PhysicalScale:        physicalScale,
		Regression:           regression,
		CalibrationIntervals: trainingCount,
		ValidationThresholds: thresholds,
		ValidationAlertRates: map[string]float64{
			"physical":   validationRate(dailyList, "physical", physicalThreshold, config.Analysis.PersistenceDays),
			"regression": validationRate(dailyList, "regression", regressionThreshold, config.Analysis.PersistenceDays),
		},
		FirstAlerts:       firstAlerts,
		Errors:            metrics,
		PeriodComparisons: make(map[string]map[string]EnergyComparison, len(config.ComparisonPeriods)),
		KnownEvents:       config.KnownEvents,
		ImportantCaveats: []string{
			"Calibration uses only the configured reference period; unrecorded faults within that period can affect the fitted models.",
			"Only known events marked exclude_from_detection are removed from model fitting and detection; other recorded events remain in the data.",
			"Daily energy uses adjacent valid observations within the cadence limit and never bridges missing intervals.",
			"Missing readings are treated as unknown, not as zero output.",
			"When configured, comparison periods are reported as supplied and are not inferred from event dates.",
			"The first deficit day and alert issue day are reported separately.",
		},
	}
	for _, comparison := range config.ComparisonPeriods {
		summary.PeriodComparisons[comparison.Name] = map[string]EnergyComparison{
			"physical":   compareEnergy(dailyList, "physical", comparison.Period.Start, comparison.Period.End),
			"regression": compareEnergy(dailyList, "regression", comparison.Period.Start, comparison.Period.End),
		}
	}
	if err := WriteJSON(filepath.Join(outputDir, "summary.json"), summary); err != nil {
		return AnalysisSummary{}, err
	}
	return summary, nil
}

func validateCalibrationDateCoverage(profile Profile, calibration Period) error {
	if profile.OutOfOrderRows > 0 || len(profile.FirstTimestamp) < 10 || len(profile.LastTimestamp) < 10 {
		return nil
	}
	firstDate := profile.FirstTimestamp[:10]
	lastDate := profile.LastTimestamp[:10]
	if lastDate < calibration.Start || firstDate >= calibration.End {
		return fmt.Errorf(
			"configured calibration period [%s, %s) does not overlap CSV timestamps %s to %s; adjust the calibration, validation, and test periods to the input date range",
			calibration.Start,
			calibration.End,
			profile.FirstTimestamp,
			profile.LastTimestamp,
		)
	}
	return nil
}

func scanCSV(path string, callback func([]string, map[string]int, int) error) (map[string]int, int, error) {
	return scanCSVRequired(path, []string{
		"timestamp", "Active_Power", "Global_Horizontal_Radiation", "Diffuse_Horizontal_Radiation", "Weather_Temperature_Celsius",
	}, callback)
}

func scanCSVRequired(path string, required []string, callback func([]string, map[string]int, int) error) (map[string]int, int, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, 0, fmt.Errorf("open input CSV: %w", err)
	}
	defer file.Close()

	reader := csv.NewReader(file)
	reader.FieldsPerRecord = -1
	header, err := reader.Read()
	if err != nil {
		return nil, 0, fmt.Errorf("read input CSV header: %w", err)
	}
	indexes := make(map[string]int, len(header))
	for i, name := range header {
		indexes[stringsTrim(name)] = i
	}
	for _, name := range required {
		if _, ok := indexes[name]; !ok {
			return nil, 0, fmt.Errorf("required CSV column %q not found", name)
		}
	}
	malformed := 0
	for rowNumber := 2; ; rowNumber++ {
		record, readErr := reader.Read()
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			if errors.Is(readErr, csv.ErrFieldCount) {
				malformed++
				continue
			}
			var parseError *csv.ParseError
			if errors.As(readErr, &parseError) {
				malformed++
				continue
			}
			return indexes, malformed, fmt.Errorf("read row %d: %w", rowNumber, readErr)
		}
		if len(record) != len(header) {
			malformed++
			continue
		}
		if err := callback(record, indexes, rowNumber); err != nil {
			return indexes, malformed, err
		}
	}
	return indexes, malformed, nil
}

func fitModels(path string, config Config, location *time.Location, cadence time.Duration) (float64, regressionModel, int, error) {
	var samples []modelPoint
	var previous modelPoint
	var previousTime time.Time
	_, _, err := scanCSV(path, func(record []string, indexes map[string]int, row int) error {
		point := makeModelPoint(record, indexes, location, config)
		if point.at.IsZero() {
			return nil
		}
		if !previousTime.IsZero() && !point.at.After(previousTime) {
			return fmt.Errorf("timestamps must be strictly increasing at row %d", row)
		}
		if previous.valid && point.valid {
			delta := point.at.Sub(previous.at)
			midpoint := previous.at.Add(delta / 2)
			if delta > 0 && delta <= cadence*3/2 &&
				config.Periods.Calibration.contains(midpoint, location) &&
				!excludedAt(midpoint, config.KnownEvents, location) &&
				daylightInterval(previous, point, config) {
				samples = append(samples, averagePoint(previous, point))
			}
		}
		previous, previousTime = point, point.at
		return nil
	})
	if err != nil {
		return 0, regressionModel{}, 0, err
	}
	if len(samples) < 100 {
		return 0, regressionModel{}, len(samples), fmt.Errorf("only %d eligible calibration intervals; at least 100 are required", len(samples))
	}

	scale := fitPhysicalScale(samples, config.Asset)
	regression, err := fitRegression(samples)
	if err != nil {
		return 0, regressionModel{}, len(samples), err
	}
	return scale, regression, len(samples), nil
}

func averagePoint(a, b modelPoint) modelPoint {
	return modelPoint{
		at:          a.at.Add(b.at.Sub(a.at) / 2),
		ghi:         (a.ghi + b.ghi) / 2,
		dhi:         (a.dhi + b.dhi) / 2,
		ambientTemp: (a.ambientTemp + b.ambientTemp) / 2,
		observedKW:  (a.observedKW + b.observedKW) / 2,
		poa:         (a.poa + b.poa) / 2,
		cellTemp:    (a.cellTemp + b.cellTemp) / 2,
		valid:       a.valid && b.valid,
	}
}

func fitPhysicalScale(samples []modelPoint, asset AssetConfig) float64 {
	lower, upper := 0.3, 2.0
	for i := 0; i < 80; i++ {
		m1 := lower + (upper-lower)*0.38196601125
		m2 := lower + (upper-lower)*0.61803398875
		if physicalLoss(samples, asset, m1) < physicalLoss(samples, asset, m2) {
			upper = m2
		} else {
			lower = m1
		}
	}
	return (lower + upper) / 2
}

func physicalLoss(samples []modelPoint, asset AssetConfig, scale float64) float64 {
	loss := 0.0
	for _, sample := range samples {
		delta := predictPhysical(sample.poa, sample.cellTemp, scale, asset) - sample.observedKW
		loss += delta * delta
	}
	return loss
}

func fitRegression(samples []modelPoint) (regressionModel, error) {
	var fit regressionAccumulator
	for _, sample := range samples {
		fit.add(sample.poa, sample.ambientTemp, sample.observedKW)
	}
	return fit.result()
}

type regressionAccumulator struct {
	matrix [3][4]float64
	count  int
}

func (fit *regressionAccumulator) add(irradiance, ambientTemp, observedKW float64) {
	x := [3]float64{1, irradiance / 1000, (irradiance / 1000) * (ambientTemp - 25)}
	for i := 0; i < 3; i++ {
		for j := 0; j < 3; j++ {
			fit.matrix[i][j] += x[i] * x[j]
		}
		fit.matrix[i][3] += x[i] * observedKW
	}
	fit.count++
}

func (fit regressionAccumulator) result() (regressionModel, error) {
	coefficients, ok := solve3(fit.matrix)
	if !ok {
		return regressionModel{}, errors.New("could not fit regression model: singular calibration matrix")
	}
	return regressionModel{Intercept: coefficients[0], Irradiance: coefficients[1], TempTerm: coefficients[2]}, nil
}

func solve3(matrix [3][4]float64) ([3]float64, bool) {
	for col := 0; col < 3; col++ {
		pivot := col
		for row := col + 1; row < 3; row++ {
			if math.Abs(matrix[row][col]) > math.Abs(matrix[pivot][col]) {
				pivot = row
			}
		}
		if math.Abs(matrix[pivot][col]) < 1e-12 {
			return [3]float64{}, false
		}
		matrix[col], matrix[pivot] = matrix[pivot], matrix[col]
		divisor := matrix[col][col]
		for j := col; j < 4; j++ {
			matrix[col][j] /= divisor
		}
		for row := 0; row < 3; row++ {
			if row == col {
				continue
			}
			factor := matrix[row][col]
			for j := col; j < 4; j++ {
				matrix[row][j] -= factor * matrix[col][j]
			}
		}
	}
	return [3]float64{matrix[0][3], matrix[1][3], matrix[2][3]}, true
}

func evaluateHistory(path string, config Config, location *time.Location, cadence time.Duration, scale float64, regression regressionModel, daily map[string]*DailyResult) (map[string]PeriodMetrics, error) {
	metrics := map[string]PeriodMetrics{
		"calibration": {}, "validation": {}, "test": {},
	}
	var physicalError, regressionError = map[string]*errorAccumulator{}, map[string]*errorAccumulator{}
	for phase := range metrics {
		physicalError[phase], regressionError[phase] = &errorAccumulator{}, &errorAccumulator{}
	}
	var previous modelPoint
	var previousTime time.Time
	_, _, err := scanCSV(path, func(record []string, indexes map[string]int, row int) error {
		point := makeModelPoint(record, indexes, location, config)
		if point.at.IsZero() {
			return nil
		}
		if !previousTime.IsZero() && !point.at.After(previousTime) {
			return fmt.Errorf("timestamps must be strictly increasing at row %d", row)
		}
		if previous.valid && point.valid {
			delta := point.at.Sub(previous.at)
			midpoint := previous.at.Add(delta / 2)
			if delta > 0 && delta <= cadence*3/2 &&
				!excludedAt(midpoint, config.KnownEvents, location) &&
				daylightInterval(previous, point, config) {
				average := averagePoint(previous, point)
				phase := phaseFor(midpoint, config, location)
				if phase != "" {
					physicalA := predictPhysical(previous.poa, previous.cellTemp, scale, config.Asset)
					physicalB := predictPhysical(point.poa, point.cellTemp, scale, config.Asset)
					regressionA := predictRegression(previous.poa, previous.ambientTemp, regression, config.Asset)
					regressionB := predictRegression(point.poa, point.ambientTemp, regression, config.Asset)
					physicalError[phase].add(average.observedKW, (physicalA+physicalB)/2)
					regressionError[phase].add(average.observedKW, (regressionA+regressionB)/2)
					addInterval(daily, previous, point, physicalA, physicalB, regressionA, regressionB)
				}
			}
		}
		previous, previousTime = point, point.at
		return nil
	})
	if err != nil {
		return nil, err
	}
	for phase := range metrics {
		metrics[phase] = PeriodMetrics{
			Physical:   physicalError[phase].result(),
			Regression: regressionError[phase].result(),
		}
	}
	return metrics, nil
}

func daylightInterval(a, b modelPoint, config Config) bool {
	midpoint := a.at.Add(b.at.Sub(a.at) / 2)
	return solarElevation(midpoint, config.Asset.Latitude, config.Asset.Longitude) > 5 &&
		(a.poa+b.poa)/2 >= config.Analysis.DaylightThresholdWM2
}

func phaseFor(at time.Time, config Config, location *time.Location) string {
	for _, item := range []struct {
		name   string
		period Period
	}{
		{"calibration", config.Periods.Calibration},
		{"validation", config.Periods.Validation},
		{"test", config.Periods.Test},
	} {
		if item.period.contains(at, location) {
			return item.name
		}
	}
	return ""
}

func createPeriodDays(days map[string]*DailyResult, period Period, phase string, config Config, location *time.Location, cadenceMinutes int64) {
	start, _ := parseDate(period.Start, location)
	end, _ := parseDate(period.End, location)
	for date := start; date.Before(end); date = date.AddDate(0, 0, 1) {
		key := date.Format("2006-01-02")
		expected := 0.0
		dayStart := date
		nextDate := date.AddDate(0, 0, 1)
		for at := dayStart; at.Before(nextDate); at = at.Add(time.Duration(cadenceMinutes) * time.Minute) {
			mid := at.Add(time.Duration(cadenceMinutes) * time.Minute / 2)
			if solarElevation(mid, config.Asset.Latitude, config.Asset.Longitude) > 5 {
				expected += float64(cadenceMinutes)
			}
		}
		days[key] = &DailyResult{Date: key, Phase: phase, ExpectedMinutes: expected}
	}
}

func addInterval(days map[string]*DailyResult, a, b modelPoint, physicalA, physicalB, regressionA, regressionB float64) {
	delta := b.at.Sub(a.at)
	start := a.at
	end := b.at
	if start.Location() != end.Location() {
		start, end = start.In(a.at.Location()), end.In(a.at.Location())
	}
	for start.Before(end) {
		nextMidnight := time.Date(start.Year(), start.Month(), start.Day()+1, 0, 0, 0, 0, start.Location())
		segmentEnd := end
		if nextMidnight.Before(end) {
			segmentEnd = nextMidnight
		}
		key := start.Format("2006-01-02")
		day := days[key]
		if day != nil {
			fractionStart := float64(start.Sub(a.at)) / float64(delta)
			fractionEnd := float64(segmentEnd.Sub(a.at)) / float64(delta)
			measuredStart := interpolate(a.observedKW, b.observedKW, fractionStart)
			measuredEnd := interpolate(a.observedKW, b.observedKW, fractionEnd)
			physicalStart := interpolate(physicalA, physicalB, fractionStart)
			physicalEnd := interpolate(physicalA, physicalB, fractionEnd)
			regressionStart := interpolate(regressionA, regressionB, fractionStart)
			regressionEnd := interpolate(regressionA, regressionB, fractionEnd)
			hours := segmentEnd.Sub(start).Hours()
			day.MeasuredKWh += (measuredStart + measuredEnd) / 2 * hours
			day.PhysicalKWh += (physicalStart + physicalEnd) / 2 * hours
			day.RegressionKWh += (regressionStart + regressionEnd) / 2 * hours
			day.CoveredMinutes += segmentEnd.Sub(start).Minutes()
			day.Intervals++
		}
		start = segmentEnd
	}
}

func interpolate(a, b, fraction float64) float64 {
	return a + (b-a)*fraction
}

func sortedDaily(days map[string]*DailyResult) []*DailyResult {
	result := make([]*DailyResult, 0, len(days))
	for _, day := range days {
		result = append(result, day)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Date < result[j].Date })
	return result
}

func tuneThreshold(days []*DailyResult, phase, model string, settings AnalysisConfig) float64 {
	candidates := make([]float64, 0)
	validDays := 0
	for _, day := range days {
		if day.Phase != phase {
			continue
		}
		deficit := deficitFor(day, model, settings)
		if deficit != nil {
			candidates = append(candidates, *deficit)
			validDays++
		}
	}
	if len(candidates) == 0 {
		return 100
	}
	sort.Float64s(candidates)
	unique := candidates[:0]
	for _, value := range candidates {
		if len(unique) == 0 || value != unique[len(unique)-1] {
			unique = append(unique, value)
		}
	}
	bestThreshold := unique[len(unique)-1] + 1e-6
	bestDifference := math.Inf(1)
	targetEpisodes := settings.TargetAlertsPer30Days * float64(validDays) / 30
	for _, candidate := range unique {
		episodes := countEpisodes(days, phase, model, candidate, settings)
		difference := math.Abs(float64(episodes) - targetEpisodes)
		if difference < bestDifference || (difference == bestDifference && candidate > bestThreshold) {
			bestDifference, bestThreshold = difference, candidate
		}
	}
	return bestThreshold
}

func deficitFor(day *DailyResult, model string, settings AnalysisConfig) *float64 {
	if day == nil || day.ExcludedReason != "" || day.ExpectedMinutes <= 0 || day.CoveredMinutes/day.ExpectedMinutes*100 < settings.MinDailyCoveragePercent {
		return nil
	}
	var expected float64
	switch model {
	case "physical":
		expected = day.PhysicalKWh
	case "regression":
		expected = day.RegressionKWh
	default:
		return nil
	}
	if expected <= 0 {
		return nil
	}
	value := 100 * (expected - day.MeasuredKWh) / expected
	return &value
}

func countEpisodes(days []*DailyResult, phase, model string, threshold float64, settings AnalysisConfig) int {
	episodes, streak := 0, 0
	for _, day := range days {
		if day.Phase != phase {
			streak = 0
			continue
		}
		deficit := deficitFor(day, model, settings)
		if deficit == nil || *deficit <= threshold {
			streak = 0
			continue
		}
		streak++
		if streak == settings.PersistenceDays {
			episodes++
		}
	}
	return episodes
}

func validationRate(days []*DailyResult, model string, threshold float64, persistence int) float64 {
	valid, episodes := 0, 0
	streak := 0
	for _, day := range days {
		if day.Phase != "validation" {
			streak = 0
			continue
		}
		deficit := day.PhysicalDeficit
		if model == "regression" {
			deficit = day.RegressionDeficit
		}
		if deficit == nil {
			streak = 0
			continue
		}
		valid++
		if *deficit > threshold {
			streak++
			if streak == persistence {
				episodes++
			}
		} else {
			streak = 0
		}
	}
	if valid == 0 {
		return 0
	}
	return float64(episodes) * 30 / float64(valid)
}

func setAlerts(days []*DailyResult, phase, model string, threshold float64, persistence int) {
	streak, onset := 0, -1
	for i, day := range days {
		if day.Phase != phase {
			streak, onset = 0, -1
			continue
		}
		deficit := day.PhysicalDeficit
		if model == "regression" {
			deficit = day.RegressionDeficit
		}
		if deficit == nil {
			streak, onset = 0, -1
			continue
		}
		if *deficit > threshold {
			if streak == 0 {
				onset = i
			}
			streak++
			if streak >= persistence {
				if model == "physical" {
					day.PhysicalAlert = true
					if streak == persistence {
						days[onset].PhysicalOnset = true
						day.PhysicalAlertIssued = day.Date
					}
				} else {
					day.RegressionAlert = true
					if streak == persistence {
						days[onset].RegressionOnset = true
						day.RegressionAlertIssued = day.Date
					}
				}
			}
		} else {
			streak, onset = 0, -1
		}
	}
}

type outputEvent struct {
	Model             string
	Kind              string
	Start             string
	End               string
	FirstDeficitDay   string
	AlertIssuedDay    string
	ThresholdPercent  float64
	Details           string
	Source            string
	ExcludedFromModel bool
}

func detectEvents(days []*DailyResult, phase, model string, threshold float64, persistence int) []outputEvent {
	var events []outputEvent
	streak := 0
	onset := ""
	var lastDay string
	for _, day := range days {
		if day.Phase != phase {
			if streak >= persistence {
				events = append(events, outputEvent{Model: model, Kind: "persistent_deficit", Start: onset, End: lastDay, FirstDeficitDay: onset, AlertIssuedDay: alertDay(onset, days, phase, model, threshold, persistence), ThresholdPercent: threshold, Details: fmt.Sprintf("Deficit exceeded the validation threshold for %d consecutive eligible days.", persistence)})
			}
			streak, onset = 0, ""
			continue
		}
		deficit := day.PhysicalDeficit
		if model == "regression" {
			deficit = day.RegressionDeficit
		}
		if deficit == nil || *deficit <= threshold {
			if streak >= persistence {
				events = append(events, outputEvent{Model: model, Kind: "persistent_deficit", Start: onset, End: lastDay, FirstDeficitDay: onset, AlertIssuedDay: alertDay(onset, days, phase, model, threshold, persistence), ThresholdPercent: threshold, Details: fmt.Sprintf("Deficit exceeded the validation threshold for %d consecutive eligible days.", persistence)})
			}
			streak, onset = 0, ""
			continue
		}
		if streak == 0 {
			onset = day.Date
		}
		streak++
		lastDay = day.Date
	}
	if streak >= persistence {
		events = append(events, outputEvent{Model: model, Kind: "persistent_deficit", Start: onset, End: lastDay, FirstDeficitDay: onset, AlertIssuedDay: alertDay(onset, days, phase, model, threshold, persistence), ThresholdPercent: threshold, Details: fmt.Sprintf("Deficit exceeded the validation threshold for %d consecutive eligible days.", persistence)})
	}
	return events
}

func alertDay(onset string, days []*DailyResult, phase, model string, threshold float64, persistence int) string {
	streak := 0
	for _, day := range days {
		if day.Phase != phase || day.Date < onset {
			continue
		}
		deficit := day.PhysicalDeficit
		if model == "regression" {
			deficit = day.RegressionDeficit
		}
		if deficit == nil || *deficit <= threshold {
			return ""
		}
		streak++
		if streak == persistence {
			return day.Date
		}
	}
	return ""
}

func compareEnergy(days []*DailyResult, model, start, end string) EnergyComparison {
	var result EnergyComparison
	var streak int
	for _, day := range days {
		if day.Date < start || day.Date >= end || day.Indeterminate {
			streak = 0
			continue
		}
		expected := day.PhysicalKWh
		if model == "regression" {
			expected = day.RegressionKWh
		}
		result.Days++
		result.MeasuredKWh += day.MeasuredKWh
		result.ExpectedKWh += expected
		alert := day.PhysicalAlert
		if model == "regression" {
			alert = day.RegressionAlert
		}
		if alert {
			result.AlertDays++
			streak++
			if streak == 1 {
				result.AlertEpisodes++
			}
		} else {
			streak = 0
		}
	}
	if result.ExpectedKWh > 0 {
		result.DeficitPct = 100 * (result.ExpectedKWh - result.MeasuredKWh) / result.ExpectedKWh
	}
	return result
}

func applyKnownExclusions(days map[string]*DailyResult, events []KnownEvent, location *time.Location) {
	for _, event := range events {
		if !event.ExcludeFromDetection {
			continue
		}
		start, startErr := time.ParseInLocation("2006-01-02 15:04:05", event.Start, location)
		end, endErr := time.ParseInLocation("2006-01-02 15:04:05", event.End, location)
		if startErr != nil || endErr != nil || !start.Before(end) {
			continue
		}
		localStart := start.In(location)
		for date := time.Date(localStart.Year(), localStart.Month(), localStart.Day(), 0, 0, 0, 0, location); date.Before(end); date = date.AddDate(0, 0, 1) {
			key := date.Format("2006-01-02")
			if day := days[key]; day != nil {
				if day.ExcludedReason == "" {
					day.ExcludedReason = event.Kind + ": " + event.Description
				} else {
					day.ExcludedReason += " | " + event.Kind
				}
			}
		}
	}
}

func excludedAt(at time.Time, events []KnownEvent, location *time.Location) bool {
	local := at.In(location)
	for _, event := range events {
		if !event.ExcludeFromDetection {
			continue
		}
		start, startErr := time.ParseInLocation("2006-01-02 15:04:05", event.Start, location)
		end, endErr := time.ParseInLocation("2006-01-02 15:04:05", event.End, location)
		if startErr == nil && endErr == nil && !local.Before(start) && local.Before(end) {
			return true
		}
	}
	return false
}

func writeDaily(path string, days []*DailyResult, thresholds map[string]float64, config Config) error {
	file, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("create daily.csv: %w", err)
	}
	writer := csv.NewWriter(file)
	err = writer.Write([]string{"date", "phase", "coverage_percent", "eligible_intervals", "measured_energy_kwh", "physical_expected_kwh", "regression_expected_kwh", "physical_deficit_percent", "regression_deficit_percent", "physical_threshold_percent", "regression_threshold_percent", "physical_alert", "regression_alert", "physical_first_deficit_day", "physical_alert_issued_day", "regression_first_deficit_day", "regression_alert_issued_day", "status", "excluded_reason"})
	for _, day := range days {
		if err != nil {
			break
		}
		if day.ExpectedMinutes > 0 {
			day.CoveragePct = day.CoveredMinutes / day.ExpectedMinutes * 100
			if day.CoveragePct > 100 {
				day.CoveragePct = 100
			}
		}
		day.PhysicalDeficit = deficitFor(day, "physical", config.Analysis)
		day.RegressionDeficit = deficitFor(day, "regression", config.Analysis)
		day.Indeterminate = day.PhysicalDeficit == nil || day.RegressionDeficit == nil
		status := "valid"
		if day.Indeterminate {
			status = "indeterminate"
		}
		if day.ExcludedReason != "" {
			status = "excluded_known_event"
		}
		err = writer.Write([]string{
			day.Date, day.Phase, fmtFloat(day.CoveragePct), strconv.Itoa(day.Intervals),
			fmtFloat(day.MeasuredKWh), fmtFloat(day.PhysicalKWh), fmtFloat(day.RegressionKWh),
			fmtNullable(day.PhysicalDeficit), fmtNullable(day.RegressionDeficit),
			fmtFloat(thresholds["physical"]), fmtFloat(thresholds["regression"]),
			strconv.FormatBool(day.PhysicalAlert), strconv.FormatBool(day.RegressionAlert),
			onsetDate(day.PhysicalOnset, day.Date), day.PhysicalAlertIssued,
			onsetDate(day.RegressionOnset, day.Date), day.RegressionAlertIssued, status, day.ExcludedReason,
		})
	}
	writer.Flush()
	if err == nil {
		err = writer.Error()
	}
	closeErr := file.Close()
	if err != nil {
		return fmt.Errorf("write daily.csv: %w", err)
	}
	if closeErr != nil {
		return fmt.Errorf("close daily.csv: %w", closeErr)
	}
	return nil
}

func onsetDate(isOnset bool, date string) string {
	if isOnset {
		return date
	}
	return ""
}

func writeEvents(path string, events []outputEvent) error {
	file, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("create events.csv: %w", err)
	}
	writer := csv.NewWriter(file)
	if err := writer.Write([]string{"model", "kind", "start_local", "end_local", "first_deficit_day", "alert_issued_day", "threshold_percent", "details", "source", "excluded_from_model"}); err != nil {
		file.Close()
		return err
	}
	for _, event := range events {
		if err := writer.Write([]string{event.Model, event.Kind, event.Start, event.End, event.FirstDeficitDay, event.AlertIssuedDay, fmtFloat(event.ThresholdPercent), event.Details, event.Source, strconv.FormatBool(event.ExcludedFromModel)}); err != nil {
			file.Close()
			return fmt.Errorf("write events.csv: %w", err)
		}
	}
	writer.Flush()
	err = writer.Error()
	closeErr := file.Close()
	if err != nil {
		return fmt.Errorf("write events.csv: %w", err)
	}
	if closeErr != nil {
		return fmt.Errorf("close events.csv: %w", closeErr)
	}
	return nil
}

func fmtFloat(value float64) string {
	return strconv.FormatFloat(value, 'f', 6, 64)
}

func fmtNullable(value *float64) string {
	if value == nil {
		return ""
	}
	return fmtFloat(*value)
}

func stringsTrim(value string) string {
	return strings.TrimSpace(value)
}
