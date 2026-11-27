package replay

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"pv-digital-twin/internal/twin"
)

type Config struct {
	NominalPowerKW      float64
	AnomalyThresholdPct float64
}

type Summary struct {
	TotalRows           int     `json:"total_rows"`
	ProcessedRows       int     `json:"processed_rows"`
	MissingRows         int     `json:"missing_rows"`
	InvalidRows         int     `json:"invalid_rows"`
	MalformedCSVRows    int     `json:"malformed_csv_rows"`
	ClampedIrradiance   int     `json:"clamped_irradiance_rows"`
	ClampedPower        int     `json:"clamped_power_rows"`
	DaylightRows        int     `json:"daylight_rows"`
	PointCandidates     int     `json:"point_anomaly_candidates"`
	FirstTimestamp      string  `json:"first_timestamp,omitempty"`
	LastTimestamp       string  `json:"last_timestamp,omitempty"`
	MeanResidualKW      float64 `json:"mean_daylight_residual_kw"`
	MeanAbsoluteErrorKW float64 `json:"mae_daylight_kw"`
	RMSEKW              float64 `json:"rmse_daylight_kw"`
}

var requiredColumns = []string{
	"timestamp",
	"Radiation_Global_Tilted",
	"Active_Power",
}

func Replay(input io.Reader, output io.Writer, config Config) (Summary, error) {
	asset := twin.Asset{
		ID:                   "dka-m4",
		NominalPowerKW:       config.NominalPowerKW,
		TemperatureCoeffPerC: 0,
		AnomalyThresholdPct:  config.AnomalyThresholdPct,
	}
	if err := asset.Validate(); err != nil {
		return Summary{}, fmt.Errorf("invalid replay configuration: %w", err)
	}

	reader := csv.NewReader(input)
	reader.FieldsPerRecord = -1
	header, err := reader.Read()
	if err != nil {
		return Summary{}, fmt.Errorf("read CSV header: %w", err)
	}
	columns := make(map[string]int, len(header))
	for i, name := range header {
		columns[strings.TrimSpace(name)] = i
	}
	for _, name := range requiredColumns {
		if _, exists := columns[name]; !exists {
			return Summary{}, fmt.Errorf("required CSV column %q not found", name)
		}
	}

	writer := csv.NewWriter(output)
	if err := writer.Write([]string{
		"timestamp",
		"poa_irradiance_w_m2",
		"observed_power_kw",
		"expected_power_kw",
		"residual_kw",
		"residual_pct",
		"point_anomaly_candidate",
		"status",
		"model_version",
	}); err != nil {
		return Summary{}, fmt.Errorf("write output header: %w", err)
	}

	var summary Summary
	var residualSum, absoluteErrorSum, squaredErrorSum float64
	var previousTimestamp time.Time
	for rowNumber := 2; ; rowNumber++ {
		record, readErr := reader.Read()
		if errors.Is(readErr, io.EOF) {
			break
		}
		summary.TotalRows++
		if readErr != nil {
			if errors.Is(readErr, csv.ErrFieldCount) {
				summary.InvalidRows++
				summary.MalformedCSVRows++
				continue
			}
			var parseError *csv.ParseError
			if errors.As(readErr, &parseError) {
				summary.InvalidRows++
				summary.MalformedCSVRows++
				continue
			}
			return summary, fmt.Errorf("read CSV row %d: %w", rowNumber, readErr)
		}

		timestamp, irradiance, observedPower, rowStatus, err := parseRecord(record, columns)
		switch rowStatus {
		case rowMissing:
			summary.MissingRows++
			continue
		case rowInvalid:
			summary.InvalidRows++
			continue
		}
		if err != nil {
			return summary, fmt.Errorf("parse CSV row %d: %w", rowNumber, err)
		}

		if !previousTimestamp.IsZero() && !timestamp.After(previousTimestamp) {
			return summary, fmt.Errorf("timestamps must be strictly increasing: row %d has %s after %s", rowNumber, timestamp, previousTimestamp)
		}
		if previousTimestamp.IsZero() {
			summary.FirstTimestamp = timestamp.Format("2006-01-02 15:04:05")
		}
		previousTimestamp = timestamp
		summary.LastTimestamp = timestamp.Format("2006-01-02 15:04:05")

		if irradiance < 0 {
			irradiance = 0
			summary.ClampedIrradiance++
		}
		if observedPower < 0 {
			observedPower = 0
			summary.ClampedPower++
		}

		measurement := twin.Measurement{
			AssetID:         asset.ID,
			Timestamp:       timestamp,
			IrradianceWM2:   irradiance,
			ModuleTempC:     25,
			ObservedPowerKW: observedPower,
		}
		if err := measurement.Validate(); err != nil {
			summary.InvalidRows++
			continue
		}

		result := twin.Evaluate(asset, measurement)
		if irradiance > 50 {
			summary.DaylightRows++
			residualSum += result.ResidualKW
			absoluteErrorSum += math.Abs(result.ResidualKW)
			squaredErrorSum += result.ResidualKW * result.ResidualKW
			if result.Anomaly {
				summary.PointCandidates++
			}
		}

		row := []string{
			timestamp.Format("2006-01-02 15:04:05"),
			formatFloat(irradiance),
			formatFloat(observedPower),
			formatFloat(result.ExpectedPowerKW),
			formatFloat(result.ResidualKW),
			formatFloat(result.ResidualPct),
			strconv.FormatBool(result.Anomaly),
			result.Status,
			result.ModelVersion,
		}
		if err := writer.Write(row); err != nil {
			return summary, fmt.Errorf("write output for CSV row %d: %w", rowNumber, err)
		}
		summary.ProcessedRows++
	}

	writer.Flush()
	if err := writer.Error(); err != nil {
		return summary, fmt.Errorf("flush replay output: %w", err)
	}
	if summary.ProcessedRows == 0 {
		return summary, errors.New("CSV contains no valid measurements")
	}
	if summary.DaylightRows > 0 {
		summary.MeanResidualKW = residualSum / float64(summary.DaylightRows)
		summary.MeanAbsoluteErrorKW = absoluteErrorSum / float64(summary.DaylightRows)
		summary.RMSEKW = math.Sqrt(squaredErrorSum / float64(summary.DaylightRows))
	}
	return summary, nil
}

type parsedRowStatus int

const (
	rowValid parsedRowStatus = iota
	rowMissing
	rowInvalid
)

func parseRecord(record []string, columns map[string]int) (time.Time, float64, float64, parsedRowStatus, error) {
	values := make([]string, len(requiredColumns))
	for i, name := range requiredColumns {
		index := columns[name]
		if index >= len(record) || strings.TrimSpace(record[index]) == "" {
			return time.Time{}, 0, 0, rowMissing, nil
		}
		values[i] = strings.TrimSpace(record[index])
	}

	timestamp, err := time.ParseInLocation("2006-01-02 15:04:05", values[0], time.UTC)
	if err != nil {
		return time.Time{}, 0, 0, rowInvalid, nil
	}
	irradiance, err := strconv.ParseFloat(values[1], 64)
	if err != nil || math.IsNaN(irradiance) || math.IsInf(irradiance, 0) {
		return time.Time{}, 0, 0, rowInvalid, nil
	}
	observedPower, err := strconv.ParseFloat(values[2], 64)
	if err != nil || math.IsNaN(observedPower) || math.IsInf(observedPower, 0) {
		return time.Time{}, 0, 0, rowInvalid, nil
	}
	if irradiance < -3 || irradiance > 2000 || observedPower < -0.05 {
		return time.Time{}, 0, 0, rowInvalid, nil
	}
	return timestamp, irradiance, observedPower, rowValid, nil
}

func formatFloat(value float64) string {
	if math.Abs(value) < 0.0000005 {
		value = 0
	}
	return strconv.FormatFloat(value, 'f', 6, 64)
}
