package dsp

import (
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"sort"
)

// RenderSpectrogramPNG renders a 2D time-frequency power spectrum (frames x bins in dB)
// to a waterfall PNG image using a high-contrast thermal/turbo-like colormap.
// If minDB >= maxDB, the dynamic range is auto-calibrated from the median noise floor and peak.
func RenderSpectrogramPNG(frames [][]float64, outputPath string, minDB, maxDB float64) error {
	if len(frames) == 0 || len(frames[0]) == 0 {
		return fmt.Errorf("empty spectrogram frames")
	}

	numRows := len(frames)
	numCols := len(frames[0])

	if minDB >= maxDB {
		// Auto-calibrate dynamic range using all bin values
		all := make([]float64, 0, numRows*numCols)
		peak := -200.0
		for _, row := range frames {
			for _, v := range row {
				all = append(all, v)
				if v > peak {
					peak = v
				}
			}
		}
		sort.Float64s(all)
		median := all[len(all)/2]
		minDB = median - 3.0
		maxDB = math.Max(peak, minDB+25.0)
	}

	// Scale up small images so Vision models and UI viewers can inspect fine modulation details
	scaleX := 1
	if numCols < 320 {
		scaleX = (320 + numCols - 1) / numCols
	}
	scaleY := 1
	if numRows < 180 {
		scaleY = (180 + numRows - 1) / numRows
	}

	width := numCols * scaleX
	height := numRows * scaleY
	img := image.NewRGBA(image.Rect(0, 0, width, height))

	span := maxDB - minDB
	if span <= 0 {
		span = 1.0
	}

	for r := 0; r < numRows; r++ {
		row := frames[r]
		for c := 0; c < numCols; c++ {
			val := 0.0
			if c < len(row) {
				val = (row[c] - minDB) / span
			}
			if val < 0 {
				val = 0
			} else if val > 1 {
				val = 1
			}
			col := spectrogramColor(val)
			y0 := r * scaleY
			x0 := c * scaleX
			for dy := 0; dy < scaleY; dy++ {
				for dx := 0; dx < scaleX; dx++ {
					img.SetRGBA(x0+dx, y0+dy, col)
				}
			}
		}
	}

	if err := os.MkdirAll(filepath.Dir(outputPath), 0755); err != nil {
		return err
	}
	f, err := os.Create(outputPath)
	if err != nil {
		return err
	}
	defer f.Close()

	return png.Encode(f, img)
}

func spectrogramColor(t float64) color.RGBA {
	// 5-stop inferno-like palette: deep navy -> purple -> red-orange -> yellow -> white
	type stop struct {
		pos float64
		r   float64
		g   float64
		b   float64
	}
	stops := []stop{
		{0.00, 8, 12, 36},
		{0.25, 48, 28, 120},
		{0.50, 178, 42, 82},
		{0.75, 245, 166, 35},
		{1.00, 255, 252, 210},
	}

	for i := 0; i < len(stops)-1; i++ {
		s0 := stops[i]
		s1 := stops[i+1]
		if t >= s0.pos && t <= s1.pos {
			f := (t - s0.pos) / (s1.pos - s0.pos)
			return color.RGBA{
				R: uint8(s0.r + f*(s1.r-s0.r)),
				G: uint8(s0.g + f*(s1.g-s0.g)),
				B: uint8(s0.b + f*(s1.b-s0.b)),
				A: 255,
			}
		}
	}
	return color.RGBA{R: 255, G: 252, B: 210, A: 255}
}
