package scanner

import (
	"math"
	"sort"

	"twnoaa/pkg/datastore"
)

// DetectOptions configures artificial RF peak detection over FFT frames.
type DetectOptions struct {
	ThresholdDB    float64
	MinPersistence float64
	EdgeTrimRatio  float64
	DCMaskBins     int
	QuantizeStepHz int
	MaxBandwidthHz int
	Baseline       []datastore.BaselineEntry
	BaselineTolHz  int
}

// DefaultDetectOptions returns sensible defaults for RTL-SDR 2.08 MSPS scanning.
func DefaultDetectOptions() DetectOptions {
	return DetectOptions{
		ThresholdDB:    12.0,
		MinPersistence: 0.6,
		EdgeTrimRatio:  0.115, // Keep center ~1.6 MHz of 2.08 MHz sample rate
		DCMaskBins:     4,
		QuantizeStepHz: 12500,
		MaxBandwidthHz: 400000,
		BaselineTolHz:  15000,
	}
}

// DetectedPeak represents a candidate artificial RF signal extracted from one frequency hop.
type DetectedPeak struct {
	FreqHz       int
	RawFreqHz    int
	PeakDB       float64
	NoiseFloorDB float64
	SNR          float64
	BandwidthHz  int
	Flatness     float64
	Persistence  float64
}

// QuantizeFreq rounds a frequency in Hz to the nearest step (e.g., 12500 Hz or 6250 Hz).
func QuantizeFreq(freqHz, stepHz int) int {
	if stepHz <= 0 {
		return freqHz
	}
	return int(math.Round(float64(freqHz)/float64(stepHz))) * stepHz
}

// AnalyzeSweepFrames detects persistent, narrow-to-medium-band artificial RF signals
// above a dynamic median noise floor across multiple FFT frames.
func AnalyzeSweepFrames(centerFreqHz, sampleRateHz int, frames [][]float64, opts DetectOptions) []DetectedPeak {
	if len(frames) == 0 || len(frames[0]) < 16 || sampleRateHz <= 0 {
		return nil
	}
	numBins := len(frames[0])
	numFrames := len(frames)
	binWidthHz := float64(sampleRateHz) / float64(numBins)

	if opts.ThresholdDB <= 0 {
		opts.ThresholdDB = 12.0
	}
	if opts.MinPersistence <= 0 {
		opts.MinPersistence = 0.6
	}
	if opts.QuantizeStepHz <= 0 {
		opts.QuantizeStepHz = 12500
	}
	if opts.MaxBandwidthHz <= 0 {
		opts.MaxBandwidthHz = 400000
	}
	if opts.BaselineTolHz <= 0 {
		opts.BaselineTolHz = 15000
	}

	trimBins := int(float64(numBins) * opts.EdgeTrimRatio)
	startBin := trimBins
	endBin := numBins - trimBins - 1
	if startBin >= endBin {
		return nil
	}

	centerBin := numBins / 2
	dcLow := centerBin - opts.DCMaskBins
	dcHigh := centerBin + opts.DCMaskBins

	// 1. Compute per-frame median noise floor and per-bin SNR accumulation
	binHits := make([]int, numBins)
	binSNRSum := make([]float64, numBins)
	binPeakDB := make([]float64, numBins)
	for i := range binPeakDB {
		binPeakDB[i] = -200.0
	}

	var medianSum float64
	validBuf := make([]float64, 0, endBin-startBin+1)

	for _, frame := range frames {
		if len(frame) != numBins {
			continue
		}
		validBuf = validBuf[:0]
		for b := startBin; b <= endBin; b++ {
			if b >= dcLow && b <= dcHigh {
				continue
			}
			validBuf = append(validBuf, frame[b])
		}
		if len(validBuf) == 0 {
			continue
		}
		sort.Float64s(validBuf)
		frameMedian := validBuf[len(validBuf)/2]
		medianSum += frameMedian

		for b := startBin; b <= endBin; b++ {
			if b >= dcLow && b <= dcHigh {
				continue
			}
			snr := frame[b] - frameMedian
			binSNRSum[b] += snr
			if frame[b] > binPeakDB[b] {
				binPeakDB[b] = frame[b]
			}
			if snr >= opts.ThresholdDB {
				binHits[b]++
			}
		}
	}

	avgNoiseFloor := medianSum / float64(numFrames)

	// 2. Mark persistent active bins
	active := make([]bool, numBins)
	avgSNR := make([]float64, numBins)
	for b := startBin; b <= endBin; b++ {
		if b >= dcLow && b <= dcHigh {
			continue
		}
		avgSNR[b] = binSNRSum[b] / float64(numFrames)
		persistence := float64(binHits[b]) / float64(numFrames)
		if persistence >= opts.MinPersistence && avgSNR[b] >= opts.ThresholdDB*0.75 {
			active[b] = true
		}
	}

	// 3. Cluster adjacent active bins (allowing 1-bin gap inside modulated signals)
	type cluster struct {
		left  int
		right int
	}
	var clusters []cluster
	inCluster := false
	cStart := 0
	for b := startBin; b <= endBin; b++ {
		if active[b] {
			if !inCluster {
				inCluster = true
				cStart = b
			}
		} else if inCluster {
			// Check if next bin is active (bridge 1-bin dip)
			if b+1 <= endBin && active[b+1] && !(b >= dcLow && b <= dcHigh) {
				continue
			}
			clusters = append(clusters, cluster{left: cStart, right: b - 1})
			inCluster = false
		}
	}
	if inCluster {
		clusters = append(clusters, cluster{left: cStart, right: endBin})
	}

	// 4. Extract peak metrics and filter out broadband noise & spurious baseline
	var peaks []DetectedPeak
	seenQuantized := make(map[int]int) // quantizedFreq -> index in peaks

	for _, cl := range clusters {
		peakBin := cl.left
		bestSNR := -200.0
		bestDB := -200.0
		maxHits := 0
		for b := cl.left; b <= cl.right; b++ {
			if avgSNR[b] > bestSNR {
				bestSNR = avgSNR[b]
				peakBin = b
			}
			if binPeakDB[b] > bestDB {
				bestDB = binPeakDB[b]
			}
			if binHits[b] > maxHits {
				maxHits = binHits[b]
			}
		}

		// Estimate -6 dB bandwidth around peakBin
		halfPowerThresh := bestSNR - 6.0
		bwLeft := peakBin
		for bwLeft > startBin && avgSNR[bwLeft-1] >= halfPowerThresh && !(bwLeft-1 >= dcLow && bwLeft-1 <= dcHigh) {
			bwLeft--
		}
		bwRight := peakBin
		for bwRight < endBin && avgSNR[bwRight+1] >= halfPowerThresh && !(bwRight+1 >= dcLow && bwRight+1 <= dcHigh) {
			bwRight++
		}
		bwHz := int(math.Round(float64(bwRight-bwLeft+1) * binWidthHz))

		// Spectral flatness across a small window around the cluster
		wLeft := cl.left - 3
		if wLeft < startBin {
			wLeft = startBin
		}
		wRight := cl.right + 3
		if wRight > endBin {
			wRight = endBin
		}
		flatness := computeSpectralFlatness(avgSNR[wLeft : wRight+1])

		// Reject wideband flat noise
		if bwHz > opts.MaxBandwidthHz && flatness > 0.65 {
			continue
		}

		rawFreq := centerFreqHz + int(math.Round(float64(peakBin-centerBin)*binWidthHz))
		if rawFreq <= 0 {
			continue
		}
		qFreq := QuantizeFreq(rawFreq, opts.QuantizeStepHz)

		if isInBaseline(qFreq, opts.Baseline, opts.BaselineTolHz) {
			continue
		}

		peak := DetectedPeak{
			FreqHz:       qFreq,
			RawFreqHz:    rawFreq,
			PeakDB:       math.Round(bestDB*10) / 10,
			NoiseFloorDB: math.Round(avgNoiseFloor*10) / 10,
			SNR:          math.Round(bestSNR*10) / 10,
			BandwidthHz:  bwHz,
			Flatness:     math.Round(flatness*1000) / 1000,
			Persistence:  math.Round((float64(maxHits)/float64(numFrames))*100) / 100,
		}

		if idx, exists := seenQuantized[qFreq]; exists {
			if peak.SNR > peaks[idx].SNR {
				peaks[idx] = peak
			}
		} else {
			seenQuantized[qFreq] = len(peaks)
			peaks = append(peaks, peak)
		}
	}

	return peaks
}

func computeSpectralFlatness(snrSlice []float64) float64 {
	if len(snrSlice) == 0 {
		return 1.0
	}
	var logSum, linSum float64
	for _, s := range snrSlice {
		p := math.Pow(10.0, s/10.0)
		if p < 1e-12 {
			p = 1e-12
		}
		logSum += math.Log(p)
		linSum += p
	}
	n := float64(len(snrSlice))
	geomMean := math.Exp(logSum / n)
	arithMean := linSum / n
	if arithMean <= 0 {
		return 1.0
	}
	sfm := geomMean / arithMean
	if sfm > 1.0 {
		sfm = 1.0
	}
	return sfm
}

func isInBaseline(freqHz int, baseline []datastore.BaselineEntry, tolHz int) bool {
	for _, b := range baseline {
		diff := freqHz - b.FreqHz
		if diff < 0 {
			diff = -diff
		}
		if diff <= tolHz {
			return true
		}
	}
	return false
}
