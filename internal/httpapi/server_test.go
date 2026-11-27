package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"pv-digital-twin/internal/twin"
)

func TestMeasurementFlow(t *testing.T) {
	service := twin.NewService()
	handler := NewServer(service)

	assetBody := `{"id":"inverter-1","nominal_power_kw":100,"temperature_coefficient_per_c":-0.004,"anomaly_threshold_pct":15}`
	assetResponse := httptest.NewRecorder()
	handler.ServeHTTP(assetResponse, httptest.NewRequest(http.MethodPost, "/api/v1/assets", bytes.NewBufferString(assetBody)))
	if assetResponse.Code != http.StatusCreated {
		t.Fatalf("asset status = %d, want %d: %s", assetResponse.Code, http.StatusCreated, assetResponse.Body.String())
	}

	measurementBody := `{"asset_id":"inverter-1","timestamp":"2026-01-01T12:00:00Z","irradiance_w_m2":800,"module_temp_c":45,"observed_power_kw":55}`
	measurementResponse := httptest.NewRecorder()
	handler.ServeHTTP(measurementResponse, httptest.NewRequest(http.MethodPost, "/api/v1/measurements", bytes.NewBufferString(measurementBody)))
	if measurementResponse.Code != http.StatusCreated {
		t.Fatalf("measurement status = %d, want %d: %s", measurementResponse.Code, http.StatusCreated, measurementResponse.Body.String())
	}

	var result twin.Result
	if err := json.Unmarshal(measurementResponse.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	if !result.Anomaly || result.Status != "underperformance" {
		t.Fatalf("result anomaly/status = %v/%q, want true/underperformance", result.Anomaly, result.Status)
	}

	latestResponse := httptest.NewRecorder()
	handler.ServeHTTP(latestResponse, httptest.NewRequest(http.MethodGet, "/api/v1/assets/inverter-1/latest", nil))
	if latestResponse.Code != http.StatusOK {
		t.Fatalf("latest status = %d, want %d: %s", latestResponse.Code, http.StatusOK, latestResponse.Body.String())
	}
}
