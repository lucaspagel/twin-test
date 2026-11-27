package replay

import (
	"bytes"
	"strings"
	"testing"
)

const testCSV = `timestamp,Radiation_Global_Tilted,Active_Power,Weather_Temperature_Celsius
2024-10-02 08:00:00,800,4.8,20
2024-10-02 08:05:00,900,5.4,21
2024-10-02 08:10:00,0,-0.01,19
2024-10-02 08:15:00,,0,18
2024-10-02 08:20:00,not-a-number,2,18
`

func TestReplayWritesResidualsAndReportsDataQuality(t *testing.T) {
	var output bytes.Buffer
	summary, err := Replay(strings.NewReader(testCSV), &output, Config{
		NominalPowerKW:      6,
		AnomalyThresholdPct: 15,
	})
	if err != nil {
		t.Fatalf("Replay returned an error: %v", err)
	}
	if summary.TotalRows != 5 || summary.ProcessedRows != 3 || summary.MissingRows != 1 || summary.InvalidRows != 1 {
		t.Fatalf("unexpected row counts: %+v", summary)
	}
	if summary.ClampedPower != 1 || summary.DaylightRows != 2 {
		t.Fatalf("unexpected cleaning/daylight counts: %+v", summary)
	}
	if !strings.Contains(output.String(), "2024-10-02 08:00:00,800.000000,4.800000,4.800000,0.000000") {
		t.Fatalf("output does not contain expected residual row:\n%s", output.String())
	}
}

func TestReplayRejectsUnorderedTimestamps(t *testing.T) {
	input := `timestamp,Radiation_Global_Tilted,Active_Power
2024-10-02 08:05:00,800,4.8
2024-10-02 08:00:00,800,4.8
`
	_, err := Replay(strings.NewReader(input), &bytes.Buffer{}, Config{
		NominalPowerKW:      6,
		AnomalyThresholdPct: 15,
	})
	if err == nil || !strings.Contains(err.Error(), "strictly increasing") {
		t.Fatalf("expected unordered timestamps to fail, got %v", err)
	}
}

func TestReplayRequiresRequiredColumns(t *testing.T) {
	_, err := Replay(strings.NewReader("timestamp,Active_Power\n"), &bytes.Buffer{}, Config{
		NominalPowerKW:      6,
		AnomalyThresholdPct: 15,
	})
	if err == nil || !strings.Contains(err.Error(), "Radiation_Global_Tilted") {
		t.Fatalf("expected missing required column error, got %v", err)
	}
}

func TestReplaySkipsMalformedCSVRowAndContinues(t *testing.T) {
	input := `timestamp,Radiation_Global_Tilted,Active_Power
2024-10-02 08:00:00,800,4.8
2024-10-02 08:05:00,8"00,4.8
2024-10-02 08:10:00,900,5.4
`
	var output bytes.Buffer
	summary, err := Replay(strings.NewReader(input), &output, Config{
		NominalPowerKW:      6,
		AnomalyThresholdPct: 15,
	})
	if err != nil {
		t.Fatalf("Replay returned an error: %v", err)
	}
	if summary.MalformedCSVRows != 1 || summary.ProcessedRows != 2 {
		t.Fatalf("unexpected malformed/processed row counts: %+v", summary)
	}
	if !strings.Contains(output.String(), "2024-10-02 08:10:00") {
		t.Fatalf("replay did not resume after malformed row:\n%s", output.String())
	}
}
