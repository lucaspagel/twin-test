package twin

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

const modelVersion = "pv-linear-temperature-v1"

var ErrInvalidInput = errors.New("invalid input")

type Asset struct {
	ID                   string  `json:"id"`
	NominalPowerKW       float64 `json:"nominal_power_kw"`
	TemperatureCoeffPerC float64 `json:"temperature_coefficient_per_c"`
	AnomalyThresholdPct  float64 `json:"anomaly_threshold_pct"`
}

type Measurement struct {
	AssetID         string    `json:"asset_id"`
	Timestamp       time.Time `json:"timestamp"`
	IrradianceWM2   float64   `json:"irradiance_w_m2"`
	ModuleTempC     float64   `json:"module_temp_c"`
	ObservedPowerKW float64   `json:"observed_power_kw"`
}

type Result struct {
	Measurement
	ExpectedPowerKW float64 `json:"expected_power_kw"`
	ResidualKW      float64 `json:"residual_kw"`
	ResidualPct     float64 `json:"residual_pct"`
	Anomaly         bool    `json:"anomaly"`
	Status          string  `json:"status"`
	ModelVersion    string  `json:"model_version"`
}

func (a Asset) Validate() error {
	if strings.TrimSpace(a.ID) == "" {
		return fmt.Errorf("%w: asset id is required", ErrInvalidInput)
	}
	if !finite(a.NominalPowerKW) || a.NominalPowerKW <= 0 {
		return fmt.Errorf("%w: nominal_power_kw must be finite and greater than zero", ErrInvalidInput)
	}
	if !finite(a.TemperatureCoeffPerC) || a.TemperatureCoeffPerC < -0.02 || a.TemperatureCoeffPerC > 0.02 {
		return fmt.Errorf("%w: temperature_coefficient_per_c must be between -0.02 and 0.02", ErrInvalidInput)
	}
	if !finite(a.AnomalyThresholdPct) || a.AnomalyThresholdPct <= 0 || a.AnomalyThresholdPct > 100 {
		return fmt.Errorf("%w: anomaly_threshold_pct must be greater than zero and at most 100", ErrInvalidInput)
	}
	return nil
}

func (m Measurement) Validate() error {
	if strings.TrimSpace(m.AssetID) == "" {
		return fmt.Errorf("%w: asset_id is required", ErrInvalidInput)
	}
	if m.Timestamp.IsZero() {
		return fmt.Errorf("%w: timestamp is required", ErrInvalidInput)
	}
	if !finite(m.IrradianceWM2) || m.IrradianceWM2 < 0 || m.IrradianceWM2 > 2000 {
		return fmt.Errorf("%w: irradiance_w_m2 must be between 0 and 2000", ErrInvalidInput)
	}
	if !finite(m.ModuleTempC) || m.ModuleTempC < -50 || m.ModuleTempC > 100 {
		return fmt.Errorf("%w: module_temp_c must be between -50 and 100", ErrInvalidInput)
	}
	if !finite(m.ObservedPowerKW) || m.ObservedPowerKW < 0 {
		return fmt.Errorf("%w: observed_power_kw must be finite and non-negative", ErrInvalidInput)
	}
	return nil
}

func Evaluate(asset Asset, measurement Measurement) Result {
	expected := asset.NominalPowerKW *
		(measurement.IrradianceWM2 / 1000) *
		(1 + asset.TemperatureCoeffPerC*(measurement.ModuleTempC-25))
	if expected < 0 {
		expected = 0
	}

	residual := measurement.ObservedPowerKW - expected
	residualPct := 0.0
	if expected > 0 {
		residualPct = residual / expected * 100
	}

	status := "normal"
	anomaly := false
	if expected > 0 && math.Abs(residualPct) > asset.AnomalyThresholdPct {
		anomaly = true
		if residual < 0 {
			status = "underperformance"
		} else {
			status = "overperformance"
		}
	}

	return Result{
		Measurement:     measurement,
		ExpectedPowerKW: expected,
		ResidualKW:      residual,
		ResidualPct:     residualPct,
		Anomaly:         anomaly,
		Status:          status,
		ModelVersion:    modelVersion,
	}
}

func finite(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0)
}
