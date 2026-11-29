package replay

import (
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

type FileIdentity struct {
	Path      string `json:"path"`
	Name      string `json:"name"`
	SizeBytes int64  `json:"size_bytes"`
	SHA256    string `json:"sha256"`
}

type ColumnCoverage struct {
	Present int `json:"present"`
	Empty   int `json:"empty"`
	Zero    int `json:"numeric_zero"`
	Invalid int `json:"non_numeric"`
}

type Gap struct {
	Previous string `json:"previous_timestamp"`
	Next     string `json:"next_timestamp"`
	Minutes  int64  `json:"minutes"`
}

type Profile struct {
	File                FileIdentity                         `json:"file"`
	AssetID             string                               `json:"asset_id,omitempty"`
	Rows                int                                  `json:"rows"`
	MalformedRows       int                                  `json:"malformed_rows"`
	InvalidTimestamps   int                                  `json:"invalid_timestamps"`
	FirstTimestamp      string                               `json:"first_timestamp,omitempty"`
	LastTimestamp       string                               `json:"last_timestamp,omitempty"`
	PredominantCadenceM int64                                `json:"predominant_cadence_minutes"`
	CadenceCounts       map[string]int                       `json:"cadence_counts"`
	DuplicateTimestamps int                                  `json:"duplicate_timestamps"`
	OutOfOrderRows      int                                  `json:"out_of_order_rows"`
	GapCount            int                                  `json:"gaps_over_predominant_cadence"`
	LongestGaps         []Gap                                `json:"longest_gaps"`
	Columns             []string                             `json:"columns"`
	Monthly             map[string]map[string]ColumnCoverage `json:"monthly_coverage"`
}

type profileCounter struct {
	present int
	empty   int
	zero    int
	invalid int
}

type observedGap struct {
	previous time.Time
	next     time.Time
	minutes  int64
}

func CreateProfile(path, assetID string) (Profile, error) {
	file, err := os.Open(path)
	if err != nil {
		return Profile{}, fmt.Errorf("open CSV for profile: %w", err)
	}
	defer file.Close()

	stat, err := file.Stat()
	if err != nil {
		return Profile{}, fmt.Errorf("stat CSV: %w", err)
	}
	hash := sha256.New()
	reader := csv.NewReader(io.TeeReader(file, hash))
	reader.FieldsPerRecord = -1

	header, err := reader.Read()
	if err != nil {
		return Profile{}, fmt.Errorf("read CSV header: %w", err)
	}
	indexes := make(map[string]int, len(header))
	columns := make([]string, len(header))
	for i, name := range header {
		name = strings.TrimSpace(name)
		columns[i] = name
		indexes[name] = i
	}
	if _, ok := indexes["timestamp"]; !ok {
		return Profile{}, errors.New("CSV column timestamp is required")
	}

	profile := Profile{
		File: FileIdentity{
			Path:      path,
			Name:      filepath.Base(path),
			SizeBytes: stat.Size(),
		},
		AssetID:       assetID,
		CadenceCounts: make(map[string]int),
		Monthly:       make(map[string]map[string]ColumnCoverage),
		Columns:       columns,
	}
	counters := make(map[string]map[string]*profileCounter)
	var cadenceCounts = make(map[int64]int)
	var gaps []observedGap
	var previous time.Time

	for {
		record, readErr := reader.Read()
		if errors.Is(readErr, io.EOF) {
			break
		}
		profile.Rows++
		if readErr != nil {
			profile.MalformedRows++
			continue
		}
		if len(record) != len(header) {
			profile.MalformedRows++
		}
		timestampIndex := indexes["timestamp"]
		if timestampIndex >= len(record) {
			profile.InvalidTimestamps++
			continue
		}
		rawTimestamp := strings.TrimSpace(record[timestampIndex])
		timestamp, parseErr := time.ParseInLocation("2006-01-02 15:04:05", rawTimestamp, time.UTC)
		if parseErr != nil {
			profile.InvalidTimestamps++
			continue
		}
		if profile.FirstTimestamp == "" {
			profile.FirstTimestamp = rawTimestamp
		}
		profile.LastTimestamp = rawTimestamp
		month := timestamp.Format("2006-01")
		if counters[month] == nil {
			counters[month] = make(map[string]*profileCounter, len(header))
		}
		for i, name := range columns {
			counter := counters[month][name]
			if counter == nil {
				counter = &profileCounter{}
				counters[month][name] = counter
			}
			if i >= len(record) || strings.TrimSpace(record[i]) == "" {
				counter.empty++
				continue
			}
			counter.present++
			value, parseErr := strconv.ParseFloat(strings.TrimSpace(record[i]), 64)
			if parseErr != nil {
				if name != "timestamp" {
					counter.invalid++
				}
				continue
			}
			if value == 0 {
				counter.zero++
			}
		}

		if !previous.IsZero() {
			delta := timestamp.Sub(previous)
			switch {
			case delta == 0:
				profile.DuplicateTimestamps++
			case delta < 0:
				profile.OutOfOrderRows++
			default:
				minutes := int64(delta / time.Minute)
				if minutes > 0 {
					cadenceCounts[minutes]++
				}
				if delta%time.Minute == 0 {
					gaps = append(gaps, observedGap{previous: previous, next: timestamp, minutes: minutes})
				}
			}
		}
		previous = timestamp
	}

	profile.File.SHA256 = hex.EncodeToString(hash.Sum(nil))
	var dominant int64
	for cadence, count := range cadenceCounts {
		profile.CadenceCounts[strconv.FormatInt(cadence, 10)] = count
		if count > cadenceCounts[dominant] || (count == cadenceCounts[dominant] && (dominant == 0 || cadence < dominant)) {
			dominant = cadence
		}
	}
	profile.PredominantCadenceM = dominant

	for _, gap := range gaps {
		if gap.minutes > dominant {
			profile.GapCount++
			profile.LongestGaps = append(profile.LongestGaps, Gap{
				Previous: gap.previous.Format("2006-01-02 15:04:05"),
				Next:     gap.next.Format("2006-01-02 15:04:05"),
				Minutes:  gap.minutes,
			})
		}
	}
	sort.Slice(profile.LongestGaps, func(i, j int) bool {
		return profile.LongestGaps[i].Minutes > profile.LongestGaps[j].Minutes
	})
	if len(profile.LongestGaps) > 20 {
		profile.LongestGaps = profile.LongestGaps[:20]
	}
	for month, monthCounters := range counters {
		profile.Monthly[month] = make(map[string]ColumnCoverage, len(header))
		for name, counter := range monthCounters {
			profile.Monthly[month][name] = ColumnCoverage{
				Present: counter.present,
				Empty:   counter.empty,
				Zero:    counter.zero,
				Invalid: counter.invalid,
			}
		}
	}
	return profile, nil
}

func WriteJSON(path string, value any) error {
	file, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}
	encoder := json.NewEncoder(file)
	encoder.SetIndent("", "  ")
	encodeErr := encoder.Encode(value)
	closeErr := file.Close()
	if encodeErr != nil {
		return fmt.Errorf("write %s: %w", path, encodeErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close %s: %w", path, closeErr)
	}
	return nil
}
