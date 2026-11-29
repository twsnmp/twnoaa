package dsp

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"math/cmplx"
	"os"
	"sort"
)

const nbfmFIRTaps = 101

type DSP struct {
	sampleRate    int
	targetRate    int
	decimation    int
	prevSample    complex128
	iqLPFState    complex128 // IQ low-pass filter stage 1 state
	iqLPFState2   complex128 // IQ low-pass filter stage 2 state
	iqLPFState3   complex128 // IQ low-pass filter stage 3 state
	iqDCI         float64    // Running DC estimate for I channel
	iqDCQ         float64    // Running DC estimate for Q channel
	dcState       float64    // Audio DC blocker state
	audioLPFState float64    // Audio low-pass anti-aliasing state
	iqDecPhase    int        // Phase accumulator for IQ decimation
	audioDecPhase int        // Phase accumulator for audio decimation
	audioDecSum   float64    // Running sum for audio decimation boxcar filter

	// Narrowband FM (NBFM) state for APRS / FM Voice channel isolation & de-emphasis
	narrowband     bool
	nbfmBoxI       float64
	nbfmBoxQ       float64
	nbfmShiftHz    float64
	nbfmHasLock    bool
	nbfmHoldChunks int
	nbfmPhase      float64
	nbfmFIR        [nbfmFIRTaps]float64
	nbfmHistI      [nbfmFIRTaps]float64
	nbfmHistQ      [nbfmFIRTaps]float64
	nbfmHistPos    int
	nbfmDeemph     float64
}

func NewDSP(sampleRate, targetAudioRate int) *DSP {
	dec := sampleRate / targetAudioRate
	if dec < 1 {
		dec = 1
	}
	d := &DSP{
		sampleRate:  sampleRate,
		targetRate:  targetAudioRate,
		decimation:  dec,
		nbfmShiftHz: 5000.0, // Stationary center bias (+5.0 kHz) covering [-2.5 kHz, +12.5 kHz] while rejecting -20 kHz
	}
	d.initNBFMFilter(104000.0, 7500.0)
	return d
}

// SetNarrowband enables or disables Narrowband FM (NBFM) channel filtering (±7.5 kHz FIR + 75µs de-emphasis).
// Enabling this isolates the target APRS/Voice channel from strong adjacent transmitters (such as 437.800 MHz
// 25 kHz below 437.825 MHz on the ISS).
func (d *DSP) SetNarrowband(enable bool) {
	d.narrowband = enable
}

// SetNarrowbandShift sets the NCO frequency offset (Hz) used in NBFM mode before the ±7.5 kHz FIR filter.
// Use 0 for symmetric Doppler/channel filtering (e.g. SSTV) or +5000.0 to reject lower adjacent channels.
func (d *DSP) SetNarrowbandShift(shiftHz float64) {
	d.nbfmShiftHz = shiftHz
}

func (d *DSP) initNBFMFilter(sr1, cutoffHz float64) {
	mid := nbfmFIRTaps / 2
	var hSum float64
	for i := 0; i < nbfmFIRTaps; i++ {
		n := float64(i - mid)
		var sinc float64
		if n == 0 {
			sinc = 2.0 * cutoffHz / sr1
		} else {
			sinc = math.Sin(2.0*math.Pi*cutoffHz*n/sr1) / (math.Pi * n)
		}
		win := 0.54 - 0.46*math.Cos(2.0*math.Pi*float64(i)/float64(nbfmFIRTaps-1))
		d.nbfmFIR[i] = sinc * win
		hSum += d.nbfmFIR[i]
	}
	if hSum != 0 {
		for i := range d.nbfmFIR {
			d.nbfmFIR[i] /= hSum
		}
	}
}

// ConvertIQToComplex converts 8-bit interleaved IQ bytes (0 to 255) to complex128 (-1.0 to +1.0)
func ConvertIQToComplex(buf []byte) []complex128 {
	samples := make([]complex128, len(buf)/2)
	for i := 0; i < len(samples); i++ {
		r := (float64(buf[2*i]) - 127.5) / 127.5
		im := (float64(buf[2*i+1]) - 127.5) / 127.5
		samples[i] = complex(r, im)
	}
	return samples
}

// ConvertFloatToINT16 converts float64 PCM samples (-1.0 to 1.0) to int16 PCM
func ConvertFloatToINT16(samples []float64) []int16 {
	out := make([]int16, len(samples))
	for i, s := range samples {
		if s > 1.0 {
			s = 1.0
		}
		if s < -1.0 {
			s = -1.0
		}
		out[i] = int16(s * 32767.0)
	}
	return out
}

// DemodulateFM demodulates FM IQ samples into clean audio PCM float64 (-1.0 to 1.0)
func (d *DSP) DemodulateFM(iq []complex128) []float64 {
	if len(iq) == 0 {
		return nil
	}
	if d.narrowband {
		return d.demodulateNBFM(iq)
	}

	// Target intermediate rate for FM demodulation (~104 kHz)
	intermediateRate := 104000
	iqDec := d.sampleRate / intermediateRate
	if iqDec < 1 {
		iqDec = 1
	}
	actualIQRate := d.sampleRate / iqDec
	audioDec := actualIQRate / d.targetRate
	if audioDec < 1 {
		audioDec = 1
	}

	// 1. Low-Pass Filter (~40 kHz cutoff) & Decimate raw 2.08 MHz IQ to 104 kHz rate
	alpha := math.Exp(-2.0 * math.Pi * 40000.0 / float64(d.sampleRate))
	oneMinusAlpha := 1.0 - alpha

	decimatedIQ := make([]complex128, 0, (len(iq)+iqDec-1)/iqDec)
	for i := 0; i < len(iq); i++ {
		raw := iq[i]
		r := real(raw)
		im := imag(raw)

		// DC Offset removal
		d.iqDCI = d.iqDCI*0.999 + r*0.001
		d.iqDCQ = d.iqDCQ*0.999 + im*0.001
		cleanIQ := complex(r-d.iqDCI, im-d.iqDCQ)

		// 3-stage cascaded Low-pass filter (~40 kHz cutoff) for strong anti-aliasing before 20x decimation
		d.iqLPFState = complex(
			real(d.iqLPFState)*alpha+real(cleanIQ)*oneMinusAlpha,
			imag(d.iqLPFState)*alpha+imag(cleanIQ)*oneMinusAlpha,
		)
		d.iqLPFState2 = complex(
			real(d.iqLPFState2)*alpha+real(d.iqLPFState)*oneMinusAlpha,
			imag(d.iqLPFState2)*alpha+imag(d.iqLPFState)*oneMinusAlpha,
		)
		d.iqLPFState3 = complex(
			real(d.iqLPFState3)*alpha+real(d.iqLPFState2)*oneMinusAlpha,
			imag(d.iqLPFState3)*alpha+imag(d.iqLPFState2)*oneMinusAlpha,
		)

		d.iqDecPhase++
		if d.iqDecPhase >= iqDec {
			d.iqDecPhase = 0
			decimatedIQ = append(decimatedIQ, d.iqLPFState3)
		}
	}

	// 2. FM Quadrature Demodulation at 104 kHz rate (normalized [-1.0, +1.0] across [-pi, +pi])
	scaleFactor := 1.0 / math.Pi
	audio104k := make([]float64, len(decimatedIQ))

	for i, sample := range decimatedIQ {
		if d.prevSample == 0 {
			d.prevSample = sample
			audio104k[i] = 0
			continue
		}

		i0 := real(d.prevSample)
		q0 := imag(d.prevSample)
		i1 := real(sample)
		q1 := imag(sample)

		// Quadrature atan2(I1*Q0 - Q1*I0, I1*I0 + Q1*Q0)
		num := i1*q0 - q1*i0
		den := i1*i0 + q1*q0
		d.prevSample = sample

		phaseDiff := math.Atan2(num, den) // [-pi, +pi]
		audio104k[i] = phaseDiff * scaleFactor
	}

	// 3. Audio Decimation & DC Blocker
	audioOut := make([]float64, 0, (len(audio104k)+audioDec-1)/audioDec)
	for i := 0; i < len(audio104k); i++ {
		d.audioDecSum += audio104k[i]
		d.audioDecPhase++
		if d.audioDecPhase >= audioDec {
			avg := d.audioDecSum / float64(audioDec)
			d.audioDecSum = 0.0
			d.audioDecPhase = 0

			acAudio := avg - d.dcState
			d.dcState = d.dcState*0.995 + avg*0.005

			if acAudio > 1.0 {
				acAudio = 1.0
			}
			if acAudio < -1.0 {
				acAudio = -1.0
			}
			audioOut = append(audioOut, acAudio)
		}
	}

	return audioOut
}

// demodulateNBFM performs narrowband FM demodulation with adjacent-channel rejection (±7.5 kHz 101-tap FIR)
// and 75µs de-emphasis for APRS (1200 baud AFSK) and FM Voice satellite links.
func (d *DSP) demodulateNBFM(iq []complex128) []float64 {
	intermediateRate := 104000
	iqDec := d.sampleRate / intermediateRate
	if iqDec < 1 {
		iqDec = 1
	}
	actualIQRate := d.sampleRate / iqDec
	audioDec := actualIQRate / d.targetRate
	if audioDec < 1 {
		audioDec = 1
	}

	// 1. Remove RTL-SDR DC offset at 0 Hz (so the NCO shift does not move a DC spike into the ±7.5 kHz passband)
	// and perform frequency shift (+5.0 kHz center bias) & boxcar decimation from 2.08 MHz -> 104 kHz
	var sumI, sumQ float64
	for i := 0; i < len(iq); i++ {
		sumI += real(iq[i])
		sumQ += imag(iq[i])
	}
	meanI := sumI / float64(len(iq))
	meanQ := sumQ / float64(len(iq))

	dPhase := -2.0 * math.Pi * d.nbfmShiftHz / float64(d.sampleRate)
	decimatedIQ := make([]complex128, 0, (len(iq)+iqDec-1)/iqDec)
	for i := 0; i < len(iq); i++ {
		raw := iq[i]
		xI := real(raw) - meanI
		xQ := imag(raw) - meanQ
		c := math.Cos(d.nbfmPhase)
		sn := math.Sin(d.nbfmPhase)
		d.nbfmBoxI += xI*c - xQ*sn
		d.nbfmBoxQ += xI*sn + xQ*c
		d.nbfmPhase += dPhase
		if d.nbfmPhase > 2*math.Pi || d.nbfmPhase < -2*math.Pi {
			d.nbfmPhase = math.Mod(d.nbfmPhase, 2*math.Pi)
		}

		d.iqDecPhase++
		if d.iqDecPhase >= iqDec {
			d.iqDecPhase = 0
			decimatedIQ = append(decimatedIQ, complex(d.nbfmBoxI/float64(iqDec), d.nbfmBoxQ/float64(iqDec)))
			d.nbfmBoxI = 0
			d.nbfmBoxQ = 0
		}
	}

	if len(decimatedIQ) == 0 {
		return nil
	}

	// 2. Stationary ±7.5 kHz 101-tap Hamming FIR LPF at 104 kHz
	// (covering [-2.5 kHz, +12.5 kHz] for in-band Doppler while rejecting adjacent channels like 437.800 MHz at -20 kHz by >50 dB)
	scaleFactor := 6.0 / math.Pi
	audio104k := make([]float64, len(decimatedIQ))

	for i, s := range decimatedIQ {
		d.nbfmHistI[d.nbfmHistPos] = real(s)
		d.nbfmHistQ[d.nbfmHistPos] = imag(s)

		var fI, fQ float64
		pos := d.nbfmHistPos
		for k := 0; k < nbfmFIRTaps; k++ {
			h := d.nbfmFIR[k]
			fI += d.nbfmHistI[pos] * h
			fQ += d.nbfmHistQ[pos] * h
			pos--
			if pos < 0 {
				pos = nbfmFIRTaps - 1
			}
		}
		d.nbfmHistPos = (d.nbfmHistPos + 1) % nbfmFIRTaps

		filteredSample := complex(fI, fQ)
		if d.prevSample == 0 {
			d.prevSample = filteredSample
			audio104k[i] = 0
			continue
		}

		i0 := real(d.prevSample)
		q0 := imag(d.prevSample)
		num := i0*fQ - q0*fI
		den := i0*fI + q0*fQ
		d.prevSample = filteredSample

		audio104k[i] = math.Atan2(num, den) * scaleFactor
	}

	// 3. Decimate 104 kHz -> 20.8 kHz & apply 75µs FM de-emphasis
	alphaDeemph := math.Exp(-1.0 / (float64(d.targetRate) * 75e-6))
	audioOut := make([]float64, 0, (len(audio104k)+audioDec-1)/audioDec)
	for i := 0; i < len(audio104k); i++ {
		d.audioDecSum += audio104k[i]
		d.audioDecPhase++
		if d.audioDecPhase >= audioDec {
			val := d.audioDecSum / float64(audioDec)
			d.audioDecSum = 0.0
			d.audioDecPhase = 0

			d.nbfmDeemph = d.nbfmDeemph*alphaDeemph + val*(1.0-alphaDeemph)
			out := d.nbfmDeemph - d.dcState
			d.dcState = d.dcState*0.995 + d.nbfmDeemph*0.005
			if out > 1.0 {
				out = 1.0
			}
			if out < -1.0 {
				out = -1.0
			}
			audioOut = append(audioOut, out)
		}
	}

	return audioOut
}

// fft implements a Radix-2 Cooley-Tukey Fast Fourier Transform
func fft(x []complex128) []complex128 {
	n := len(x)
	if n <= 1 {
		return x
	}

	even := make([]complex128, n/2)
	odd := make([]complex128, n/2)
	for i := 0; i < n/2; i++ {
		even[i] = x[2*i]
		odd[i] = x[2*i+1]
	}

	fftEven := fft(even)
	fftOdd := fft(odd)

	combined := make([]complex128, n)
	for k := 0; k < n/2; k++ {
		angle := -2 * math.Pi * float64(k) / float64(n)
		twiddle := cmplx.Rect(1, angle) * fftOdd[k]
		combined[k] = fftEven[k] + twiddle
		combined[k+n/2] = fftEven[k] - twiddle
	}
	return combined
}

// CalculatePowerSpectrum computes an FFT-based power spectrum (with Hann windowing & fftshift) for waterfall visualization
func CalculatePowerSpectrum(buf []byte, numBins int) []float64 {
	if numBins < 16 {
		numBins = 128
	}

	numSamples := len(buf) / 2
	if numSamples < numBins {
		return make([]float64, numBins)
	}

	// Calculate DC offset
	var sumR, sumIm float64
	for i := 0; i < numSamples; i++ {
		sumR += (float64(buf[2*i]) - 127.5) / 127.5
		sumIm += (float64(buf[2*i+1]) - 127.5) / 127.5
	}
	meanR := sumR / float64(numSamples)
	meanIm := sumIm / float64(numSamples)

	// Average FFT over available blocks to smooth spectrum
	blocks := numSamples / numBins
	if blocks > 8 {
		blocks = 8
	}

	avgPower := make([]float64, numBins)

	for b := 0; b < blocks; b++ {
		fftInput := make([]complex128, numBins)
		for i := 0; i < numBins; i++ {
			idx := b*numBins + i
			r := (float64(buf[2*idx]) - 127.5) / 127.5 - meanR
			im := (float64(buf[2*idx+1]) - 127.5) / 127.5 - meanIm

			// Apply Hann Window
			w := 0.5 * (1.0 - math.Cos(2.0*math.Pi*float64(i)/float64(numBins-1)))
			fftInput[i] = complex(r*w, im*w)
		}

		fftOut := fft(fftInput)

		// Shift zero-frequency component to center of spectrum (fftshift)
		half := numBins / 2
		for i := 0; i < numBins; i++ {
			shiftedIdx := (i + half) % numBins
			p := cmplx.Abs(fftOut[shiftedIdx])
			pDb := 10 * math.Log10(p*p + 1e-12)
			avgPower[i] += pDb
		}
	}

	bins := make([]float64, numBins)
	for i := 0; i < numBins; i++ {
		pDb := avgPower[i] / float64(blocks)
		bins[i] = math.Max(0, math.Min(1.0, (pDb+40.0)/35.0))
	}

	centerBin := numBins / 2
	if centerBin > 0 && centerBin < numBins-1 {
		bins[centerBin] = (bins[centerBin-1] + bins[centerBin+1]) / 2.0
	}

	return bins
}

// CalculateRSSI computes the Root Mean Square (RMS) signal level in dBFS
func CalculateRSSI(buf []byte) float64 {
	if len(buf) < 2 {
		return -100.0
	}

	numSamples := len(buf) / 2
	var sumR, sumIm float64
	for i := 0; i < numSamples; i++ {
		sumR += (float64(buf[2*i]) - 127.5) / 127.5
		sumIm += (float64(buf[2*i+1]) - 127.5) / 127.5
	}
	meanR := sumR / float64(numSamples)
	meanIm := sumIm / float64(numSamples)

	var sumSq float64
	for i := 0; i < numSamples; i++ {
		r := (float64(buf[2*i]) - 127.5) / 127.5 - meanR
		im := (float64(buf[2*i+1]) - 127.5) / 127.5 - meanIm
		sumSq += r*r + im*im
	}

	meanSq := sumSq / float64(numSamples)
	if meanSq <= 0 {
		return -100.0
	}

	rms := math.Sqrt(meanSq / 2.0)
	dbfs := 20 * math.Log10(rms + 1e-6)
	if dbfs > 0 {
		dbfs = 0
	}
	if dbfs < -100 {
		dbfs = -100
	}
	return dbfs
}

// CalculateSignalAndNoise calculates peak signal power, average noise floor power, and SNR in dB
func CalculateSignalAndNoise(buf []byte) (signalDBFS, noiseDBFS, snrDB float64) {
	numBins := 128
	if len(buf)/2 < numBins {
		return -100, -100, 0
	}

	numSamples := len(buf) / 2

	// Calculate and remove hardware DC offset
	var sumR, sumIm float64
	for i := 0; i < numSamples; i++ {
		sumR += (float64(buf[2*i]) - 127.5) / 127.5
		sumIm += (float64(buf[2*i+1]) - 127.5) / 127.5
	}
	meanR := sumR / float64(numSamples)
	meanIm := sumIm / float64(numSamples)

	blocks := numSamples / numBins
	if blocks > 32 {
		blocks = 32
	}

	avgPower := make([]float64, numBins)
	half := numBins / 2

	for b := 0; b < blocks; b++ {
		fftInput := make([]complex128, numBins)
		for i := 0; i < numBins; i++ {
			idx := b*numBins + i
			r := (float64(buf[2*idx])-127.5)/127.5 - meanR
			im := (float64(buf[2*idx+1])-127.5)/127.5 - meanIm
			w := 0.5 * (1.0 - math.Cos(2.0*math.Pi*float64(i)/float64(numBins-1)))
			fftInput[i] = complex(r*w, im*w)
		}

		fftOut := fft(fftInput)

		for i := 0; i < numBins; i++ {
			shifted := (i + half) % numBins
			p := cmplx.Abs(fftOut[shifted]) / float64(numBins)
			avgPower[i] += p * p
		}
	}

	powersDB := make([]float64, numBins)
	for i := 0; i < numBins; i++ {
		linP := avgPower[i] / float64(blocks)
		powersDB[i] = 10 * math.Log10(linP + 1e-15)
	}

	// Interpolate center DC spike (center = numBins/2)
	if half > 0 && half < numBins-1 {
		powersDB[half] = (powersDB[half-1] + powersDB[half+1]) / 2.0
	}

	// Sort all bins to determine signal and noise levels robustly
	sorted := make([]float64, numBins)
	copy(sorted, powersDB)
	sort.Float64s(sorted)

	// Noise floor: 25th percentile of spectrum bins
	noiseIdx := numBins / 4
	noiseDBFS = sorted[noiseIdx]

	// Signal peak: 95th percentile
	signalIdx := numBins * 95 / 100
	signalDBFS = sorted[signalIdx]

	snrDB = signalDBFS - noiseDBFS
	if snrDB < 0 {
		snrDB = 0
	}

	return signalDBFS, noiseDBFS, snrDB
}

// WriteWAVHeader writes a standard 16-bit Mono PCM WAV file header
func WriteWAVHeader(w io.Writer, sampleRate, numSamples int) error {
	var header [44]byte

	copy(header[0:4], []byte("RIFF"))
	dataSize := uint32(numSamples * 2)
	fileSize := uint32(36 + dataSize)
	binary.LittleEndian.PutUint32(header[4:8], fileSize)
	copy(header[8:12], []byte("WAVE"))

	copy(header[12:16], []byte("fmt "))
	binary.LittleEndian.PutUint32(header[16:20], 16)
	binary.LittleEndian.PutUint16(header[20:22], 1)
	binary.LittleEndian.PutUint16(header[22:24], 1)
	binary.LittleEndian.PutUint32(header[24:28], uint32(sampleRate))
	byteRate := uint32(sampleRate * 2)
	binary.LittleEndian.PutUint32(header[28:32], byteRate)
	binary.LittleEndian.PutUint16(header[32:34], 2)
	binary.LittleEndian.PutUint16(header[34:36], 16)

	copy(header[36:40], []byte("data"))
	binary.LittleEndian.PutUint32(header[40:44], dataSize)

	_, err := w.Write(header[:])
	return err
}

// SaveWAV saves int16 PCM samples to a 16-bit Mono WAV file
func SaveWAV(filePath string, sampleRate int, int16Samples []int16) error {
	f, err := os.Create(filePath)
	if err != nil {
		return err
	}
	defer f.Close()

	if err := WriteWAVHeader(f, sampleRate, len(int16Samples)); err != nil {
		return err
	}

	buf := make([]byte, len(int16Samples)*2)
	for i, s := range int16Samples {
		binary.LittleEndian.PutUint16(buf[i*2:(i+1)*2], uint16(s))
	}

	_, err = f.Write(buf)
	return err
}

// SaveAudioToWAV saves float64 PCM samples (-1.0 to 1.0) into a 16-bit Mono WAV file
func SaveAudioToWAV(filePath string, sampleRate int, pcmSamples []float64) error {
	int16Samples := ConvertFloatToINT16(pcmSamples)
	return SaveWAV(filePath, sampleRate, int16Samples)
}

// LoadWAV loads a 16-bit Mono WAV file into float64 PCM samples
func LoadWAV(filePath string) ([]float64, int, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()

	var header [44]byte
	if _, err := io.ReadFull(f, header[:]); err != nil {
		return nil, 0, fmt.Errorf("failed to read WAV header: %w", err)
	}

	if string(header[0:4]) != "RIFF" || string(header[8:12]) != "WAVE" {
		return nil, 0, errors.New("invalid WAV header format")
	}

	sampleRate := int(binary.LittleEndian.Uint32(header[24:28]))
	dataLen := binary.LittleEndian.Uint32(header[40:44])

	rawBuf := make([]byte, dataLen)
	if _, err := io.ReadFull(f, rawBuf); err != nil && err != io.EOF {
		return nil, 0, fmt.Errorf("failed to read WAV audio payload: %w", err)
	}

	numSamples := len(rawBuf) / 2
	pcmSamples := make([]float64, numSamples)
	for i := 0; i < numSamples; i++ {
		val := int16(binary.LittleEndian.Uint16(rawBuf[i*2 : (i+1)*2]))
		pcmSamples[i] = float64(val) / 32767.0
	}

	return pcmSamples, sampleRate, nil
}

// SpectrumFrame represents power spectrum at a specific point in time
type SpectrumFrame struct {
	TimeSec float64   `json:"time_sec"`
	Bins    []float64 `json:"bins"`    // Normalized 0.0 to 1.0 for waterfall display
	BinsDb  []float64 `json:"bins_db"` // Signal level in dBFS (-100.0 to 0.0 dBFS)
}

// SpectrumData contains complete spectrum timeline data for visualization
type SpectrumData struct {
	Type         string          `json:"type"`           // "rf_iq" or "audio_wav"
	FileName     string          `json:"file_name"`      // Source file basename
	SampleRate   int             `json:"sample_rate"`    // In Hz
	CenterFreqHz int             `json:"center_freq_hz"` // Center RF frequency in Hz (0 for audio)
	DurationSec  float64         `json:"duration_sec"`
	NumBins      int             `json:"num_bins"`
	FreqStartHz  float64         `json:"freq_start_hz"`
	FreqEndHz    float64         `json:"freq_end_hz"`
	FreqLabels   []string        `json:"freq_labels"`
	Frames       []SpectrumFrame `json:"frames"`
}

// AnalyzeRawIQSpectrum reads a raw interleaved 8-bit IQ file and generates spectrum timeline data
func AnalyzeRawIQSpectrum(filePath string, centerFreqHz, sampleRate, numBins int, maxFrames int) (*SpectrumData, error) {
	fileInfo, err := os.Stat(filePath)
	if err != nil {
		return nil, fmt.Errorf("failed to stat IQ file: %w", err)
	}

	fileSize := fileInfo.Size()
	totalSamples := fileSize / 2
	if totalSamples < int64(numBins) {
		return nil, errors.New("IQ file is too short for spectrum analysis")
	}

	if numBins < 32 {
		numBins = 128
	}
	if maxFrames <= 0 || maxFrames > 2000 {
		maxFrames = 800
	}

	durationSec := float64(totalSamples) / float64(sampleRate)

	// Determine step between frames
	numFrames := int(durationSec * 4) // Target 4 frames per second
	if numFrames > maxFrames {
		numFrames = maxFrames
	}
	if numFrames < 10 {
		numFrames = 10
	}
	if int64(numFrames) > totalSamples/int64(numBins*4) {
		numFrames = int(totalSamples / int64(numBins*4))
	}
	if numFrames < 1 {
		numFrames = 1
	}

	f, err := os.Open(filePath)
	if err != nil {
		return nil, fmt.Errorf("failed to open IQ file: %w", err)
	}
	defer f.Close()

	blockSize := numBins * 8 // 4 blocks of FFT for averaging
	buf := make([]byte, blockSize*2)

	frames := make([]SpectrumFrame, 0, numFrames)
	sampleStep := float64(totalSamples-int64(blockSize)) / float64(numFrames)
	if sampleStep < float64(blockSize) {
		sampleStep = float64(blockSize)
	}

	for i := 0; i < numFrames; i++ {
		sampleOffset := int64(float64(i) * sampleStep)
		byteOffset := sampleOffset * 2
		if byteOffset+int64(len(buf)) > fileSize {
			break
		}

		_, err := f.Seek(byteOffset, io.SeekStart)
		if err != nil {
			break
		}

		n, err := io.ReadFull(f, buf)
		if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
			break
		}
		if n < numBins*2 {
			break
		}

		timeSec := float64(sampleOffset) / float64(sampleRate)
		binsNorm, binsDb := calculateRawIQSpectrumBins(buf[:n], numBins)

		frames = append(frames, SpectrumFrame{
			TimeSec: math.Round(timeSec*100) / 100,
			Bins:    binsNorm,
			BinsDb:  binsDb,
		})
	}

	freqStart := float64(centerFreqHz) - float64(sampleRate)/2.0
	freqEnd := float64(centerFreqHz) + float64(sampleRate)/2.0

	// Generate 5 frequency labels
	labels := make([]string, 5)
	for i := 0; i < 5; i++ {
		fMHz := (freqStart + (freqEnd-freqStart)*float64(i)/4.0) / 1e6
		labels[i] = fmt.Sprintf("%.3f MHz", fMHz)
	}

	return &SpectrumData{
		Type:         "rf_iq",
		FileName:     fileInfo.Name(),
		SampleRate:   sampleRate,
		CenterFreqHz: centerFreqHz,
		DurationSec:  math.Round(durationSec*10) / 10,
		NumBins:      numBins,
		FreqStartHz:  freqStart,
		FreqEndHz:    freqEnd,
		FreqLabels:   labels,
		Frames:       frames,
	}, nil
}

func calculateRawIQSpectrumBins(buf []byte, numBins int) (normBins, dbBins []float64) {
	numSamples := len(buf) / 2
	blocks := numSamples / numBins
	if blocks > 4 {
		blocks = 4
	}
	if blocks < 1 {
		blocks = 1
	}

	// Calculate DC offset
	var sumR, sumIm float64
	for i := 0; i < numSamples; i++ {
		sumR += (float64(buf[2*i]) - 127.5) / 127.5
		sumIm += (float64(buf[2*i+1]) - 127.5) / 127.5
	}
	meanR := sumR / float64(numSamples)
	meanIm := sumIm / float64(numSamples)

	avgPower := make([]float64, numBins)

	for b := 0; b < blocks; b++ {
		fftInput := make([]complex128, numBins)
		for i := 0; i < numBins; i++ {
			idx := b*numBins + i
			r := (float64(buf[2*idx]) - 127.5) / 127.5 - meanR
			im := (float64(buf[2*idx+1]) - 127.5) / 127.5 - meanIm

			// Hann Window
			w := 0.5 * (1.0 - math.Cos(2.0*math.Pi*float64(i)/float64(numBins-1)))
			fftInput[i] = complex(r*w, im*w)
		}

		fftOut := fft(fftInput)

		// fftshift
		half := numBins / 2
		for i := 0; i < numBins; i++ {
			shiftedIdx := (i + half) % numBins
			p := cmplx.Abs(fftOut[shiftedIdx])
			pDb := 10 * math.Log10(p*p + 1e-12)
			avgPower[i] += pDb
		}
	}

	normBins = make([]float64, numBins)
	dbBins = make([]float64, numBins)

	for i := 0; i < numBins; i++ {
		pDb := avgPower[i] / float64(blocks)
		if pDb > 0 {
			pDb = 0
		}
		if pDb < -100 {
			pDb = -100
		}
		dbBins[i] = math.Round(pDb*10) / 10
		normBins[i] = math.Max(0, math.Min(1.0, (pDb+45.0)/40.0))
	}

	// Remove DC spike at center bin
	centerBin := numBins / 2
	if centerBin > 0 && centerBin < numBins-1 {
		normBins[centerBin] = (normBins[centerBin-1] + normBins[centerBin+1]) / 2.0
		dbBins[centerBin] = (dbBins[centerBin-1] + dbBins[centerBin+1]) / 2.0
	}

	return normBins, dbBins
}

// AnalyzeWAVSpectrum reads a WAV audio file and generates audio spectrum timeline data
func AnalyzeWAVSpectrum(filePath string, numBins, maxFrames int) (*SpectrumData, error) {
	pcmSamples, sampleRate, err := LoadWAV(filePath)
	if err != nil {
		return nil, fmt.Errorf("failed to load WAV file: %w", err)
	}

	if len(pcmSamples) < numBins*2 {
		return nil, errors.New("WAV file is too short for spectrum analysis")
	}

	if numBins < 32 {
		numBins = 128
	}
	if maxFrames <= 0 || maxFrames > 2000 {
		maxFrames = 800
	}

	durationSec := float64(len(pcmSamples)) / float64(sampleRate)

	// Target ~8 frames per second for audio
	numFrames := int(durationSec * 8)
	if numFrames > maxFrames {
		numFrames = maxFrames
	}
	if numFrames < 10 {
		numFrames = 10
	}
	fftSize := numBins * 2 // FFT size is 2 * numBins to produce numBins positive frequency bins
	if int64(numFrames) > int64(len(pcmSamples))/int64(fftSize) {
		numFrames = len(pcmSamples) / fftSize
	}
	if numFrames < 1 {
		numFrames = 1
	}

	frames := make([]SpectrumFrame, 0, numFrames)
	sampleStep := float64(len(pcmSamples)-fftSize) / float64(numFrames)
	if sampleStep < float64(fftSize/2) {
		sampleStep = float64(fftSize / 2)
	}

	for i := 0; i < numFrames; i++ {
		offset := int(float64(i) * sampleStep)
		if offset+fftSize > len(pcmSamples) {
			break
		}

		timeSec := float64(offset) / float64(sampleRate)
		binsNorm, binsDb := calculateRealAudioSpectrumBins(pcmSamples[offset:offset+fftSize], numBins)

		frames = append(frames, SpectrumFrame{
			TimeSec: math.Round(timeSec*100) / 100,
			Bins:    binsNorm,
			BinsDb:  binsDb,
		})
	}

	freqStart := 0.0
	freqEnd := float64(sampleRate) / 2.0 // Nyquist frequency (e.g. 10.4 kHz)

	labels := make([]string, 5)
	for i := 0; i < 5; i++ {
		fKHz := (freqStart + (freqEnd-freqStart)*float64(i)/4.0) / 1000.0
		labels[i] = fmt.Sprintf("%.1f kHz", fKHz)
	}

	fileInfo, _ := os.Stat(filePath)
	fileName := filePath
	if fileInfo != nil {
		fileName = fileInfo.Name()
	}

	return &SpectrumData{
		Type:         "audio_wav",
		FileName:     fileName,
		SampleRate:   sampleRate,
		CenterFreqHz: 0,
		DurationSec:  math.Round(durationSec*10) / 10,
		NumBins:      numBins,
		FreqStartHz:  freqStart,
		FreqEndHz:    freqEnd,
		FreqLabels:   labels,
		Frames:       frames,
	}, nil
}

func calculateRealAudioSpectrumBins(samples []float64, numBins int) (normBins, dbBins []float64) {
	fftSize := numBins * 2
	if len(samples) < fftSize {
		return make([]float64, numBins), make([]float64, numBins)
	}

	// Apply Hann window
	fftInput := make([]complex128, fftSize)
	for i := 0; i < fftSize; i++ {
		w := 0.5 * (1.0 - math.Cos(2.0*math.Pi*float64(i)/float64(fftSize-1)))
		fftInput[i] = complex(samples[i]*w, 0)
	}

	fftOut := fft(fftInput)

	normBins = make([]float64, numBins)
	dbBins = make([]float64, numBins)

	for i := 0; i < numBins; i++ {
		p := cmplx.Abs(fftOut[i])
		pDb := 20 * math.Log10(p/float64(numBins) + 1e-12)
		if pDb > 0 {
			pDb = 0
		}
		if pDb < -100 {
			pDb = -100
		}
		dbBins[i] = math.Round(pDb*10) / 10
		normBins[i] = math.Max(0, math.Min(1.0, (pDb+55.0)/45.0))
	}

	return normBins, dbBins
}

// fftIterative computes an in-place Radix-2 Cooley-Tukey FFT on a power-of-2 slice.
func fftIterative(x []complex128) []complex128 {
	n := len(x)
	out := make([]complex128, n)
	copy(out, x)
	if n <= 1 {
		return out
	}

	// Bit-reversal permutation
	j := 0
	for i := 1; i < n; i++ {
		bit := n >> 1
		for ; j&bit != 0; bit >>= 1 {
			j ^= bit
		}
		j ^= bit
		if i < j {
			out[i], out[j] = out[j], out[i]
		}
	}

	// Butterfly stages
	for size := 2; size <= n; size <<= 1 {
		half := size >> 1
		angleStep := -2.0 * math.Pi / float64(size)
		wStep := cmplx.Rect(1, angleStep)
		for start := 0; start < n; start += size {
			w := complex(1, 0)
			for k := 0; k < half; k++ {
				u := out[start+k]
				t := w * out[start+k+half]
				out[start+k] = u + t
				out[start+k+half] = u - t
				w *= wStep
			}
		}
	}
	return out
}

// CalculateRawPowerSpectrumDB computes an unclipped, fftshift-ed power spectrum in dBFS
// for wideband spectrum scanning and signal detection.
func CalculateRawPowerSpectrumDB(buf []byte, numBins int) []float64 {
	if numBins < 64 {
		numBins = 2048
	}
	// Ensure power of 2
	p2 := 64
	for p2 < numBins {
		p2 <<= 1
	}
	numBins = p2

	numSamples := len(buf) / 2
	if numSamples < numBins {
		out := make([]float64, numBins)
		for i := range out {
			out[i] = -120.0
		}
		return out
	}

	var sumR, sumIm float64
	for i := 0; i < numSamples; i++ {
		sumR += (float64(buf[2*i]) - 127.5) / 127.5
		sumIm += (float64(buf[2*i+1]) - 127.5) / 127.5
	}
	meanR := sumR / float64(numSamples)
	meanIm := sumIm / float64(numSamples)

	blocks := numSamples / numBins
	if blocks > 16 {
		blocks = 16
	}

	hann := make([]float64, numBins)
	for i := 0; i < numBins; i++ {
		hann[i] = 0.5 * (1.0 - math.Cos(2.0*math.Pi*float64(i)/float64(numBins-1)))
	}

	avgPowerLinear := make([]float64, numBins)
	fftInput := make([]complex128, numBins)
	normFactor := float64(numBins)

	for b := 0; b < blocks; b++ {
		base := b * numBins
		for i := 0; i < numBins; i++ {
			idx := base + i
			r := (float64(buf[2*idx]) - 127.5) / 127.5 - meanR
			im := (float64(buf[2*idx+1]) - 127.5) / 127.5 - meanIm
			w := hann[i]
			fftInput[i] = complex(r*w, im*w)
		}

		fftOut := fftIterative(fftInput)

		half := numBins / 2
		for i := 0; i < numBins; i++ {
			shiftedIdx := (i + half) % numBins
			mag := cmplx.Abs(fftOut[shiftedIdx]) / normFactor
			avgPowerLinear[i] += mag * mag
		}
	}

	binsDB := make([]float64, numBins)
	for i := 0; i < numBins; i++ {
		meanP := avgPowerLinear[i] / float64(blocks)
		binsDB[i] = 10.0 * math.Log10(meanP+1e-12)
	}
	return binsDB
}


