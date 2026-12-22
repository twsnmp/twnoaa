package dsp

import (
	"math"
	"math/cmplx"
	"sort"
)

// SignalFeatures holds deterministic physical and modulation features extracted from raw I/Q samples (Stage 2 AMC).
type SignalFeatures struct {
	SampleRateHz  int     `json:"sample_rate_hz"`
	CenterFreqHz  int     `json:"center_freq_hz"`
	OBW99Hz       int     `json:"obw_99_hz"`       // 99% occupied bandwidth
	BW6dBHz       int     `json:"bw_6db_hz"`       // -6 dB bandwidth
	BW20dBHz      int     `json:"bw_20db_hz"`      // -20 dB bandwidth
	RectFactor    float64 `json:"rect_factor"`     // BW_-20dB / BW_-6dB
	EnvelopeCV    float64 `json:"envelope_cv"`     // std(|x|) / mean(|x|)
	AmpKurtosis   float64 `json:"amp_kurtosis"`    // 4th standardized moment of |x|
	DutyCycle     float64 `json:"duty_cycle"`      // Active burst fraction (0.0 - 1.0)
	InstFreqPeaks int     `json:"inst_freq_peaks"` // Histogram peaks of f_inst
	Pilot19kHzSNR float64 `json:"pilot_19khz_snr"` // WFM 19 kHz pilot tone SNR (dB)
	Tone1200SNR   float64 `json:"tone_1200_snr"`   // Bell 202 Mark (1200 Hz) SNR (dB)
	Tone2200SNR   float64 `json:"tone_2200_snr"`   // Bell 202 Space (2200 Hz) SNR (dB)
	EstimatedMod  string  `json:"estimated_mod"`   // CW|AM|NFM|WFM|2FSK|4FSK|OOK|OFDM|UNKNOWN
	SNRDB         float64 `json:"snr_db"`
}

// BytesToComplex64 converts interleaved unsigned 8-bit RTL-SDR I/Q bytes to complex64 in [-1, 1].
func BytesToComplex64(buf []byte) []complex64 {
	n := len(buf) / 2
	out := make([]complex64, n)
	for i := 0; i < n; i++ {
		r := (float32(buf[2*i]) - 127.5) / 127.5
		im := (float32(buf[2*i+1]) - 127.5) / 127.5
		out[i] = complex(r, im)
	}
	return out
}

// Complex64ToComplex128 converts complex64 slice to complex128 slice.
func Complex64ToComplex128(in []complex64) []complex128 {
	out := make([]complex128, len(in))
	for i, c := range in {
		out[i] = complex128(c)
	}
	return out
}

func nextPow2(n int) int {
	p := 1
	for p < n {
		p <<= 1
	}
	return p
}

// ExtractSignalFeatures computes Stage 2 AMC physical features from complex64 I/Q samples.
// If offsetHz is non-zero, the signal is digitally shifted to baseband before analysis.
func ExtractSignalFeatures(iq []complex64, sampleRateHz, centerFreqHz int, offsetHz float64) SignalFeatures {
	feat := SignalFeatures{
		SampleRateHz: sampleRateHz,
		CenterFreqHz: centerFreqHz,
		EstimatedMod: "UNKNOWN",
	}
	if len(iq) < 64 || sampleRateHz <= 0 {
		return feat
	}

	// 1. Remove DC offset and optionally shift offsetHz to baseband
	var sumR, sumI float64
	for _, s := range iq {
		sumR += float64(real(s))
		sumI += float64(imag(s))
	}
	meanR := sumR / float64(len(iq))
	meanI := sumI / float64(len(iq))

	x := make([]complex128, len(iq))
	if offsetHz != 0 {
		dPhase := -2.0 * math.Pi * offsetHz / float64(sampleRateHz)
		phase := 0.0
		for i, s := range iq {
			xr := float64(real(s)) - meanR
			xi := float64(imag(s)) - meanI
			c, sn := math.Cos(phase), math.Sin(phase)
			x[i] = complex(xr*c-xi*sn, xr*sn+xi*c)
			phase += dPhase
		}
	} else {
		for i, s := range iq {
			x[i] = complex(float64(real(s))-meanR, float64(imag(s))-meanI)
		}
	}

	// 2. Power spectrum via averaged Hann-windowed iterative FFT (max 2048)
	fftSize := 2048
	if len(x) < fftSize {
		fftSize = nextPow2(len(x))
		if fftSize > len(x) {
			fftSize >>= 1
		}
	}
	if fftSize < 64 {
		fftSize = 64
	}
	blocks := len(x) / fftSize
	if blocks < 1 {
		blocks = 1
	}
	if blocks > 16 {
		blocks = 16
	}

	psdLin := make([]float64, fftSize)
	win := make([]float64, fftSize)
	for i := 0; i < fftSize; i++ {
		win[i] = 0.5 * (1.0 - math.Cos(2.0*math.Pi*float64(i)/float64(fftSize-1)))
	}
	half := fftSize / 2
	work := make([]complex128, fftSize)
	for b := 0; b < blocks; b++ {
		base := b * fftSize
		for i := 0; i < fftSize; i++ {
			if base+i < len(x) {
				work[i] = x[base+i] * complex(win[i], 0)
			} else {
				work[i] = 0
			}
		}
		fftOut := fftIterative(work)
		for i := 0; i < fftSize; i++ {
			shifted := (i + half) % fftSize
			re, im := real(fftOut[shifted]), imag(fftOut[shifted])
			psdLin[i] += re*re + im*im
		}
	}
	for i := range psdLin {
		psdLin[i] /= float64(blocks)
	}

	// Noise floor (median bin power) and peak power
	psdDB := make([]float64, fftSize)
	sortedLin := make([]float64, fftSize)
	copy(sortedLin, psdLin)
	sort.Float64s(sortedLin)
	noiseLin := sortedLin[fftSize/2]
	if noiseLin < 1e-18 {
		noiseLin = 1e-18
	}
	peakLin := -1.0
	peakBin := half
	for i, p := range psdLin {
		if p > peakLin {
			peakLin = p
			peakBin = i
		}
		psdDB[i] = 10.0 * math.Log10(p+1e-18)
	}
	noiseDB := 10.0 * math.Log10(noiseLin)
	peakDB := 10.0 * math.Log10(peakLin+1e-18)
	feat.SNRDB = round1(math.Max(0, peakDB-noiseDB))

	binHz := float64(sampleRateHz) / float64(fftSize)

	// 3. BW_-6dB, BW_-20dB, and Rectangularity Factor
	feat.BW6dBHz = measureBandwidthDB(psdDB, peakBin, peakDB-6.0, binHz)
	feat.BW20dBHz = measureBandwidthDB(psdDB, peakBin, math.Max(noiseDB+2.0, peakDB-20.0), binHz)
	if feat.BW6dBHz > 0 {
		feat.RectFactor = round2(float64(feat.BW20dBHz) / float64(feat.BW6dBHz))
	}

	// 4. OBW 99% (subtract noise floor excess power)
	excess := make([]float64, fftSize)
	totalExcess := 0.0
	for i, p := range psdLin {
		e := p - noiseLin*1.5
		if e > 0 {
			excess[i] = e
			totalExcess += e
		}
	}
	if totalExcess > 0 {
		lowThresh := totalExcess * 0.005
		highThresh := totalExcess * 0.995
		cum := 0.0
		lowBin, highBin := 0, fftSize-1
		foundLow := false
		for i, e := range excess {
			cum += e
			if !foundLow && cum >= lowThresh {
				lowBin = i
				foundLow = true
			}
			if cum >= highThresh {
				highBin = i
				break
			}
		}
		feat.OBW99Hz = int(math.Round(float64(highBin-lowBin+1) * binHz))
	} else {
		feat.OBW99Hz = feat.BW6dBHz
	}

	// 5. Envelope statistics: CV, Kurtosis, Duty Cycle
	n := len(x)
	amp := make([]float64, n)
	var sumA, maxA float64
	for i, s := range x {
		a := cmplx.Abs(s)
		amp[i] = a
		sumA += a
		if a > maxA {
			maxA = a
		}
	}
	meanA := sumA / float64(n)

	var varSum, m4Sum float64
	for _, a := range amp {
		d := a - meanA
		d2 := d * d
		varSum += d2
		m4Sum += d2 * d2
	}
	variance := varSum / float64(n)
	stdA := math.Sqrt(variance)
	if meanA > 1e-12 {
		feat.EnvelopeCV = round3(stdA / meanA)
	}
	if variance > 1e-18 {
		feat.AmpKurtosis = round3((m4Sum / float64(n)) / (variance * variance))
	}

	// Duty cycle: fraction of samples above 25% of peak amplitude (above median noise)
	sortedA := make([]float64, n)
	copy(sortedA, amp)
	sort.Float64s(sortedA)
	p10 := sortedA[n/10]
	p95 := sortedA[int(float64(n)*0.95)]
	dutyThresh := p10 + 0.35*(p95-p10)
	if p95 <= p10*1.5 {
		// Essentially constant envelope / continuous wave
		feat.DutyCycle = 1.0
	} else {
		activeCount := 0
		for _, a := range amp {
			if a >= dutyThresh {
				activeCount++
			}
		}
		feat.DutyCycle = round3(float64(activeCount) / float64(n))
	}

	// 6. Instantaneous frequency histogram peaks: f_inst[n] = (Fs/2π)*arg(x[n]*conj(x[n-1]))
	activeFloor := maxA * 0.2
	if activeFloor < 1e-6 {
		activeFloor = 1e-6
	}
	fInst := make([]float64, 0, n-1)
	scaleHz := float64(sampleRateHz) / (2.0 * math.Pi)
	for i := 1; i < n; i++ {
		if amp[i] < activeFloor || amp[i-1] < activeFloor {
			continue
		}
		prod := x[i] * cmplx.Conj(x[i-1])
		f := math.Atan2(imag(prod), real(prod)) * scaleHz
		fInst = append(fInst, f)
	}
	feat.InstFreqPeaks = countInstFreqPeaks(fInst)

	// 7. Post-demod audio subcarrier / pilot checks (Goertzel)
	if len(fInst) >= 128 {
		// Remove DC (carrier freq offset) from FM discriminator output
		var fMean float64
		for _, f := range fInst {
			fMean += f
		}
		fMean /= float64(len(fInst))
		fmAudio := make([]float64, len(fInst))
		for i, f := range fInst {
			fmAudio[i] = f - fMean
		}
		fs := float64(sampleRateHz)
		if sampleRateHz >= 48000 {
			feat.Pilot19kHzSNR = round1(toneSNRGoertzel(fmAudio, fs, 19000.0, []float64{17000, 18000, 20000, 21000}))
		}
		// Downsample FM audio cheaply to ~24 kHz for 1200/2200 Hz Bell 202 detection
		audioDS := downsampleMean(fmAudio, sampleRateHz, 24000)
		effRate := float64(sampleRateHz) / float64(maxInt(1, sampleRateHz/24000))
		if len(audioDS) >= 64 && effRate >= 6000 {
			feat.Tone1200SNR = round1(toneSNRGoertzel(audioDS, effRate, 1200.0, []float64{700, 900, 1600, 2700}))
			feat.Tone2200SNR = round1(toneSNRGoertzel(audioDS, effRate, 2200.0, []float64{700, 900, 1600, 2700}))
		}
	}

	// 8. Rule-based modulation classification
	feat.EstimatedMod = classifyModulation(feat)
	return feat
}

func measureBandwidthDB(psdDB []float64, peakBin int, threshDB, binHz float64) int {
	left := peakBin
	for left > 0 && psdDB[left-1] >= threshDB {
		left--
	}
	right := peakBin
	for right < len(psdDB)-1 && psdDB[right+1] >= threshDB {
		right++
	}
	return int(math.Round(float64(right-left+1) * binHz))
}

func countInstFreqPeaks(fInst []float64) int {
	if len(fInst) < 64 {
		return 0
	}
	sorted := make([]float64, len(fInst))
	copy(sorted, fInst)
	sort.Float64s(sorted)
	// Clip to [P2, P98] to ignore discriminator spikes
	lo := sorted[int(float64(len(sorted))*0.02)]
	hi := sorted[int(float64(len(sorted))*0.98)]
	span := hi - lo
	if span < 50.0 {
		return 1 // Unmodulated / single CW carrier
	}

	const bins = 64
	hist := make([]float64, bins)
	for _, f := range fInst {
		if f < lo || f > hi {
			continue
		}
		idx := int((f - lo) / span * float64(bins-1))
		if idx < 0 {
			idx = 0
		}
		if idx >= bins {
			idx = bins - 1
		}
		hist[idx]++
	}

	// Light 3-tap smoothing to suppress quantization jitter
	smooth := make([]float64, bins)
	maxVal := 0.0
	for i := 0; i < bins; i++ {
		sum := hist[i] * 2
		w := 2.0
		if i > 0 {
			sum += hist[i-1]
			w += 1.0
		}
		if i < bins-1 {
			sum += hist[i+1]
			w += 1.0
		}
		smooth[i] = sum / w
		if smooth[i] > maxVal {
			maxVal = smooth[i]
		}
	}
	if maxVal <= 0 {
		return 0
	}

	// Count prominent local maxima (>= 22% of max height, separated by >= 3 bins)
	thresh := maxVal * 0.22
	peaks := 0
	lastPeak := -10
	for i := 0; i < bins; i++ {
		if smooth[i] < thresh {
			continue
		}
		leftOK := (i == 0) || (smooth[i] >= smooth[i-1])
		rightOK := (i == bins-1) || (smooth[i] >= smooth[i+1])
		if leftOK && rightOK && (i-lastPeak) >= 3 {
			// Ensure strictly higher than at least one neighbor if plateau
			if (i == 0 || smooth[i] > smooth[i-1]) || (i == bins-1 || smooth[i] > smooth[i+1]) {
				peaks++
				lastPeak = i
			}
		}
	}
	return peaks
}

func goertzelPower(samples []float64, sampleRate, targetFreq float64) float64 {
	n := len(samples)
	if n == 0 || sampleRate <= 0 || targetFreq <= 0 || targetFreq >= sampleRate/2 {
		return 0
	}
	omega := 2.0 * math.Pi * targetFreq / sampleRate
	coeff := 2.0 * math.Cos(omega)
	var s1, s2 float64
	for _, x := range samples {
		s0 := x + coeff*s1 - s2
		s2 = s1
		s1 = s0
	}
	power := s1*s1 + s2*s2 - coeff*s1*s2
	if power < 0 {
		power = 0
	}
	return power / float64(n*n)
}

func toneSNRGoertzel(samples []float64, sampleRate, targetFreq float64, refFreqs []float64) float64 {
	sigP := goertzelPower(samples, sampleRate, targetFreq)
	if sigP <= 1e-18 {
		return 0
	}
	var refSum float64
	refCount := 0
	for _, f := range refFreqs {
		if f > 0 && f < sampleRate/2 {
			refSum += goertzelPower(samples, sampleRate, f)
			refCount++
		}
	}
	if refCount == 0 {
		return 0
	}
	noiseP := refSum / float64(refCount)
	if noiseP <= 1e-18 {
		return 0
	}
	snr := 10.0 * math.Log10(sigP/noiseP)
	if snr < 0 {
		return 0
	}
	return snr
}

func downsampleMean(samples []float64, inRate, targetRate int) []float64 {
	if targetRate <= 0 || inRate <= targetRate {
		return samples
	}
	dec := inRate / targetRate
	if dec <= 1 {
		return samples
	}
	outLen := len(samples) / dec
	out := make([]float64, outLen)
	for i := 0; i < outLen; i++ {
		var s float64
		base := i * dec
		for k := 0; k < dec; k++ {
			s += samples[base+k]
		}
		out[i] = s / float64(dec)
	}
	return out
}

func classifyModulation(f SignalFeatures) string {
	// 1. OOK / pulsed burst (e.g., ADS-B, ISM remotes)
	if f.DutyCycle < 0.65 && f.AmpKurtosis > 3.2 && f.EnvelopeCV > 0.55 {
		return "OOK"
	}
	// 2. WFM broadcast (19 kHz pilot or wide constant-envelope spectrum)
	if f.Pilot19kHzSNR >= 6.0 || (f.OBW99Hz >= 100000 && f.EnvelopeCV < 0.35) {
		return "WFM"
	}
	// 3. OFDM-like wideband flat-top (Rayleigh envelope CV ~ 0.52)
	if f.OBW99Hz >= 100000 && f.RectFactor > 0 && f.RectFactor < 2.0 && f.EnvelopeCV >= 0.30 {
		return "OFDM"
	}
	// 4. Pure unmodulated CW carrier (cannot be wide FSK inside < 1.2 kHz OBW)
	if f.OBW99Hz > 0 && f.OBW99Hz < 1200 && f.EnvelopeCV < 0.25 {
		return "CW"
	}
	// 5. Discrete FSK / AFSK
	if f.InstFreqPeaks == 4 && f.EnvelopeCV < 0.40 {
		return "4FSK"
	}
	if (f.InstFreqPeaks == 2 || (f.Tone1200SNR >= 6.0 && f.Tone2200SNR >= 6.0)) && f.EnvelopeCV < 0.45 {
		return "2FSK"
	}
	// 6. Amplitude Modulation (voice/aviation)
	if f.EnvelopeCV >= 0.25 && f.DutyCycle >= 0.55 && f.AmpKurtosis < 3.0 && f.OBW99Hz > 0 && f.OBW99Hz <= 20000 {
		return "AM"
	}
	// 7. Narrowband FM (voice/analog repeater)
	if f.EnvelopeCV < 0.40 && f.OBW99Hz >= 1200 && f.OBW99Hz <= 35000 {
		return "NFM"
	}
	return "UNKNOWN"
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }
func round2(v float64) float64 { return math.Round(v*100) / 100 }
func round3(v float64) float64 { return math.Round(v*1000) / 1000 }
func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
