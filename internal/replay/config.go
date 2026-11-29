package replay

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strings"
	"time"
	_ "time/tzdata"
)

type Config struct {
	Asset              AssetConfig        `json:"asset"`
	Periods            Periods            `json:"periods"`
	ComparisonPeriods  []ComparisonPeriod `json:"comparison_periods,omitempty"`
	Analysis           AnalysisConfig     `json:"analysis"`
	RepairAt           string             `json:"repair_at_local,omitempty"`
	KnownEvents        []KnownEvent       `json:"known_events,omitempty"`
	Assumptions        []string           `json:"assumptions,omitempty"`
}

type AssetConfig struct {
	ID                   string  `json:"id"`
	Name                 string  `json:"name"`
	NominalDCKW          float64 `json:"nominal_dc_kw"`
	ACLimitKW            float64 `json:"ac_limit_kw"`
	Latitude             float64 `json:"latitude"`
	Longitude            float64 `json:"longitude"`
	TiltDegrees          float64 `json:"tilt_degrees"`
	AzimuthDegrees       float64 `json:"azimuth_degrees"`
	TemperatureCoeffPerC float64 `json:"temperature_coefficient_per_c"`
	NOCTC                float64 `json:"noct_c"`
	Albedo               float64 `json:"albedo"`
	Timezone             string  `json:"timezone"`
	IrradianceSource     string  `json:"irradiance_source"`
	MetadataSource       string  `json:"metadata_source"`
}

type Period struct {
	Start string `json:"start"`
	End   string `json:"end_exclusive"`
}

type Periods struct {
	Calibration Period `json:"calibration"`
	Validation  Period `json:"validation"`
	Test        Period `json:"test"`
}

type ComparisonPeriod struct {
	Name   string `json:"name"`
	Period `json:"period"`
}

type AnalysisConfig struct {
	DaylightThresholdWM2    float64 `json:"daylight_threshold_w_m2"`
	MinDailyCoveragePercent float64 `json:"minimum_daily_coverage_percent"`
	PersistenceDays         int     `json:"persistence_days"`
	TargetAlertsPer30Days   float64 `json:"target_validation_alerts_per_30_days"`
}

type KnownEvent struct {
	Kind                 string `json:"kind"`
	Start                string `json:"start_local"`
	End                  string `json:"end_local"`
	Description          string `json:"description"`
	Source               string `json:"source"`
	ExcludeFromDetection bool   `json:"exclude_from_detection,omitempty"`
}

func LoadConfig(path string) (Config, error) {
	file, err := os.Open(path)
	if err != nil {
		return Config{}, fmt.Errorf("open config: %w", err)
	}
	defer file.Close()

	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	var config Config
	if err := decoder.Decode(&config); err != nil {
		return Config{}, fmt.Errorf("decode config: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		if err == nil {
			return Config{}, errors.New("config must contain one JSON object")
		}
		return Config{}, fmt.Errorf("read trailing config content: %w", err)
	}
	return config, nil
}

func (c Config) Validate() (*time.Location, error) {
	a := c.Asset
	if strings.TrimSpace(a.ID) == "" || strings.TrimSpace(a.Name) == "" {
		return nil, errors.New("asset id and name are required")
	}
	if !finite(a.NominalDCKW) || a.NominalDCKW <= 0 || !finite(a.ACLimitKW) || a.ACLimitKW <= 0 {
		return nil, errors.New("nominal_dc_kw and ac_limit_kw must be finite and greater than zero")
	}
	if !finite(a.Latitude) || a.Latitude < -90 || a.Latitude > 90 || !finite(a.Longitude) || a.Longitude < -180 || a.Longitude > 180 {
		return nil, errors.New("latitude/longitude are outside valid ranges")
	}
	if !finite(a.TiltDegrees) || a.TiltDegrees < 0 || a.TiltDegrees > 90 || !finite(a.AzimuthDegrees) || a.AzimuthDegrees < -180 || a.AzimuthDegrees > 360 {
		return nil, errors.New("tilt/azimuth are outside valid ranges")
	}
	if !finite(a.TemperatureCoeffPerC) || a.TemperatureCoeffPerC < -0.02 || a.TemperatureCoeffPerC > 0.02 || !finite(a.NOCTC) || a.NOCTC < 20 || a.NOCTC > 80 {
		return nil, errors.New("temperature coefficient or NOCT is outside valid ranges")
	}
	if !finite(a.Albedo) || a.Albedo < 0 || a.Albedo > 1 {
		return nil, errors.New("albedo must be between zero and one")
	}
	if a.IrradianceSource != "ghi_dhi_transposition_isotropic" {
		return nil, errors.New("irradiance_source must be ghi_dhi_transposition_isotropic")
	}
	if strings.TrimSpace(a.Timezone) == "" {
		return nil, errors.New("timezone must be explicitly provided")
	}
	location, err := time.LoadLocation(a.Timezone)
	if err != nil {
		return nil, fmt.Errorf("invalid timezone %q: %w", a.Timezone, err)
	}
	for name, period := range map[string]Period{
		"calibration": c.Periods.Calibration,
		"validation":  c.Periods.Validation,
		"test":        c.Periods.Test,
	} {
		start, err := parseDate(period.Start, location)
		if err != nil {
			return nil, fmt.Errorf("%s start: %w", name, err)
		}
		end, err := parseDate(period.End, location)
		if err != nil {
			return nil, fmt.Errorf("%s end: %w", name, err)
		}
		if !start.Before(end) {
			return nil, fmt.Errorf("%s period must have start before exclusive end", name)
		}
	}
	if !periodBefore(c.Periods.Calibration, c.Periods.Validation) || !periodBefore(c.Periods.Validation, c.Periods.Test) {
		return nil, errors.New("calibration, validation, and test periods must be ordered and non-overlapping")
	}
	testStart, _ := parseDate(c.Periods.Test.Start, location)
	testEnd, _ := parseDate(c.Periods.Test.End, location)
	comparisonNames := make(map[string]struct{}, len(c.ComparisonPeriods))
	for i, comparison := range c.ComparisonPeriods {
		name := strings.TrimSpace(comparison.Name)
		if name == "" {
			return nil, fmt.Errorf("comparison_periods[%d] requires a name", i)
		}
		if _, exists := comparisonNames[name]; exists {
			return nil, fmt.Errorf("comparison_periods contains duplicate name %q", name)
		}
		comparisonNames[name] = struct{}{}
		start, err := parseDate(comparison.Period.Start, location)
		if err != nil {
			return nil, fmt.Errorf("comparison_periods[%d] start: %w", i, err)
		}
		end, err := parseDate(comparison.Period.End, location)
		if err != nil {
			return nil, fmt.Errorf("comparison_periods[%d] end: %w", i, err)
		}
		if !start.Before(end) || start.Before(testStart) || end.After(testEnd) {
			return nil, fmt.Errorf("comparison_periods[%d] must be ordered and contained in the test period", i)
		}
	}
	if c.Analysis.PersistenceDays < 1 || c.Analysis.PersistenceDays > 30 {
		return nil, errors.New("persistence_days must be between 1 and 30")
	}
	if !finite(c.Analysis.DaylightThresholdWM2) || c.Analysis.DaylightThresholdWM2 < 0 ||
		!finite(c.Analysis.MinDailyCoveragePercent) || c.Analysis.MinDailyCoveragePercent <= 0 || c.Analysis.MinDailyCoveragePercent > 100 ||
		!finite(c.Analysis.TargetAlertsPer30Days) || c.Analysis.TargetAlertsPer30Days < 0 {
		return nil, errors.New("invalid daylight, coverage, or validation alert-rate setting")
	}
	if strings.TrimSpace(c.RepairAt) != "" {
		if _, err := time.ParseInLocation("2006-01-02 15:04:05", c.RepairAt, location); err != nil {
			return nil, fmt.Errorf("repair_at_local must use YYYY-MM-DD HH:MM:SS: %w", err)
		}
	}
	for i, event := range c.KnownEvents {
		if strings.TrimSpace(event.Kind) == "" || strings.TrimSpace(event.Description) == "" {
			return nil, fmt.Errorf("known_events[%d] requires kind and description", i)
		}
		start, err := time.ParseInLocation("2006-01-02 15:04:05", event.Start, location)
		if err != nil {
			return nil, fmt.Errorf("known_events[%d] has invalid start_local: %w", i, err)
		}
		end, err := time.ParseInLocation("2006-01-02 15:04:05", event.End, location)
		if err != nil || end.Before(start) {
			return nil, fmt.Errorf("known_events[%d] has invalid end_local", i)
		}
	}
	return location, nil
}

func parseDate(value string, location *time.Location) (time.Time, error) {
	date, err := time.ParseInLocation("2006-01-02", value, location)
	if err != nil {
		return time.Time{}, fmt.Errorf("expected YYYY-MM-DD: %w", err)
	}
	return date, nil
}

func periodBefore(first, second Period) bool {
	return first.End <= second.Start
}

func (p Period) contains(value time.Time, location *time.Location) bool {
	start, _ := parseDate(p.Start, location)
	end, _ := parseDate(p.End, location)
	value = value.In(location)
	return !value.Before(start) && value.Before(end)
}

func finite(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0)
}
