package replay

import (
	"encoding/csv"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

const csvOnlyDaylightThresholdWM2 = 50.0

type CSVOnlyDaily struct {
	Date        string
	Intervals   int
	MeasuredKWh float64
	ExpectedKWh float64
	DeficitPct  *float64
	Status      string
}

type CSVOnlySummary struct {
	Classification     string             `json:"classification"`
	AnalysisType       string             `json:"analysis_type"`
	File               FileIdentity       `json:"file"`
	AssetID            string             `json:"asset_id,omitempty"`
	FirstTimestamp     string             `json:"first_timestamp"`
	LastTimestamp      string             `json:"last_timestamp"`
	ProfileDiagnostics ProfileDiagnostics `json:"profile_diagnostics"`
	Model              string             `json:"model"`
	ModelFitScope      string             `json:"model_fit_scope"`
	DaylightThreshold  float64            `json:"daylight_threshold_w_m2"`
	FitIntervals       int                `json:"fit_intervals"`
	Regression         regressionModel    `json:"fitted_regression"`
	InSamplePowerError ErrorMetrics       `json:"in_sample_power_error_kw"`
	EventLabelsUsed    bool               `json:"external_event_labels_used"`
	Caveats            []string           `json:"caveats"`
}

type csvOnlyPoint struct {
	at          time.Time
	ghi         float64
	ambientTemp float64
	observedKW  float64
	valid       bool
}

func AnalyzeCSVOnly(inputPath, outputDir, assetID string) (CSVOnlySummary, error) {
	if err := os.MkdirAll(outputDir, 0755); err != nil {
		return CSVOnlySummary{}, fmt.Errorf("create output directory: %w", err)
	}
	profile, err := CreateProfile(inputPath, assetID)
	if err != nil {
		return CSVOnlySummary{}, err
	}
	if profile.PredominantCadenceM <= 0 {
		return CSVOnlySummary{}, errors.New("could not infer a positive CSV cadence")
	}
	if profile.DuplicateTimestamps > 0 || profile.OutOfOrderRows > 0 {
		return CSVOnlySummary{}, fmt.Errorf(
			"CSV timestamps are not strictly increasing: %d duplicates and %d out-of-order rows; sort and deduplicate the input before analysis",
			profile.DuplicateTimestamps,
			profile.OutOfOrderRows,
		)
	}
	if profile.FirstTimestamp == "" || profile.LastTimestamp == "" {
		return CSVOnlySummary{}, errors.New("CSV contains no valid timestamps")
	}
	if err := WriteJSON(filepath.Join(outputDir, "profile.json"), profile); err != nil {
		return CSVOnlySummary{}, err
	}

	cadence := time.Duration(profile.PredominantCadenceM) * time.Minute
	model, fitCount, invalid, err := fitCSVOnlyRegression(inputPath, cadence)
	if err != nil {
		return CSVOnlySummary{}, err
	}
	daily, metrics, err := evaluateCSVOnlyRegression(inputPath, cadence, model, profile)
	if err != nil {
		return CSVOnlySummary{}, err
	}
	if err := writeCSVOnlyDaily(filepath.Join(outputDir, "daily.csv"), daily); err != nil {
		return CSVOnlySummary{}, err
	}
	if err := writeCSVOnlyEvents(filepath.Join(outputDir, "events.csv")); err != nil {
		return CSVOnlySummary{}, err
	}
	if err := writeCSVOnlyChart(filepath.Join(outputDir, "chart.png"), daily); err != nil {
		return CSVOnlySummary{}, err
	}

	summary := CSVOnlySummary{
		Classification: "exploratory",
		AnalysisType:   "csv_only_statistical_reference",
		File:           profile.File,
		AssetID:        profile.AssetID,
		FirstTimestamp: profile.FirstTimestamp,
		LastTimestamp:  profile.LastTimestamp,
		ProfileDiagnostics: ProfileDiagnostics{
			Rows:                profile.Rows,
			MalformedRows:       profile.MalformedRows,
			InvalidTimestamps:   profile.InvalidTimestamps,
			PredominantCadenceM: profile.PredominantCadenceM,
			DuplicateTimestamps: profile.DuplicateTimestamps,
			OutOfOrderRows:      profile.OutOfOrderRows,
			GapCount:            profile.GapCount,
		},
		Model:             "AC power regression on GHI and ambient temperature",
		ModelFitScope:     "Fitted to all valid adjacent daytime intervals in the input; this is an in-sample statistical reference, not a healthy-operation baseline.",
		DaylightThreshold: csvOnlyDaylightThresholdWM2,
		FitIntervals:      fitCount,
		Regression:        model,
		InSamplePowerError: ErrorMetrics{
			Intervals: metrics.Intervals,
			MAEKW:     metrics.MAEKW,
			BiasKW:    metrics.BiasKW,
		},
		EventLabelsUsed: false,
		Caveats: []string{
			"The statistical reference is fitted across the complete input, so it can absorb persistent performance changes; it does not identify a fault or its cause.",
			"No physical asset metadata, repair dates, or external event labels are used.",
			"Daily energy uses only adjacent valid daytime intervals no longer than 1.5 times the predominant cadence; missing intervals are never bridged.",
			"Offset-free timestamps are treated as local wall-clock values for date grouping, not converted to UTC.",
			fmt.Sprintf("%d rows had invalid values required by the statistical model and were excluded.", invalid),
		},
	}
	if err := WriteJSON(filepath.Join(outputDir, "summary.json"), summary); err != nil {
		return CSVOnlySummary{}, err
	}
	return summary, nil
}

func fitCSVOnlyRegression(path string, cadence time.Duration) (regressionModel, int, int, error) {
	var fit regressionAccumulator
	invalid := 0
	invalid, err := walkCSVOnlyIntervals(path, cadence, func(a, b csvOnlyPoint) {
		if (a.ghi+b.ghi)/2 < csvOnlyDaylightThresholdWM2 {
			return
		}
		avgGHI := (a.ghi + b.ghi) / 2
		avgTemp := (a.ambientTemp + b.ambientTemp) / 2
		avgPower := (a.observedKW + b.observedKW) / 2
		fit.add(avgGHI, avgTemp, avgPower)
	})
	if err != nil {
		return regressionModel{}, 0, invalid, err
	}
	if fit.count < 100 {
		return regressionModel{}, fit.count, invalid, fmt.Errorf(
			"only %d valid adjacent daytime intervals are available to fit the statistical model; at least 100 are required",
			fit.count,
		)
	}
	model, err := fit.result()
	return model, fit.count, invalid, err
}

func evaluateCSVOnlyRegression(path string, cadence time.Duration, model regressionModel, profile Profile) ([]*CSVOnlyDaily, ErrorMetrics, error) {
	days, err := makeCSVOnlyDays(profile.FirstTimestamp, profile.LastTimestamp)
	if err != nil {
		return nil, ErrorMetrics{}, err
	}
	metrics := &errorAccumulator{}
	_, err = walkCSVOnlyIntervals(path, cadence, func(a, b csvOnlyPoint) {
		if (a.ghi+b.ghi)/2 < csvOnlyDaylightThresholdWM2 {
			return
		}
		expectedA := predictCSVOnly(model, a.ghi, a.ambientTemp)
		expectedB := predictCSVOnly(model, b.ghi, b.ambientTemp)
		averageObserved := (a.observedKW + b.observedKW) / 2
		averageExpected := (expectedA + expectedB) / 2
		metrics.add(averageObserved, averageExpected)
		addCSVOnlyInterval(days, a, b, expectedA, expectedB)
	})
	if err != nil {
		return nil, ErrorMetrics{}, err
	}
	for _, day := range days {
		if day.Intervals == 0 || day.ExpectedKWh <= 0 {
			day.Status = "indeterminate"
			continue
		}
		deficit := 100 * (day.ExpectedKWh - day.MeasuredKWh) / day.ExpectedKWh
		day.DeficitPct = &deficit
		day.Status = "valid"
	}
	return days, metrics.result(), nil
}

func walkCSVOnlyIntervals(path string, cadence time.Duration, visit func(csvOnlyPoint, csvOnlyPoint)) (int, error) {
	var previous csvOnlyPoint
	var previousTime time.Time
	invalid := 0
	_, _, err := scanCSVRequired(path, []string{
		"timestamp", "Active_Power", "Global_Horizontal_Radiation", "Weather_Temperature_Celsius",
	}, func(record []string, indexes map[string]int, row int) error {
		point := parseCSVOnlyPoint(record, indexes)
		if point.at.IsZero() {
			invalid++
			previous, previousTime = csvOnlyPoint{}, time.Time{}
			return nil
		}
		if !previousTime.IsZero() && !point.at.After(previousTime) {
			return fmt.Errorf("timestamps must be strictly increasing at row %d", row)
		}
		previousTime = point.at
		if !point.valid {
			invalid++
			previous = point
			return nil
		}
		if previous.valid {
			delta := point.at.Sub(previous.at)
			if delta > 0 && delta <= cadence*3/2 {
				visit(previous, point)
			}
		}
		previous = point
		return nil
	})
	return invalid, err
}

func parseCSVOnlyPoint(record []string, indexes map[string]int) csvOnlyPoint {
	var point csvOnlyPoint
	timestamp, err := time.ParseInLocation("2006-01-02 15:04:05", record[indexes["timestamp"]], time.UTC)
	if err != nil {
		return point
	}
	point.at = timestamp
	values := make([]float64, 3)
	for i, name := range []string{"Active_Power", "Global_Horizontal_Radiation", "Weather_Temperature_Celsius"} {
		value, err := strconv.ParseFloat(record[indexes[name]], 64)
		if err != nil || !finite(value) {
			return point
		}
		values[i] = value
	}
	power, ghi, ambient := values[0], values[1], values[2]
	if power < -0.05 || ghi < -3 || ghi > 2000 || ambient < -50 || ambient > 80 {
		return point
	}
	if power < 0 {
		power = 0
	}
	if ghi < 0 {
		ghi = 0
	}
	point.observedKW, point.ghi, point.ambientTemp = power, ghi, ambient
	point.valid = true
	return point
}

func predictCSVOnly(model regressionModel, ghi, ambientTemp float64) float64 {
	irradiance := ghi / 1000
	power := model.Intercept + model.Irradiance*irradiance +
		model.TempTerm*irradiance*(ambientTemp-25)
	if !finite(power) || power < 0 {
		return 0
	}
	return power
}

func makeCSVOnlyDays(firstTimestamp, lastTimestamp string) ([]*CSVOnlyDaily, error) {
	first, err := time.Parse("2006-01-02", firstTimestamp[:10])
	if err != nil {
		return nil, fmt.Errorf("parse first CSV date: %w", err)
	}
	last, err := time.Parse("2006-01-02", lastTimestamp[:10])
	if err != nil {
		return nil, fmt.Errorf("parse last CSV date: %w", err)
	}
	days := make([]*CSVOnlyDaily, 0)
	for date := first; !date.After(last); date = date.AddDate(0, 0, 1) {
		days = append(days, &CSVOnlyDaily{Date: date.Format("2006-01-02")})
	}
	return days, nil
}

func addCSVOnlyInterval(days []*CSVOnlyDaily, a, b csvOnlyPoint, expectedA, expectedB float64) {
	duration := b.at.Sub(a.at)
	start, end := a.at, b.at
	for start.Before(end) {
		nextMidnight := time.Date(start.Year(), start.Month(), start.Day()+1, 0, 0, 0, 0, start.Location())
		segmentEnd := end
		if nextMidnight.Before(end) {
			segmentEnd = nextMidnight
		}
		currentDate, _ := time.Parse("2006-01-02", start.Format("2006-01-02"))
		firstDate, _ := time.Parse("2006-01-02", days[0].Date)
		dayIndex := int(currentDate.Sub(firstDate).Hours() / 24)
		if dayIndex >= 0 && dayIndex < len(days) && days[dayIndex].Date == start.Format("2006-01-02") {
			fractionStart := float64(start.Sub(a.at)) / float64(duration)
			fractionEnd := float64(segmentEnd.Sub(a.at)) / float64(duration)
			measuredStart := interpolate(a.observedKW, b.observedKW, fractionStart)
			measuredEnd := interpolate(a.observedKW, b.observedKW, fractionEnd)
			expectedStart := interpolate(expectedA, expectedB, fractionStart)
			expectedEnd := interpolate(expectedA, expectedB, fractionEnd)
			hours := segmentEnd.Sub(start).Hours()
			days[dayIndex].MeasuredKWh += (measuredStart + measuredEnd) / 2 * hours
			days[dayIndex].ExpectedKWh += (expectedStart + expectedEnd) / 2 * hours
			days[dayIndex].Intervals++
		}
		start = segmentEnd
	}
}

func writeCSVOnlyDaily(path string, days []*CSVOnlyDaily) error {
	file, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("create daily.csv: %w", err)
	}
	writer := csv.NewWriter(file)
	if err := writer.Write([]string{"date", "eligible_intervals", "measured_energy_kwh", "statistical_expected_energy_kwh", "deficit_percent", "status"}); err != nil {
		file.Close()
		return err
	}
	for _, day := range days {
		deficit := ""
		if day.DeficitPct != nil {
			deficit = strconv.FormatFloat(*day.DeficitPct, 'f', 6, 64)
		}
		if err := writer.Write([]string{
			day.Date,
			strconv.Itoa(day.Intervals),
			strconv.FormatFloat(day.MeasuredKWh, 'f', 6, 64),
			strconv.FormatFloat(day.ExpectedKWh, 'f', 6, 64),
			deficit,
			day.Status,
		}); err != nil {
			file.Close()
			return err
		}
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close daily.csv: %w", err)
	}
	return nil
}

func writeCSVOnlyEvents(path string) error {
	file, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("create events.csv: %w", err)
	}
	writer := csv.NewWriter(file)
	if err := writer.Write([]string{"kind", "start_local", "end_local", "model", "details", "source"}); err != nil {
		file.Close()
		return err
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close events.csv: %w", err)
	}
	return nil
}

func writeCSVOnlyChart(path string, days []*CSVOnlyDaily) error {
	const width, height = 1400, 900
	const left, right = 90, 1360
	const top1, bottom1 = 70, 420
	const top2, bottom2 = 510, 850
	colors := map[string]color.RGBA{
		"observed": {R: 30, G: 90, B: 190, A: 255},
		"expected": {R: 20, G: 145, B: 85, A: 255},
		"grid":     {R: 220, G: 220, B: 220, A: 255},
	}
	canvas := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.Draw(canvas, canvas.Bounds(), &image.Uniform{C: color.White}, image.Point{}, draw.Src)
	chartDays := make([]*DailyResult, len(days))
	maxEnergy := 0.0
	minDeficit, maxDeficit := math.Inf(1), math.Inf(-1)
	for i, day := range days {
		chartDays[i] = &DailyResult{
			Date: day.Date, Phase: "test", MeasuredKWh: day.MeasuredKWh,
			RegressionKWh: day.ExpectedKWh, RegressionDeficit: day.DeficitPct,
			Indeterminate: day.Status != "valid",
		}
		maxEnergy = math.Max(maxEnergy, math.Max(day.MeasuredKWh, day.ExpectedKWh))
		if day.DeficitPct != nil {
			minDeficit = math.Min(minDeficit, *day.DeficitPct)
			maxDeficit = math.Max(maxDeficit, *day.DeficitPct)
		}
	}
	if len(chartDays) == 0 {
		return errors.New("no daily results available for chart")
	}
	if maxEnergy <= 0 {
		maxEnergy = 1
	}
	if !finite(minDeficit) || !finite(maxDeficit) || maxDeficit <= minDeficit {
		minDeficit, maxDeficit = -10, 10
	}
	padding := math.Max(5, (maxDeficit-minDeficit)*0.1)
	minDeficit -= padding
	maxDeficit += padding
	drawAxes(canvas, left, right, top1, bottom1, colors["grid"])
	drawAxes(canvas, left, right, top2, bottom2, colors["grid"])
	xFor := func(index int) int {
		if len(chartDays) == 1 {
			return (left + right) / 2
		}
		return left + index*(right-left)/(len(chartDays)-1)
	}
	yEnergy := func(value float64) int { return bottom1 - int(value/maxEnergy*float64(bottom1-top1)) }
	yDeficit := func(value float64) int {
		return bottom2 - int((value-minDeficit)/(maxDeficit-minDeficit)*float64(bottom2-top2))
	}
	drawSeries(canvas, chartDays, xFor, func(day *DailyResult) float64 { return day.MeasuredKWh }, yEnergy, colors["observed"], true)
	drawSeries(canvas, chartDays, xFor, func(day *DailyResult) float64 { return day.RegressionKWh }, yEnergy, colors["expected"], true)
	drawDeficitSeries(canvas, chartDays, xFor, func(day *DailyResult) *float64 { return day.RegressionDeficit }, yDeficit, colors["expected"])
	drawVerticalText(canvas, 8, (top1+bottom1)/2, "ENERGIA DIARIA (KWH)", color.Black)
	drawVerticalText(canvas, 8, (top2+bottom2)/2, "DEFICIT DIARIO (%)", color.Black)
	drawYAxisLabels(canvas, left, top1, bottom1, 0, maxEnergy)
	drawYAxisLabels(canvas, left, top2, bottom2, minDeficit, maxDeficit)
	drawDateAxis(canvas, chartDays, xFor, left, right, bottom2, color.Black)
	drawTextCentered(canvas, (left+right)/2, 880, "DATA LOCAL", color.Black, left, right)

	file, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("create chart.png: %w", err)
	}
	if err := png.Encode(file, canvas); err != nil {
		file.Close()
		return fmt.Errorf("encode chart.png: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close chart.png: %w", err)
	}
	return nil
}
