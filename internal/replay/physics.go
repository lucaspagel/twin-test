package replay

import (
	"math"
	"strconv"
	"strings"
	"time"
)

type modelPoint struct {
	at           time.Time
	ghi          float64
	dhi          float64
	ambientTemp  float64
	observedKW   float64
	poa          float64
	cellTemp     float64
	physicalKW   float64
	regressionKW float64
	valid        bool
}

type regressionModel struct {
	Intercept  float64 `json:"intercept"`
	Irradiance float64 `json:"irradiance_coefficient"`
	TempTerm   float64 `json:"irradiance_temperature_coefficient"`
}

func makeModelPoint(record []string, indexes map[string]int, location *time.Location, config Config) modelPoint {
	var point modelPoint
	timestampIndex, ok := indexes["timestamp"]
	if !ok || timestampIndex >= len(record) {
		return point
	}
	timestamp, err := time.ParseInLocation("2006-01-02 15:04:05", strings.TrimSpace(record[timestampIndex]), location)
	if err != nil {
		return point
	}
	point.at = timestamp
	required := []string{"Global_Horizontal_Radiation", "Diffuse_Horizontal_Radiation", "Weather_Temperature_Celsius", "Active_Power"}
	values := make(map[string]float64, len(required))
	for _, name := range required {
		index, exists := indexes[name]
		if !exists || index >= len(record) || strings.TrimSpace(record[index]) == "" {
			return point
		}
		value, err := strconv.ParseFloat(strings.TrimSpace(record[index]), 64)
		if err != nil || !finite(value) {
			return point
		}
		values[name] = value
	}
	point.ghi = values["Global_Horizontal_Radiation"]
	point.dhi = values["Diffuse_Horizontal_Radiation"]
	point.ambientTemp = values["Weather_Temperature_Celsius"]
	point.observedKW = values["Active_Power"]
	if point.ghi < -3 || point.ghi > 2000 || point.dhi < -3 || point.dhi > 2000 ||
		point.ambientTemp < -50 || point.ambientTemp > 80 ||
		point.observedKW < -0.05 || point.observedKW > config.Asset.ACLimitKW*1.5 {
		return point
	}
	if point.ghi < 0 {
		point.ghi = 0
	}
	if point.dhi < 0 {
		point.dhi = 0
	}
	point.poa = transposedPOA(timestamp, point.ghi, point.dhi, config.Asset)
	point.cellTemp = point.ambientTemp + (config.Asset.NOCTC-20)/800*point.poa
	point.valid = finite(point.poa) && finite(point.cellTemp)
	return point
}

func predictPhysical(poa, cellTemp, scale float64, asset AssetConfig) float64 {
	temperatureFactor := 1 + asset.TemperatureCoeffPerC*(cellTemp-25)
	power := asset.NominalDCKW * (poa / 1000) * temperatureFactor * scale
	if power < 0 || !finite(power) {
		return 0
	}
	if power > asset.ACLimitKW {
		return asset.ACLimitKW
	}
	return power
}

func predictRegression(poa, ambientTemp float64, model regressionModel, asset AssetConfig) float64 {
	irradiance := poa / 1000
	power := model.Intercept + model.Irradiance*irradiance +
		model.TempTerm*irradiance*(ambientTemp-25)
	if !finite(power) || power < 0 {
		return 0
	}
	if power > asset.ACLimitKW {
		return asset.ACLimitKW
	}
	return power
}

func transposedPOA(at time.Time, ghi, dhi float64, asset AssetConfig) float64 {
	east, north, up := solarVector(at, asset.Latitude, asset.Longitude)
	zenithCos := math.Max(0, up)

	tilt := asset.TiltDegrees * math.Pi / 180
	azimuth := asset.AzimuthDegrees * math.Pi / 180
	normalEast := math.Sin(tilt) * math.Sin(azimuth)
	normalNorth := math.Sin(tilt) * math.Cos(azimuth)
	normalUp := math.Cos(tilt)
	cosIncidence := math.Max(0, east*normalEast+north*normalNorth+up*normalUp)

	directHorizontal := math.Max(0, ghi-dhi)
	direct := 0.0
	if zenithCos > 0.065 {
		direct = directHorizontal * cosIncidence / zenithCos
	}
	diffuse := math.Max(0, dhi) * (1 + math.Cos(tilt)) / 2
	ground := math.Max(0, ghi) * asset.Albedo * (1 - math.Cos(tilt)) / 2
	return math.Max(0, direct+diffuse+ground)
}

func solarVector(at time.Time, latitude, longitude float64) (east, north, up float64) {
	utc := at.UTC()
	day := float64(utc.YearDay())
	hour := float64(utc.Hour()) + float64(utc.Minute())/60 +
		float64(utc.Second())/3600 + float64(utc.Nanosecond())/3.6e12
	gamma := 2 * math.Pi / 365 * (day - 1 + (hour-12)/24)
	equationMinutes := 229.18 * (0.000075 + 0.001868*math.Cos(gamma) -
		0.032077*math.Sin(gamma) - 0.014615*math.Cos(2*gamma) -
		0.040849*math.Sin(2*gamma))
	declination := 0.006918 - 0.399912*math.Cos(gamma) +
		0.070257*math.Sin(gamma) - 0.006758*math.Cos(2*gamma) +
		0.000907*math.Sin(2*gamma) - 0.002697*math.Cos(3*gamma) +
		0.00148*math.Sin(3*gamma)
	solarMinutes := hour*60 + equationMinutes + 4*longitude
	hourAngle := (solarMinutes/4 - 180) * math.Pi / 180
	lat := latitude * math.Pi / 180

	east = -math.Cos(declination) * math.Sin(hourAngle)
	north = math.Sin(declination)*math.Cos(lat) -
		math.Cos(declination)*math.Cos(hourAngle)*math.Sin(lat)
	up = math.Sin(declination)*math.Sin(lat) +
		math.Cos(declination)*math.Cos(hourAngle)*math.Cos(lat)
	return east, north, up
}

func solarElevation(at time.Time, latitude, longitude float64) float64 {
	_, _, up := solarVector(at, latitude, longitude)
	return math.Asin(math.Max(-1, math.Min(1, up))) * 180 / math.Pi
}
