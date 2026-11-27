package twin

import (
	"math"
	"testing"
	"time"
)

func TestEvaluateComputesExpectedPowerAndUnderperformance(t *testing.T) {
	asset := Asset{
		ID:                   "inverter-1",
		NominalPowerKW:       100,
		TemperatureCoeffPerC: -0.004,
		AnomalyThresholdPct:  15,
	}
	measurement := Measurement{
		AssetID:         asset.ID,
		Timestamp:       time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC),
		IrradianceWM2:   800,
		ModuleTempC:     45,
		ObservedPowerKW: 55,
	}

	result := Evaluate(asset, measurement)
	if math.Abs(result.ExpectedPowerKW-73.6) > 1e-9 {
		t.Fatalf("expected power = %v, want 73.6", result.ExpectedPowerKW)
	}
	if !result.Anomaly || result.Status != "underperformance" {
		t.Fatalf("result anomaly/status = %v/%q, want true/underperformance", result.Anomaly, result.Status)
	}
}

func TestEvaluateDoesNotFlagResidualWithinThreshold(t *testing.T) {
	asset := Asset{ID: "inverter-1", NominalPowerKW: 100, TemperatureCoeffPerC: -0.004, AnomalyThresholdPct: 15}
	measurement := Measurement{
		AssetID:         asset.ID,
		Timestamp:       time.Now(),
		IrradianceWM2:   1000,
		ModuleTempC:     25,
		ObservedPowerKW: 90,
	}

	result := Evaluate(asset, measurement)
	if result.Anomaly || result.Status != "normal" {
		t.Fatalf("result anomaly/status = %v/%q, want false/normal", result.Anomaly, result.Status)
	}
}

func TestMeasurementRejectsNonFiniteValues(t *testing.T) {
	measurement := Measurement{
		AssetID:         "inverter-1",
		Timestamp:       time.Now(),
		IrradianceWM2:   math.NaN(),
		ModuleTempC:     25,
		ObservedPowerKW: 10,
	}
	if err := measurement.Validate(); err == nil {
		t.Fatal("expected non-finite irradiance to be rejected")
	}
}
