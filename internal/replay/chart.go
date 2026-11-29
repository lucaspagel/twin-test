package replay

import (
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"os"
	"time"
)

func writeChart(path string, days []*DailyResult, config Config, thresholds map[string]float64, location *time.Location) error {
	const width, height = 1400, 900
	canvas := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.Draw(canvas, canvas.Bounds(), &image.Uniform{C: color.White}, image.Point{}, draw.Src)
	colors := map[string]color.RGBA{
		"observed":   {R: 30, G: 90, B: 190, A: 255},
		"physical":   {R: 210, G: 55, B: 45, A: 255},
		"regression": {R: 20, G: 145, B: 85, A: 255},
		"alert":      {R: 150, G: 0, B: 170, A: 255},
		"repair":     {R: 30, G: 30, B: 30, A: 255},
		"grid":       {R: 220, G: 220, B: 220, A: 255},
	}

	var testDays []*DailyResult
	maxEnergy := 0.0
	minDeficit, maxDeficit := math.Inf(1), math.Inf(-1)
	for _, day := range days {
		if day.Phase != "test" {
			continue
		}
		testDays = append(testDays, day)
		maxEnergy = math.Max(maxEnergy, math.Max(day.MeasuredKWh, math.Max(day.PhysicalKWh, day.RegressionKWh)))
		for _, deficit := range []*float64{day.PhysicalDeficit, day.RegressionDeficit} {
			if deficit != nil {
				minDeficit = math.Min(minDeficit, *deficit)
				maxDeficit = math.Max(maxDeficit, *deficit)
			}
		}
	}
	if len(testDays) == 0 {
		return fmt.Errorf("no test-period days available for chart")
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

	const left, right = 90, 1360
	const top1, bottom1 = 70, 420
	const top2, bottom2 = 510, 850
	drawAxes(canvas, left, right, top1, bottom1, colors["grid"])
	drawAxes(canvas, left, right, top2, bottom2, colors["grid"])

	xFor := func(index int) int {
		if len(testDays) == 1 {
			return (left + right) / 2
		}
		return left + index*(right-left)/(len(testDays)-1)
	}
	yEnergy := func(value float64) int {
		return bottom1 - int(value/maxEnergy*float64(bottom1-top1))
	}
	yDeficit := func(value float64) int {
		return bottom2 - int((value-minDeficit)/(maxDeficit-minDeficit)*float64(bottom2-top2))
	}

	if config.RepairAt != "" {
		repairAt, err := time.ParseInLocation("2006-01-02 15:04:05", config.RepairAt, location)
		if err != nil {
			return fmt.Errorf("parse configured repair time for chart: %w", err)
		}
		repairX := -1
		for i, day := range testDays {
			dayStart, _ := time.ParseInLocation("2006-01-02", day.Date, repairAt.Location())
			if dayStart.Format("2006-01-02") >= repairAt.Format("2006-01-02") {
				repairX = xFor(i)
				break
			}
		}
		if repairX >= 0 {
			drawDashedVertical(canvas, repairX, top1, bottom2, colors["repair"])
		}
	}

	drawSeries(canvas, testDays, xFor, func(day *DailyResult) float64 { return day.MeasuredKWh }, yEnergy, colors["observed"], true)
	drawSeries(canvas, testDays, xFor, func(day *DailyResult) float64 { return day.PhysicalKWh }, yEnergy, colors["physical"], true)
	drawSeries(canvas, testDays, xFor, func(day *DailyResult) float64 { return day.RegressionKWh }, yEnergy, colors["regression"], true)
	drawDeficitSeries(canvas, testDays, xFor, func(day *DailyResult) *float64 { return day.PhysicalDeficit }, yDeficit, colors["physical"])
	drawDeficitSeries(canvas, testDays, xFor, func(day *DailyResult) *float64 { return day.RegressionDeficit }, yDeficit, colors["regression"])
	drawHorizontal(canvas, left, right, yDeficit(thresholds["physical"]), colors["physical"])
	drawHorizontal(canvas, left, right, yDeficit(thresholds["regression"]), colors["regression"])
	for i, day := range testDays {
		if day.PhysicalAlert || day.RegressionAlert {
			x := xFor(i)
			drawRect(canvas, x-3, bottom2-5, x+3, bottom2+1, colors["alert"])
		}
	}
	drawVerticalText(canvas, 8, (top1+bottom1)/2, "ENERGIA DIARIA (KWH)", color.Black)
	drawVerticalText(canvas, 8, (top2+bottom2)/2, "DEFICIT DIARIO (%)", color.Black)
	drawYAxisLabels(canvas, left, top1, bottom1, 0, maxEnergy)
	drawYAxisLabels(canvas, left, top2, bottom2, minDeficit, maxDeficit)
	drawDateAxis(canvas, testDays, xFor, left, right, bottom2, color.Black)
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

func drawAxes(canvas *image.RGBA, left, right, top, bottom int, grid color.Color) {
	for i := 0; i <= 5; i++ {
		y := top + i*(bottom-top)/5
		drawHorizontal(canvas, left, right, y, grid)
	}
	drawLine(canvas, left, top, left, bottom, color.Black)
	drawLine(canvas, left, bottom, right, bottom, color.Black)
}

func drawYAxisLabels(canvas *image.RGBA, left, top, bottom int, minValue, maxValue float64) {
	for i := 0; i <= 5; i++ {
		y := top + i*(bottom-top)/5
		value := maxValue - float64(i)*(maxValue-minValue)/5
		label := fmt.Sprintf("%.0f", value)
		drawText(canvas, left-8-textWidth(label), y-3, label, color.Black)
		drawLine(canvas, left-3, y, left, y, color.Black)
	}
}

func drawDateAxis(canvas *image.RGBA, days []*DailyResult, xFor func(int) int, left, right, bottom int, c color.Color) {
	if len(days) == 0 {
		return
	}
	ticks := []int{0}
	for i, day := range days {
		date, err := time.Parse("2006-01-02", day.Date)
		if err == nil && date.Month() == time.January && date.Day() == 1 && i != 0 {
			ticks = append(ticks, i)
		}
	}
	if len(days) > 1 {
		ticks = append(ticks, len(days)-1)
	}
	lastTick := -1
	for _, index := range ticks {
		if index == lastTick {
			continue
		}
		lastTick = index
		x := xFor(index)
		drawLine(canvas, x, bottom, x, bottom+4, c)
		label := days[index].Date[:7]
		drawTextCentered(canvas, x, bottom+8, label, c, left, right)
	}
}

func drawTextCentered(canvas *image.RGBA, centerX, y int, text string, c color.Color, left, right int) {
	x := centerX - textWidth(text)/2
	if x < left {
		x = left
	}
	if x+textWidth(text) > right {
		x = right - textWidth(text)
	}
	drawText(canvas, x, y, text, c)
}

func drawText(canvas *image.RGBA, x, y int, text string, c color.Color) {
	for i, character := range text {
		glyph, ok := chartGlyphs[character]
		if !ok {
			continue
		}
		for row, bits := range glyph {
			for column := 0; column < 5; column++ {
				if bits&(1<<uint(4-column)) != 0 {
					canvas.Set(x+i*6+column, y+row, c)
				}
			}
		}
	}
}

func drawVerticalText(canvas *image.RGBA, x, centerY int, text string, c color.Color) {
	height := len(text) * 6
	y := centerY - height/2
	for i, character := range text {
		glyph, ok := chartGlyphs[character]
		if !ok {
			continue
		}
		for row, bits := range glyph {
			for column := 0; column < 5; column++ {
				if bits&(1<<uint(4-column)) != 0 {
					canvas.Set(x+row, y+(len(text)-1-i)*6+(4-column), c)
				}
			}
		}
	}
}

func textWidth(text string) int {
	if len(text) == 0 {
		return 0
	}
	return len(text)*6 - 1
}

func drawSeries(canvas *image.RGBA, days []*DailyResult, xFor func(int) int, value func(*DailyResult) float64, yFor func(float64) int, c color.Color, validOnly bool) {
	var previous image.Point
	hasPrevious := false
	for i, day := range days {
		if validOnly && day.Indeterminate {
			hasPrevious = false
			continue
		}
		current := image.Pt(xFor(i), yFor(value(day)))
		if hasPrevious {
			drawLine(canvas, previous.X, previous.Y, current.X, current.Y, c)
		}
		previous, hasPrevious = current, true
	}
}

func drawDeficitSeries(canvas *image.RGBA, days []*DailyResult, xFor func(int) int, value func(*DailyResult) *float64, yFor func(float64) int, c color.Color) {
	var previous image.Point
	hasPrevious := false
	for i, day := range days {
		deficit := value(day)
		if deficit == nil {
			hasPrevious = false
			continue
		}
		current := image.Pt(xFor(i), yFor(*deficit))
		if hasPrevious {
			drawLine(canvas, previous.X, previous.Y, current.X, current.Y, c)
		}
		previous, hasPrevious = current, true
	}
}

func drawHorizontal(canvas *image.RGBA, x1, x2, y int, c color.Color) {
	drawLine(canvas, x1, y, x2, y, c)
}

func drawDashedVertical(canvas *image.RGBA, x, y1, y2 int, c color.Color) {
	for y := y1; y < y2; y += 12 {
		drawLine(canvas, x, y, x, minInt(y+6, y2), c)
	}
}

func drawLine(canvas *image.RGBA, x0, y0, x1, y1 int, c color.Color) {
	dx, sx := absInt(x1-x0), -1
	if x0 < x1 {
		sx = 1
	}
	dy, sy := -absInt(y1-y0), -1
	if y0 < y1 {
		sy = 1
	}
	err := dx + dy
	for {
		if image.Pt(x0, y0).In(canvas.Bounds()) {
			canvas.Set(x0, y0, c)
		}
		if x0 == x1 && y0 == y1 {
			break
		}
		e2 := 2 * err
		if e2 >= dy {
			err += dy
			x0 += sx
		}
		if e2 <= dx {
			err += dx
			y0 += sy
		}
	}
}

func drawRect(canvas *image.RGBA, x0, y0, x1, y1 int, c color.Color) {
	draw.Draw(canvas, image.Rect(x0, y0, x1, y1).Intersect(canvas.Bounds()), &image.Uniform{C: c}, image.Point{}, draw.Src)
}

func absInt(value int) int {
	if value < 0 {
		return -value
	}
	return value
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

var chartGlyphs = map[rune][7]byte{
	' ': {},
	'(': {0x02, 0x04, 0x08, 0x08, 0x08, 0x04, 0x02},
	')': {0x08, 0x04, 0x02, 0x02, 0x02, 0x04, 0x08},
	'%': {0x19, 0x19, 0x02, 0x04, 0x08, 0x13, 0x13},
	'-': {0x00, 0x00, 0x00, 0x1F, 0x00, 0x00, 0x00},
	'0': {0x0E, 0x11, 0x13, 0x15, 0x19, 0x11, 0x0E},
	'1': {0x04, 0x0C, 0x04, 0x04, 0x04, 0x04, 0x0E},
	'2': {0x0E, 0x11, 0x01, 0x02, 0x04, 0x08, 0x1F},
	'3': {0x1E, 0x01, 0x01, 0x0E, 0x01, 0x01, 0x1E},
	'4': {0x02, 0x06, 0x0A, 0x12, 0x1F, 0x02, 0x02},
	'5': {0x1F, 0x10, 0x10, 0x1E, 0x01, 0x01, 0x1E},
	'6': {0x0E, 0x10, 0x10, 0x1E, 0x11, 0x11, 0x0E},
	'7': {0x1F, 0x01, 0x02, 0x04, 0x08, 0x08, 0x08},
	'8': {0x0E, 0x11, 0x11, 0x0E, 0x11, 0x11, 0x0E},
	'9': {0x0E, 0x11, 0x11, 0x0F, 0x01, 0x01, 0x0E},
	'A': {0x0E, 0x11, 0x11, 0x1F, 0x11, 0x11, 0x11},
	'C': {0x0E, 0x11, 0x10, 0x10, 0x10, 0x11, 0x0E},
	'D': {0x1E, 0x11, 0x11, 0x11, 0x11, 0x11, 0x1E},
	'E': {0x1F, 0x10, 0x10, 0x1E, 0x10, 0x10, 0x1F},
	'F': {0x1F, 0x10, 0x10, 0x1E, 0x10, 0x10, 0x10},
	'G': {0x0E, 0x11, 0x10, 0x17, 0x11, 0x11, 0x0F},
	'H': {0x11, 0x11, 0x11, 0x1F, 0x11, 0x11, 0x11},
	'I': {0x0E, 0x04, 0x04, 0x04, 0x04, 0x04, 0x0E},
	'K': {0x11, 0x12, 0x14, 0x18, 0x14, 0x12, 0x11},
	'L': {0x10, 0x10, 0x10, 0x10, 0x10, 0x10, 0x1F},
	'N': {0x11, 0x19, 0x19, 0x15, 0x13, 0x13, 0x11},
	'O': {0x0E, 0x11, 0x11, 0x11, 0x11, 0x11, 0x0E},
	'R': {0x1E, 0x11, 0x11, 0x1E, 0x14, 0x12, 0x11},
	'T': {0x1F, 0x04, 0x04, 0x04, 0x04, 0x04, 0x04},
	'W': {0x11, 0x11, 0x11, 0x15, 0x15, 0x15, 0x0A},
}
