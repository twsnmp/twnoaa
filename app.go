package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"twnoaa/pkg/ai"
	"twnoaa/pkg/datastore"
	"twnoaa/pkg/decoder"
	"twnoaa/pkg/dsp"
	"twnoaa/pkg/logger"
	"twnoaa/pkg/scanner"
	"twnoaa/pkg/sdr"
	"twnoaa/pkg/tracker"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

type SDRAlert struct {
	Active    bool      `json:"active"`
	FailCount int       `json:"fail_count"`
	Message   string    `json:"message"`
	UpdatedAt time.Time `json:"updated_at"`
}

type App struct {
	ctx              context.Context
	store            *datastore.Store
	tracker          *tracker.Tracker
	sdrService       *sdr.SDR
	recording        bool
	recMu            sync.Mutex
	recordedPasses   map[string]time.Time
	recPassMu        sync.Mutex
	version          string
	recentPackets    []decoder.APRSPacket
	packetMu         sync.RWMutex
	sdrAlertMu       sync.RWMutex
	sdrOpenFailCount int
	sdrOpenAlert     SDRAlert
	scanner          *scanner.Scanner
	scanMu           sync.Mutex
	scanning         bool
	scanCancel       context.CancelFunc
	manualMonitor    bool
	scanAIMu         sync.Mutex
	scanAIRunning    bool
	decoderRegistry  *decoder.Registry
	decoderMu        sync.Mutex
	decoderActive    bool
	decoderStatus    DecoderRunStatus
	decoderCancel    context.CancelFunc
	pausedDecoder    *pausedDecoderTarget
}

func NewApp(version, commit string) *App {
	_ = logger.Init("")
	st, err := datastore.NewStore()
	if err != nil {
		logger.Errorf("APP", "Failed to open datastore: %v", err)
	}

	tr := tracker.NewTracker()
	sd := sdr.NewSDR()
	decReg := decoder.NewDefaultRegistry()
	sc := scanner.NewScanner(sd, st, func(freqHz int, cfg datastore.Config) (string, string, string, string) {
		m := ai.LookupBand(freqHz, cfg.ScanRegion, cfg.ObserverLat, cfg.ObserverLon)
		return m.AllocationJA, m.AllocationEN, m.Category, m.Region
	})
	sc.SetDecoderRegistry(decReg)

	v := resolveAppVersion(version, commit)

	recent := make([]decoder.APRSPacket, 0)
	if st != nil {
		records := st.GetRecords()
		for i := len(records) - 1; i >= 0; i-- {
			for _, p := range records[i].APRSPackets {
				item := decoder.APRSPacket{
					Timestamp:   p.Timestamp,
					SourceCall:  p.SourceCall,
					DestCall:    p.DestCall,
					Path:        p.Path,
					PathDisplay: p.PathDisplay,
					PayloadType: p.PayloadType,
					HasLocation: p.HasLocation,
					Latitude:    p.Latitude,
					Longitude:   p.Longitude,
					Comment:     p.Comment,
					Message:     p.Message,
					RawPayload:  p.RawPayload,
					RawTNC:      p.RawTNC,
					RSSI:        p.RSSI,
				}
				decoder.ReParsePacket(&item)
				recent = append(recent, item)
			}
		}
		if len(recent) > 200 {
			recent = recent[len(recent)-200:]
		}
	}

	return &App{
		store:          st,
		tracker:        tr,
		sdrService:     sd,
		scanner:         sc,
		decoderRegistry: decReg,
		decoderStatus:   DecoderRunStatus{State: "idle"},
		recordedPasses:  make(map[string]time.Time),
		version:        v,
		recentPackets:  recent,
	}
}

func (a *App) addRecentPacket(pkt decoder.APRSPacket) {
	a.packetMu.Lock()
	defer a.packetMu.Unlock()
	decoder.ReParsePacket(&pkt)
	a.recentPackets = append(a.recentPackets, pkt)
	if len(a.recentPackets) > 200 {
		a.recentPackets = a.recentPackets[len(a.recentPackets)-200:]
	}
}

// GetRecentAPRSPackets returns the list of in-memory APRS packets received
func (a *App) GetRecentAPRSPackets() []decoder.APRSPacket {
	a.packetMu.Lock()
	defer a.packetMu.Unlock()
	for i := range a.recentPackets {
		decoder.ReParsePacket(&a.recentPackets[i])
	}
	res := make([]decoder.APRSPacket, len(a.recentPackets))
	copy(res, a.recentPackets)
	return res
}

// ClearRecentAPRSPackets clears the in-memory list of APRS packets
func (a *App) ClearRecentAPRSPackets() string {
	a.packetMu.Lock()
	defer a.packetMu.Unlock()
	a.recentPackets = make([]decoder.APRSPacket, 0)
	return "Packets cleared"
}

// resolveAppVersion resolves the application version string.
// If version or commit are omitted or unknown (e.g. running 'wails dev' directly),
// it attempts to extract them from build info or git.
func resolveAppVersion(version, commit string) string {
	v := strings.TrimSpace(version)
	c := strings.TrimSpace(commit)

	if strings.Contains(v, "(") && strings.Contains(v, ")") {
		return v
	}

	if c == "" || c == "unknown" {
		if bi, ok := debug.ReadBuildInfo(); ok {
			for _, s := range bi.Settings {
				if s.Key == "vcs.revision" && len(s.Value) >= 7 {
					c = s.Value[:7]
					break
				}
			}
		}
		if c == "" || c == "unknown" {
			if out, err := exec.Command("git", "rev-parse", "--short", "HEAD").Output(); err == nil {
				c = strings.TrimSpace(string(out))
			}
		}
	}

	if v == "" {
		if out, err := exec.Command("git", "describe", "--tags", "--abbrev=0").Output(); err == nil && len(strings.TrimSpace(string(out))) > 0 {
			v = strings.TrimSpace(string(out))
		} else {
			v = "v0.4.0"
		}
	}

	if c != "" && c != "unknown" {
		return fmt.Sprintf("%s(%s)", v, c)
	}
	return v
}

// GetVersion returns the embedded application version and commit string.
func (a *App) GetVersion() string {
	return a.version
}

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	logger.Infof("APP", "twnoaa application started (%s)", a.version)

	// Start periodic TLE fetch/retry scheduler
	go a.startTLERefreshScheduler()

	// Start Auto-recording scheduler loop
	go a.startAutoRecordScheduler()
	// Start Idle Spectrum Scanner scheduler loop
	go a.startIdleScannerScheduler()
}

func (a *App) startTLERefreshScheduler() {
	retryDelays := []time.Duration{1 * time.Minute, 5 * time.Minute, 15 * time.Minute}
	const refreshInterval = 6 * time.Hour

	attempt := 0
	for {
		err := a.tracker.FetchTLEs()
		st := a.tracker.GetTLEStatus()
		if a.ctx != nil {
			runtime.EventsEmit(a.ctx, "tle_updated", st)
		}

		var wait time.Duration
		if err != nil {
			logger.Warnf("TRACKER", "TLE fetch note: %v", err)
			if attempt < len(retryDelays) {
				wait = retryDelays[attempt]
				attempt++
			} else {
				wait = refreshInterval
			}
		} else {
			logger.Infof("TRACKER", "Satellite TLE data updated successfully (%d/%d operational sats)", st.UpdatedSats, st.TotalSats)
			attempt = 0
			wait = refreshInterval
		}

		timer := time.NewTimer(wait)
		select {
		case <-a.ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (a *App) shutdown(ctx context.Context) {
	logger.Infof("APP", "Application shutting down")
	a.stopScannerIfRunning("Application shutting down")
	a.stopDecoderIfRunning("Application shutting down")
	a.sdrService.StopStream()
	if a.store != nil {
		_ = a.store.Close()
	}
	logger.Close()
}

func (a *App) startAutoRecordScheduler() {
	logger.Infof("SCHEDULER", "Auto-record scheduler loop started (interval=10s)")
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-a.ctx.Done():
			logger.Infof("SCHEDULER", "Auto-record scheduler stopped")
			return
		case <-ticker.C:
			cfg := a.store.GetConfig()
			if !cfg.AutoRecord {
				continue
			}

			a.recMu.Lock()
			isRec := a.recording
			a.recMu.Unlock()

			if isRec {
				continue
			}

			states, err := a.tracker.GetCurrentStates(cfg.ObserverLat, cfg.ObserverLon, cfg.ObserverAlt)
			if err != nil {
				logger.Errorf("SCHEDULER", "Failed to get satellite states: %v", err)
				continue
			}

			now := time.Now()
			for _, sat := range states {
				// Auto-record scheduler prioritizes 137 MHz weather satellites when Bias-Tee (137 MHz SAW LNA) is enabled,
				// because the 137 MHz SAW filter blocks 145.8 MHz SSTV unless Bias-Tee / LNA is bypassed.
				if cfg.BiasTee && sat.Frequency > 140000000 {
					continue
				}

				// Filter ISS modes according to user configured ISSRecordMode
				if !isSatMatchISSRecordMode(sat.Name, cfg.ISSRecordMode) {
					continue
				}

				if sat.IsActive { // Elevation >= 5.0°
					passKey := fmt.Sprintf("%s_%s", sat.Name, now.Format("20060102_15"))
					if strings.Contains(strings.ToUpper(sat.Name), "ISS") {
						passKey = fmt.Sprintf("ISS_%s", now.Format("20060102_15"))
					}

					a.recPassMu.Lock()
					_, alreadyRecorded := a.recordedPasses[passKey]
					a.recPassMu.Unlock()

					if alreadyRecorded {
						logger.Debugf("SCHEDULER", "Pass already recorded for key %s, skipping", passKey)
						continue
					}

					remainingSec := a.tracker.GetRemainingPassDuration(sat.Name, cfg.ObserverLat, cfg.ObserverLon, cfg.ObserverAlt, 5.0)
					const minPassThresholdSec = 180.0 // Minimum 3 minutes required

					if remainingSec < minPassThresholdSec {
						logger.Infof("SCHEDULER", "Skipping auto-recording for %s: remaining duration (%.0fs) is less than minimum required (%.0fs)",
							sat.Name, remainingSec, minPassThresholdSec)
						a.recPassMu.Lock()
						a.recordedPasses[passKey] = now
						a.recPassMu.Unlock()
						continue
					}

					a.recPassMu.Lock()
					a.recordedPasses[passKey] = now
					a.recPassMu.Unlock()

					duration := cfg.AutoRecordDuration
					if duration <= 0 {
						duration = 600
					}
					// Cap duration to the remaining pass time so we don't record noise after LOS
					if int(remainingSec) < duration {
						duration = int(remainingSec)
					}

					logger.Infof("SCHEDULER", "Active pass detected! Sat: %s (Freq: %.4fMHz, Elev: %.1f°, Az: %.1f°, Remaining: %.0fs). Starting auto-recording for %ds",
						sat.Name, float64(sat.Frequency)/1e6, sat.Elevation, sat.Azimuth, remainingSec, duration)
					if a.ctx != nil {
						runtime.EventsEmit(a.ctx, "auto_record_started", map[string]interface{}{
							"sat_name":  sat.Name,
							"frequency": sat.Frequency,
							"duration":  duration,
						})
					}
					a.StartRecordingAndDecode(sat.Name, sat.Frequency, duration, cfg.TunerGain, cfg.TunerGainAuto)
					break
				}
			}
		}
	}
}

// Config API
func (a *App) GetConfig() datastore.Config {
	return a.store.GetConfig()
}

func (a *App) SaveConfig(cfg datastore.Config) string {
	if err := a.store.UpdateConfig(cfg); err != nil {
		return fmt.Sprintf("Error saving config: %v", err)
	}
	if a.sdrService != nil {
		_ = a.sdrService.SetBiasTee(cfg.BiasTee)
	}
	return "Config saved successfully"
}

func (a *App) FetchIPLocation() (*tracker.IPLocation, error) {
	loc, err := tracker.GetIPLocation()
	if err != nil {
		return nil, fmt.Errorf("Failed to fetch location: %w", err)
	}
	return loc, nil
}

func isSatMatchISSRecordMode(satName string, issRecordMode string) bool {
	if !strings.Contains(strings.ToUpper(satName), "ISS") {
		return true
	}
	if issRecordMode == "off" {
		return false
	}
	switch issRecordMode {
	case "aprs", "aprs_uhf":
		return strings.Contains(satName, "APRS UHF")
	case "aprs_vhf":
		return strings.Contains(satName, "APRS VHF")
	case "voice":
		return strings.Contains(satName, "Voice")
	case "sstv_vhf":
		return strings.Contains(satName, "SSTV VHF")
	case "sstv_uhf":
		return strings.Contains(satName, "SSTV UHF")
	default:
		return strings.Contains(satName, "APRS UHF")
	}
}

// Pass Tracker API
func (a *App) GetSatelliteStates() ([]*tracker.SatelliteState, error) {
	cfg := a.store.GetConfig()
	states, err := a.tracker.GetCurrentStates(cfg.ObserverLat, cfg.ObserverLon, cfg.ObserverAlt)
	if err != nil {
		return nil, err
	}
	filtered := make([]*tracker.SatelliteState, 0, len(states))
	for _, s := range states {
		if isSatMatchISSRecordMode(s.Name, cfg.ISSRecordMode) {
			filtered = append(filtered, s)
		}
	}
	return filtered, nil
}

func (a *App) GetUpcomingPasses(hours int) ([]*tracker.PassDetail, error) {
	if hours <= 0 {
		hours = 24
	}
	cfg := a.store.GetConfig()
	passes, err := a.tracker.GetUpcomingPasses(cfg.ObserverLat, cfg.ObserverLon, cfg.ObserverAlt, hours)
	if err != nil {
		return nil, err
	}
	filtered := make([]*tracker.PassDetail, 0, len(passes))
	for _, p := range passes {
		if isSatMatchISSRecordMode(p.SatName, cfg.ISSRecordMode) {
			filtered = append(filtered, p)
		}
	}
	return filtered, nil
}

func (a *App) GetTLEStatus() tracker.TLEStatus {
	return a.tracker.GetTLEStatus()
}

func (a *App) RefreshTLEs() string {
	err := a.tracker.FetchTLEs()
	st := a.tracker.GetTLEStatus()
	if a.ctx != nil {
		runtime.EventsEmit(a.ctx, "tle_updated", st)
	}
	if err != nil {
		logger.Warnf("TRACKER", "Manual TLE refresh note: %v", err)
		return fmt.Sprintf("TLE refresh note: %v", err)
	}
	logger.Infof("TRACKER", "Manual TLE refresh succeeded (%d/%d operational sats)", st.UpdatedSats, st.TotalSats)
	return "TLE updated successfully"
}

// SDR Receiver API
func (a *App) GetSDRDeviceInfo() sdr.DeviceInfo {
	return sdr.GetDeviceInfo()
}

func (a *App) GetSDRAlert() SDRAlert {
	a.sdrAlertMu.RLock()
	defer a.sdrAlertMu.RUnlock()
	return a.sdrOpenAlert
}

func (a *App) ClearSDRAlert() {
	a.sdrAlertMu.Lock()
	a.sdrOpenFailCount = 0
	wasActive := a.sdrOpenAlert.Active
	a.sdrOpenAlert = SDRAlert{Active: false}
	a.sdrAlertMu.Unlock()

	if wasActive && a.ctx != nil {
		runtime.EventsEmit(a.ctx, "sdr_alert", SDRAlert{Active: false})
	}
}

func (a *App) recordSDROpenFailure(err error) {
	a.sdrAlertMu.Lock()
	a.sdrOpenFailCount++
	a.sdrOpenAlert = SDRAlert{
		Active:    true,
		FailCount: a.sdrOpenFailCount,
		Message:   err.Error(),
		UpdatedAt: time.Now(),
	}
	alert := a.sdrOpenAlert
	a.sdrAlertMu.Unlock()

	if a.ctx != nil {
		runtime.EventsEmit(a.ctx, "sdr_alert", alert)
	}
}

func (a *App) clearSDROpenFailure() {
	a.ClearSDRAlert()
}

func (a *App) StartSDR(freq, sampleRate, gain int, autoGain, forceSim bool) string {
	a.stopScannerIfRunning("Manual SDR monitor started")
	a.scanMu.Lock()
	a.manualMonitor = true
	a.scanMu.Unlock()

	cfg := a.store.GetConfig()
	err := a.sdrService.StartStream(freq, sampleRate, gain, autoGain, cfg.BiasTee, forceSim)
	if err != nil {
		if !forceSim {
			a.recordSDROpenFailure(err)
		}
		return fmt.Sprintf("Failed to start SDR: %v", err)
	}
	if !forceSim {
		a.clearSDROpenFailure()
	}

	// Stream waterfall data to frontend with throttling and skipping during recording
	go func() {
		sub := a.sdrService.Subscribe()
		defer a.sdrService.Unsubscribe(sub)

		lastEmitTime := time.Now()
		const spectrumInterval = 100 * time.Millisecond // Limit spectrum updates to max 10 FPS

		for buf := range sub {
			// Skip spectrum calculation and emitting while recording (auto or manual)
			a.recMu.Lock()
			isRec := a.recording
			a.recMu.Unlock()

			if isRec {
				continue
			}

			if a.ctx != nil && time.Since(lastEmitTime) >= spectrumInterval {
				lastEmitTime = time.Now()
				spectrum := dsp.CalculatePowerSpectrum(buf, 128)
				runtime.EventsEmit(a.ctx, "sdr_spectrum", spectrum)
			}
		}
	}()

	return "SDR stream started"
}

func (a *App) SetSDRCenterFreq(freq int) string {
	err := a.sdrService.SetCenterFreq(freq)
	if err != nil {
		return fmt.Sprintf("Failed to set SDR frequency: %v", err)
	}
	return "SDR frequency updated"
}

func (a *App) SetSDRGain(gain int, autoGain bool) string {
	err := a.sdrService.SetGain(gain, autoGain)
	if err != nil {
		return fmt.Sprintf("Failed to set SDR gain: %v", err)
	}
	return "SDR gain updated"
}

func (a *App) SetSDRBiasTee(enable bool) string {
	err := a.sdrService.SetBiasTee(enable)
	if err != nil {
		return fmt.Sprintf("Failed to set SDR Bias-Tee: %v", err)
	}
	cfg := a.store.GetConfig()
	cfg.BiasTee = enable
	_ = a.store.UpdateConfig(cfg)
	return "SDR Bias-Tee updated"
}

func (a *App) StopSDR() string {
	a.scanMu.Lock()
	a.manualMonitor = false
	a.scanMu.Unlock()
	a.sdrService.StopStream()
	return "SDR stream stopped"
}

// Recording & Decoder API
func (a *App) IsRecording() bool {
	a.recMu.Lock()
	defer a.recMu.Unlock()
	return a.recording
}

func (a *App) StartRecordingAndDecode(satName string, freq int, durationSec int, gain int, autoGain bool) error {
	a.recMu.Lock()
	if a.recording {
		a.recMu.Unlock()
		logger.Warnf("RECORDING", "Recording request ignored: recording already in progress")
		return fmt.Errorf("recording is already in progress")
	}
	a.recording = true
	a.recMu.Unlock()

	a.stopScannerIfRunning("Satellite recording started")

	go func() {
		cfg := a.store.GetConfig()
		wasStreaming := a.sdrService.IsStreaming()

		defer func() {
			a.recMu.Lock()
			a.recording = false
			a.recMu.Unlock()

			// If SDR was not streaming before recording, stop it now
			if !wasStreaming {
				a.sdrService.StopStream()
			}

			if a.ctx != nil {
				runtime.EventsEmit(a.ctx, "auto_record_ended", map[string]interface{}{
					"sat_name": satName,
				})
			}
		}()

		if !wasStreaming {
			if err := a.sdrService.StartStream(freq, cfg.SampleRate, gain, autoGain, cfg.BiasTee, cfg.SimulationMode); err != nil {
				logger.Errorf("RECORDING", "Aborting recording for %s: failed to open SDR: %v", satName, err)
				if !cfg.SimulationMode {
					a.recordSDROpenFailure(err)
				}
				if a.ctx != nil {
					runtime.EventsEmit(a.ctx, "decode_error", fmt.Sprintf("SDR open failed: %v", err))
				}
				return
			}
			if !cfg.SimulationMode {
				a.clearSDROpenFailure()
			}
		} else {
			_ = a.sdrService.SetCenterFreq(freq)
			_ = a.sdrService.SetGain(gain, autoGain)
		}

		sub := a.sdrService.Subscribe()
		defer a.sdrService.Unsubscribe(sub)

		dspEngine := dsp.NewDSP(cfg.SampleRate, 20800)
		var pcmSamples []float64

		gainDisplay := fmt.Sprintf("%.1fdB", float64(gain)/10.0)
		if autoGain {
			gainDisplay = "AUTO (AGC)"
		}
		logger.Infof("RECORDING", "Recording started: sat=%s, freq=%.4fMHz, duration=%ds, sample_rate=%dHz, tuner_gain=%s, save_raw_iq=%v", satName, float64(freq)/1e6, durationSec, cfg.SampleRate, gainDisplay, cfg.SaveRawIQ)

		// Mode classification
		upperSat := strings.ToUpper(satName)
		isAPRSSat := strings.Contains(upperSat, "APRS") || freq == 145825000 || freq == 437825000
		isVoiceSat := strings.Contains(upperSat, "VOICE") || strings.Contains(upperSat, "REPEATER") || freq == 437800000 || freq == 145990000
		isLRPTSat := (strings.HasPrefix(upperSat, "METEOR") || strings.Contains(upperSat, "LRPT")) && !a.sdrService.IsSimulation()
		isSSTVSat := !isAPRSSat && !isVoiceSat && !isLRPTSat && (freq == 145800000 || freq == 437550000 || strings.Contains(upperSat, "SSTV") || strings.Contains(upperSat, "SONATE") || freq >= 144000000)

		dspEngine.SetNarrowband(isAPRSSat || isVoiceSat || isSSTVSat)
		if isSSTVSat {
			dspEngine.SetNarrowbandShift(0)
		}

		var aprsDec *decoder.APRSDecoder
		var capturedPackets []datastore.APRSPacket
		if isAPRSSat {
			aprsDec = decoder.NewAPRSDecoder(20800)
		}

		// Raw IQ file stream writer (when SaveRawIQ is enabled, or temporarily for METEOR-M LRPT decoding)
		saveRaw := cfg.SaveRawIQ || isLRPTSat
		baseName := fmt.Sprintf("%s_%s", satName, time.Now().Format("20060102_150405"))
		rawIQDir := cfg.DataDir + "/raw_iq"
		rawIQPath := ""
		var rawIQFile *os.File
		var rawIQWriter *bufio.Writer
		if saveRaw {
			_ = os.MkdirAll(rawIQDir, 0755)
			rawIQPath = fmt.Sprintf("%s/%s_raw.iq", rawIQDir, baseName)
			f, err := os.Create(rawIQPath)
			if err != nil {
				logger.Warnf("RECORDING", "Failed to create raw IQ file %s: %v", rawIQPath, err)
				rawIQPath = ""
			} else {
				rawIQFile = f
				rawIQWriter = bufio.NewWriterSize(f, 1024*1024)
				defer func() {
					if rawIQWriter != nil {
						_ = rawIQWriter.Flush()
					}
					if rawIQFile != nil {
						_ = rawIQFile.Close()
					}
				}()
			}
		}

		var totalRssi float64
		var rssiCount int
		peakRssi := -100.0
		minRssi := 0.0

		var signalHistory []datastore.SignalPoint
		lastSampleTime := time.Now()

		startTime := time.Now()
		lastLogTime := time.Now()
		timeout := time.After(time.Duration(durationSec) * time.Second)

		for {
			select {
			case <-timeout:
				goto DONE
			case buf, ok := <-sub:
				if !ok {
					goto DONE
				}
				if rawIQWriter != nil {
					_, _ = rawIQWriter.Write(buf)
				}

				rssi := dsp.CalculateRSSI(buf)
				totalRssi += rssi
				rssiCount++
				if rssi > peakRssi {
					peakRssi = rssi
				}
				if minRssi == 0.0 || rssi < minRssi {
					minRssi = rssi
				}

				// Sample signal and noise every 0.5 seconds
				if time.Since(lastSampleTime) >= 500*time.Millisecond {
					lastSampleTime = time.Now()
					sig, noise, snr := dsp.CalculateSignalAndNoise(buf)
					elapsedSec := time.Since(startTime).Seconds()
					signalHistory = append(signalHistory, datastore.SignalPoint{
						TimeSec: math.Round(elapsedSec*10) / 10,
						Signal:  math.Round(sig*10) / 10,
						Noise:   math.Round(noise*10) / 10,
						SNR:     math.Round(snr*10) / 10,
					})
				}

				if time.Since(lastLogTime) >= 60*time.Second {
					elapsed := int(time.Since(startTime).Seconds())
					logger.Infof("RECORDING", "[%s] Progress: %ds / %ds | Current RSSI: %.1f dBFS | Peak RSSI: %.1f dBFS", satName, elapsed, durationSec, rssi, peakRssi)
					lastLogTime = time.Now()
				}

				iqComplex := dsp.ConvertIQToComplex(buf)
				audio := dspEngine.DemodulateFM(iqComplex)
				pcmSamples = append(pcmSamples, audio...)

				// Real-time APRS packet decoding
				if isAPRSSat && aprsDec != nil {
					aprsDec.SetCurrentRSSI(rssi)
					pkts := aprsDec.DecodeSamples(audio)
					for _, p := range pkts {
						dsPkt := datastore.APRSPacket{
							Timestamp:   p.Timestamp,
							SourceCall:  p.SourceCall,
							DestCall:    p.DestCall,
							Path:        p.Path,
							PathDisplay: p.PathDisplay,
							PayloadType: p.PayloadType,
							HasLocation: p.HasLocation,
							Latitude:    p.Latitude,
							Longitude:   p.Longitude,
							Comment:     p.Comment,
							Message:     p.Message,
							RawPayload:  p.RawPayload,
							RawTNC:      p.RawTNC,
							RSSI:        p.RSSI,
						}
						capturedPackets = append(capturedPackets, dsPkt)
						a.addRecentPacket(*p)
						if a.ctx != nil {
							runtime.EventsEmit(a.ctx, "aprs_packet", p)
						}
					}
				}
			}
		}

	DONE:
		a.sdrService.Unsubscribe(sub)
		if rawIQWriter != nil {
			_ = rawIQWriter.Flush()
			rawIQWriter = nil
		}
		if rawIQFile != nil {
			_ = rawIQFile.Close()
			rawIQFile = nil
		}
		a.recMu.Lock()
		a.recording = false
		a.recMu.Unlock()

		avgRssi := -100.0
		if rssiCount > 0 {
			avgRssi = totalRssi / float64(rssiCount)
		}
		logger.Infof("RECORDING", "Recording finished for %s: duration=%.1fs, pcm_samples=%d, avg_rssi=%.1f dBFS, peak_rssi=%.1f dBFS, min_rssi=%.1f dBFS, signal_samples=%d, raw_iq=%s", satName, time.Since(startTime).Seconds(), len(pcmSamples), avgRssi, peakRssi, minRssi, len(signalHistory), rawIQPath)

		var res *decoder.DecodeResult
		var err error

		if isVoiceSat {
			// FM Voice mode: pure audio recording without satellite image decoding
			res = &decoder.DecodeResult{
				DecodeMode: "VOICE",
			}
			logger.Infof("RECORDING", "FM Voice mode recorded (%d audio samples)", len(pcmSamples))
		} else if isAPRSSat {
			// APRS Packet mode: packets captured during pass
			res = &decoder.DecodeResult{
				DecodeMode: "APRS",
			}
			logger.Infof("RECORDING", "APRS mode finished: %d packets captured", len(capturedPackets))
		} else if isSSTVSat {
			res, err = decoder.DecodeSSTV(pcmSamples, 20800, cfg.DataDir+"/images", baseName)
		} else if isLRPTSat && rawIQPath != "" {
			res, err = decoder.DecodeLRPT(rawIQPath, cfg.SampleRate, cfg.DataDir+"/images", baseName)
			rawIQPath = finalizeLRPTRawIQ(rawIQPath, cfg.SaveRawIQ)
		} else {
			res, err = decoder.DecodeAPT(pcmSamples, 20800, cfg.DataDir+"/images", baseName)
		}
		if err != nil {
			logger.Errorf("RECORDING", "Decode failed for %s: %v", satName, err)
			if a.ctx != nil {
				runtime.EventsEmit(a.ctx, "decode_error", err.Error())
			}
			return
		}

		// Save intermediate demodulated audio WAV file
		audioDir := cfg.DataDir + "/audio"
		_ = os.MkdirAll(audioDir, 0755)
		wavPath := fmt.Sprintf("%s/%s_audio.wav", audioDir, baseName)
		int16Audio := dsp.ConvertFloatToINT16(pcmSamples)
		if err := dsp.SaveWAV(wavPath, 20800, int16Audio); err != nil {
			logger.Warnf("RECORDING", "Failed to save intermediate audio WAV file: %v", err)
			wavPath = ""
		} else {
			logger.Infof("RECORDING", "Intermediate audio WAV saved successfully: %s", wavPath)
		}

		voiceWavPath := ""
		if isVoiceSat && len(pcmSamples) > 0 {
			voiceWavPath = buildEnhancedVoiceWAV(pcmSamples, audioDir, baseName)
		}

		maxElev, maxElevAz := a.getSatMaxElevationInfo(satName, cfg, startTime)

		fullImgPath := ""
		chanAPath := ""
		chanBPath := ""
		decodeMode := "UNKNOWN"
		dayFraction := 0.0

		if res != nil {
			fullImgPath = res.FullImagePath
			chanAPath = res.ChanAPath
			chanBPath = res.ChanBPath
			decodeMode = res.DecodeMode
			dayFraction = res.DayFraction
		}

		// Create record
		record := &datastore.PassRecord{
			ID:             baseName,
			SatName:        satName,
			Frequency:      freq,
			Timestamp:      time.Now(),
			ObserverLat:    cfg.ObserverLat,
			ObserverLon:    cfg.ObserverLon,
			MaxElevation:   maxElev,
			MaxElevationAz: maxElevAz,
			AvgRSSI:        avgRssi,
			PeakRSSI:       peakRssi,
			Gain:           gain,
			GainAuto:       autoGain,
			ImagePath:      fullImgPath,
			ChannelA:       chanAPath,
			ChannelB:       chanBPath,
			AudioPath:      wavPath,
			VoiceAudioPath: voiceWavPath,
			RawIQPath:      rawIQPath,
			DecodeMode:     decodeMode,
			DayFraction:    dayFraction,
			SignalHistory:  signalHistory,
			APRSPackets:    capturedPackets,
		}

		_ = a.store.AddRecord(record)
		logger.Infof("RECORDING", "Pass record saved successfully: ID=%s, MaxElev=%.1f°, MaxElevAz=%.1f°, Image=%s", record.ID, record.MaxElevation, record.MaxElevationAz, record.ImagePath)

		if a.ctx != nil {
			runtime.EventsEmit(a.ctx, "decode_complete", record)
		}

		// Auto AI analysis if enabled (for records with a decoded image, FM voice audio, or APRS packets)
		if cfg.AutoAnalyze && (record.ImagePath != "" || (record.DecodeMode == "VOICE" && (record.VoiceAudioPath != "" || record.AudioPath != "")) || len(record.APRSPackets) > 0) {
			logger.Infof("RECORDING", "Triggering auto AI analysis for record %s", record.ID)
			a.RunAIAnalysis(record.ID, "ja")
		}
	}()

	return nil
}

// finalizeLRPTRawIQ removes the temporary LRPT raw IQ file when SaveRawIQ is disabled
// and returns the final rawIQPath to store on the pass record.
func finalizeLRPTRawIQ(rawIQPath string, saveRawIQ bool) string {
	if rawIQPath == "" || saveRawIQ {
		return rawIQPath
	}
	if err := os.Remove(rawIQPath); err != nil && !os.IsNotExist(err) {
		logger.Warnf("RECORDING", "Failed to remove temporary LRPT raw IQ file %s: %v", rawIQPath, err)
	} else if err == nil {
		logger.Infof("RECORDING", "Removed temporary LRPT raw IQ file (save_raw_iq=false): %s", rawIQPath)
	}
	return ""
}

func (a *App) getSatMaxElevationInfo(satName string, cfg datastore.Config, recStartTime time.Time) (float64, float64) {
	// Search in a window from 20 minutes before recStartTime to 40 minutes after
	passes, err := a.tracker.GetPassesInWindow(cfg.ObserverLat, cfg.ObserverLon, cfg.ObserverAlt, recStartTime.Add(-20*time.Minute), recStartTime.Add(40*time.Minute))
	if err == nil {
		for _, p := range passes {
			if p.SatName == satName {
				return p.MaxElev, p.MaxElevAz
			}
		}
	}
	states, err := a.tracker.GetCurrentStates(cfg.ObserverLat, cfg.ObserverLon, cfg.ObserverAlt)
	if err == nil {
		for _, s := range states {
			if s.Name == satName && s.Elevation > 0 {
				return s.Elevation, s.Azimuth
			}
		}
	}
	return 0.0, 0.0
}

func (a *App) GetPassRecords() []*datastore.PassRecord {
	return a.store.GetRecords()
}

func buildEnhancedVoiceWAV(pcmSamples []float64, audioDir, baseName string) string {
	_ = os.MkdirAll(audioDir, 0755)
	voicePath := fmt.Sprintf("%s/%s_voice_clean.wav", audioDir, baseName)
	enhanced, extracted := dsp.ProcessFMVoice(pcmSamples, 20800)
	if err := dsp.SaveWAV(voicePath, 20800, dsp.ConvertFloatToINT16(enhanced)); err != nil {
		logger.Warnf("RECORDING", "Failed to save enhanced voice WAV file: %v", err)
		return ""
	}
	logger.Infof("RECORDING", "Enhanced FM voice WAV saved: %s (extracted_active=%v)", voicePath, extracted)
	return voicePath
}

// EnhanceVoiceRecord generates an extracted and speech-enhanced WAV file for an existing VOICE pass record.
func (a *App) EnhanceVoiceRecord(recordID string) string {
	records := a.store.GetRecords()
	var target *datastore.PassRecord
	for _, r := range records {
		if r.ID == recordID {
			target = r
			break
		}
	}
	if target == nil {
		return "Error: Record not found"
	}
	if target.AudioPath == "" {
		return "Error: No audio file for this record"
	}
	if _, err := os.Stat(target.AudioPath); os.IsNotExist(err) {
		return "Error: Audio file does not exist on disk"
	}

	cfg := a.store.GetConfig()
	audioDir := filepath.Join(cfg.DataDir, "audio")
	_ = os.MkdirAll(audioDir, 0755)
	voicePath := filepath.Join(audioDir, target.ID+"_voice_clean.wav")
	extracted, err := dsp.ProcessFMVoiceWAV(target.AudioPath, voicePath)
	if err != nil {
		return fmt.Sprintf("Error: Failed to enhance voice audio: %v", err)
	}

	target.VoiceAudioPath = voicePath
	_ = a.store.UpdateRecord(target)
	if a.ctx != nil {
		runtime.EventsEmit(a.ctx, "decode_complete", target)
	}
	logger.Infof("APP", "Enhanced voice record %s -> %s (extracted_active=%v)", target.ID, voicePath, extracted)
	return voicePath
}

func (a *App) RunAIAnalysis(recordID string, lang string) string {
	records := a.store.GetRecords()
	var target *datastore.PassRecord
	for _, r := range records {
		if r.ID == recordID {
			target = r
			break
		}
	}

	if target == nil {
		return "Error: Record not found"
	}

	isVoice := target.DecodeMode == "VOICE"
	isAPRS := target.DecodeMode == "APRS" || (target.ImagePath == "" && !isVoice && len(target.APRSPackets) > 0)
	var audioPath string
	if isVoice {
		audioPath = target.VoiceAudioPath
		if audioPath == "" && target.AudioPath != "" {
			if _, err := os.Stat(target.AudioPath); err == nil {
				cfg := a.store.GetConfig()
				audioDir := filepath.Join(cfg.DataDir, "audio")
				_ = os.MkdirAll(audioDir, 0755)
				candidate := filepath.Join(audioDir, target.ID+"_voice_clean.wav")
				if _, err := dsp.ProcessFMVoiceWAV(target.AudioPath, candidate); err == nil {
					target.VoiceAudioPath = candidate
					_ = a.store.UpdateRecord(target)
					audioPath = candidate
				} else {
					audioPath = target.AudioPath
				}
			}
		}
		if audioPath == "" {
			return "Error: No audio path for this voice record"
		}
		if _, err := os.Stat(audioPath); os.IsNotExist(err) {
			return "Error: Audio file does not exist on disk"
		}
	} else if isAPRS {
		if len(target.APRSPackets) == 0 {
			return "Error: No APRS packets for this record"
		}
	} else {
		if target.ImagePath == "" {
			return "Error: No image path for this record"
		}
		if _, err := os.Stat(target.ImagePath); os.IsNotExist(err) {
			return "Error: Image file does not exist on disk"
		}
	}

	if lang == "" {
		lang = "ja"
	}

	cfg := a.store.GetConfig()
	req := ai.AnalysisRequest{
		SatelliteName:  target.SatName,
		FrequencyMHz:   float64(target.Frequency) / 1e6,
		TimestampStr:   target.Timestamp.Format("2006-01-02 15:04:05 (JST)"),
		ObserverCity:   cfg.ObserverCity,
		ObserverLat:    target.ObserverLat,
		ObserverLon:    target.ObserverLon,
		MaxElevation:   target.MaxElevation,
		MaxElevationAz: target.MaxElevationAz,
		ImagePath:      filepath.Clean(target.ImagePath),
		AudioPath:      filepath.Clean(audioPath),
		Lang:           lang,
	}

	go func() {
		var analysis string
		var err error
		if isVoice {
			analysis, err = ai.AnalyzeVoiceAudio(a.ctx, cfg, req)
		} else if isAPRS {
			analysis, err = ai.AnalyzeAPRSPackets(a.ctx, cfg, req, target.APRSPackets)
		} else {
			analysis, err = ai.AnalyzeSatelliteImage(a.ctx, cfg, req)
		}
		if err != nil {
			if a.ctx != nil {
				runtime.EventsEmit(a.ctx, "ai_error", err.Error())
			}
			return
		}

		target.AIAnalysis = analysis
		target.AnalysisDate = time.Now()
		_ = a.store.UpdateRecord(target)

		if a.ctx != nil {
			runtime.EventsEmit(a.ctx, "ai_complete", target)
		}
	}()

	return "AI analysis started in background"
}

// ExplainAPRSPacket runs AI explanation for a single decoded APRS packet.
func (a *App) ExplainAPRSPacket(pkt datastore.APRSPacket, lang string) (string, error) {
	if lang == "" {
		lang = "ja"
	}
	cfg := a.store.GetConfig()
	ctx := a.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	return ai.AnalyzeAPRSPacket(ctx, cfg, pkt, lang)
}

func (a *App) GetImageBase64(imagePath string) string {
	if imagePath == "" {
		return ""
	}
	data, err := os.ReadFile(imagePath)
	if err != nil {
		return ""
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(data)
}

func (a *App) GetAudioBase64(audioPath string) string {
	if audioPath == "" {
		return ""
	}
	data, err := os.ReadFile(audioPath)
	if err != nil {
		logger.Warnf("APP", "Failed to read audio file %s: %v", audioPath, err)
		return ""
	}
	return "data:audio/wav;base64," + base64.StdEncoding.EncodeToString(data)
}

// SelectWAVFile opens a file dialog to select a WAV file and returns its path
func (a *App) SelectWAVFile() string {
	if a.ctx == nil {
		return ""
	}

	selectedPath, err := runtime.OpenFileDialog(a.ctx, runtime.OpenDialogOptions{
		Title: "Select WAV Audio File",
		Filters: []runtime.FileFilter{
			{
				DisplayName: "WAV Audio (*.wav)",
				Pattern:     "*.wav",
			},
		},
	})
	if err != nil {
		logger.Warnf("APP", "Error selecting WAV file: %v", err)
		return ""
	}

	return selectedPath
}

type RawStorageInfo struct {
	TotalSizeBytes     int64  `json:"total_size_bytes"`
	TotalSizeFormatted string `json:"total_size_formatted"`
	FileCount          int    `json:"file_count"`
	RawIQDir           string `json:"raw_iq_dir"`
}

func formatBytes(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.2f %cB", float64(b)/float64(div), "KMGTPE"[exp])
}

func (a *App) DeletePassRecord(recordID string) string {
	records := a.store.GetRecords()
	for _, r := range records {
		if r.ID == recordID {
			if r.ImagePath != "" {
				_ = os.Remove(r.ImagePath)
			}
			if r.ChannelA != "" {
				_ = os.Remove(r.ChannelA)
			}
			if r.ChannelB != "" {
				_ = os.Remove(r.ChannelB)
			}
			if r.AudioPath != "" {
				_ = os.Remove(r.AudioPath)
			}
			if r.RawIQPath != "" {
				_ = os.Remove(r.RawIQPath)
			}
			break
		}
	}
	if err := a.store.DeleteRecord(recordID); err != nil {
		return fmt.Sprintf("Error deleting record: %v", err)
	}
	return "Record deleted successfully"
}

func (a *App) DeletePassRecords(recordIDs []string) string {
	if len(recordIDs) == 0 {
		return "No records specified"
	}
	idMap := make(map[string]bool, len(recordIDs))
	for _, id := range recordIDs {
		idMap[id] = true
	}

	records := a.store.GetRecords()
	for _, r := range records {
		if idMap[r.ID] {
			if r.ImagePath != "" {
				_ = os.Remove(r.ImagePath)
			}
			if r.ChannelA != "" {
				_ = os.Remove(r.ChannelA)
			}
			if r.ChannelB != "" {
				_ = os.Remove(r.ChannelB)
			}
			if r.AudioPath != "" {
				_ = os.Remove(r.AudioPath)
			}
			if r.RawIQPath != "" {
				_ = os.Remove(r.RawIQPath)
			}
		}
	}
	if err := a.store.DeleteRecords(recordIDs); err != nil {
		return fmt.Sprintf("Error deleting records: %v", err)
	}
	return "Records deleted successfully"
}

// DeletePassRawIQ deletes only the raw IQ file associated with a record, keeping image and audio
func (a *App) DeletePassRawIQ(recordID string) string {
	records := a.store.GetRecords()
	for _, r := range records {
		if r.ID == recordID {
			if r.RawIQPath != "" {
				_ = os.Remove(r.RawIQPath)
				r.RawIQPath = ""
				if err := a.store.UpdateRecord(r); err != nil {
					return fmt.Sprintf("Error updating record: %v", err)
				}
				logger.Infof("DATASTORE", "Deleted raw IQ data for record ID %s", recordID)
				return "Raw IQ data deleted successfully"
			}
			return "No raw IQ data associated with this record"
		}
	}
	return "Record not found"
}

// DeletePassesRawIQ deletes raw IQ files for multiple records
func (a *App) DeletePassesRawIQ(recordIDs []string) string {
	if len(recordIDs) == 0 {
		return "No records specified"
	}
	idMap := make(map[string]bool, len(recordIDs))
	for _, id := range recordIDs {
		idMap[id] = true
	}

	records := a.store.GetRecords()
	deletedCount := 0
	for _, r := range records {
		if idMap[r.ID] && r.RawIQPath != "" {
			_ = os.Remove(r.RawIQPath)
			r.RawIQPath = ""
			if err := a.store.UpdateRecord(r); err == nil {
				deletedCount++
			}
		}
	}
	logger.Infof("DATASTORE", "Batch deleted raw IQ data for %d records", deletedCount)
	return fmt.Sprintf("Deleted raw IQ data for %d records", deletedCount)
}

// GetRawDataStorageInfo returns storage usage stats for raw IQ files
func (a *App) GetRawDataStorageInfo() (*RawStorageInfo, error) {
	cfg := a.store.GetConfig()
	rawDir := cfg.DataDir + "/raw_iq"

	info := &RawStorageInfo{
		RawIQDir:           rawDir,
		TotalSizeBytes:     0,
		TotalSizeFormatted: "0 B",
		FileCount:          0,
	}

	entries, err := os.ReadDir(rawDir)
	if err != nil {
		if os.IsNotExist(err) {
			return info, nil
		}
		return nil, fmt.Errorf("failed to read raw IQ directory: %w", err)
	}

	for _, entry := range entries {
		if !entry.IsDir() && (strings.HasSuffix(entry.Name(), ".iq") || strings.HasSuffix(entry.Name(), ".raw")) {
			fi, err := entry.Info()
			if err == nil {
				info.TotalSizeBytes += fi.Size()
				info.FileCount++
			}
		}
	}

	info.TotalSizeFormatted = formatBytes(info.TotalSizeBytes)
	return info, nil
}

// DeleteAllRawData removes all raw IQ files in storage and clears raw_iq_path on all records
func (a *App) DeleteAllRawData() string {
	cfg := a.store.GetConfig()
	rawDir := cfg.DataDir + "/raw_iq"

	deletedFiles := 0
	entries, err := os.ReadDir(rawDir)
	if err == nil {
		for _, entry := range entries {
			if !entry.IsDir() && (strings.HasSuffix(entry.Name(), ".iq") || strings.HasSuffix(entry.Name(), ".raw")) {
				filePath := filepath.Join(rawDir, entry.Name())
				if err := os.Remove(filePath); err == nil {
					deletedFiles++
				}
			}
		}
	}

	records := a.store.GetRecords()
	updatedRecords := 0
	for _, r := range records {
		if r.RawIQPath != "" {
			_ = os.Remove(r.RawIQPath)
			r.RawIQPath = ""
			if err := a.store.UpdateRecord(r); err == nil {
				updatedRecords++
			}
		}
	}

	logger.Infof("DATASTORE", "Purged all raw IQ data: deleted %d files, cleared %d records", deletedFiles, updatedRecords)
	return fmt.Sprintf("All raw IQ data deleted (%d files removed)", deletedFiles)
}


// SelectAndDecodeWAV opens a file dialog to select a WAV file and decode it
func (a *App) SelectAndDecodeWAV() string {
	if a.ctx == nil {
		return "Error: App context not initialized"
	}

	selectedPath, err := runtime.OpenFileDialog(a.ctx, runtime.OpenDialogOptions{
		Title: "Select NOAA APT WAV Audio File",
		Filters: []runtime.FileFilter{
			{
				DisplayName: "WAV Audio (*.wav)",
				Pattern:     "*.wav",
			},
		},
	})
	if err != nil {
		return fmt.Sprintf("Error selecting file: %v", err)
	}

	if selectedPath == "" {
		return "No file selected"
	}

	return a.DecodeWAVFile(selectedPath)
}

// DecodeWAVFile decodes a specified WAV audio file and creates a PassRecord
func (a *App) DecodeWAVFile(wavPath string) string {
	if _, err := os.Stat(wavPath); os.IsNotExist(err) {
		return fmt.Sprintf("Error: File %s does not exist", wavPath)
	}

	cfg := a.store.GetConfig()
	satName := "WAV_Test"

	base := filepath.Base(wavPath)
	ext := filepath.Ext(base)
	nameWithoutExt := base[:len(base)-len(ext)]
	if len(nameWithoutExt) > 0 {
		satName = fmt.Sprintf("WAV_%s", nameWithoutExt)
	}

	baseName := fmt.Sprintf("%s_%s", satName, time.Now().Format("20060102_150405"))
	outDir := cfg.DataDir + "/images"

	logger.Infof("APP", "Starting WAV test decode: file=%s, baseName=%s", wavPath, baseName)

	go func() {
		upperBase := strings.ToUpper(base)
		var res *decoder.DecodeResult
		var err error
		freq := 137100000
		var aprsPackets []datastore.APRSPacket

		if strings.Contains(upperBase, "APRS") {
			if strings.Contains(upperBase, "VHF") || strings.Contains(upperBase, "145") {
				freq = 145825000
			} else {
				freq = 437825000
			}
			pkts, decErr := decoder.DecodeAPRSWAVFile(wavPath)
			err = decErr
			res = &decoder.DecodeResult{DecodeMode: "APRS"}
			for _, p := range pkts {
				dsPkt := datastore.APRSPacket{
					Timestamp:   p.Timestamp,
					SourceCall:  p.SourceCall,
					DestCall:    p.DestCall,
					Path:        p.Path,
					PathDisplay: p.PathDisplay,
					PayloadType: p.PayloadType,
					HasLocation: p.HasLocation,
					Latitude:    p.Latitude,
					Longitude:   p.Longitude,
					Comment:     p.Comment,
					Message:     p.Message,
					RawPayload:  p.RawPayload,
					RawTNC:      p.RawTNC,
					RSSI:        p.RSSI,
				}
				aprsPackets = append(aprsPackets, dsPkt)
				a.addRecentPacket(*p)
				if a.ctx != nil {
					runtime.EventsEmit(a.ctx, "aprs_packet", p)
				}
			}
		} else if strings.Contains(upperBase, "VOICE") || strings.Contains(upperBase, "REPEATER") {
			freq = 437800000
			res = &decoder.DecodeResult{DecodeMode: "VOICE"}
		} else if strings.Contains(upperBase, "ISS") || strings.Contains(upperBase, "SONATE") || strings.Contains(upperBase, "SSTV") || strings.Contains(upperBase, "PD120") || strings.Contains(upperBase, "ROBOT") || strings.Contains(upperBase, "MARTIN") {
			if strings.Contains(upperBase, "UHF") || strings.Contains(upperBase, "437") {
				freq = 437550000
			} else if strings.Contains(upperBase, "SONATE") {
				freq = 145880000
			} else {
				freq = 145800000
			}
			res, err = decoder.DecodeSSTVWAVFile(wavPath, outDir, baseName)
		} else {
			res, err = decoder.DecodeWAVFile(wavPath, outDir, baseName)
		}
		if err != nil {
			logger.Errorf("APP", "WAV decode failed: %v", err)
			if a.ctx != nil {
				runtime.EventsEmit(a.ctx, "decode_error", err.Error())
			}
			return
		}

		fullImgPath := ""
		chanAPath := ""
		chanBPath := ""
		decodeMode := "UNKNOWN"
		dayFraction := 0.0

		if res != nil {
			fullImgPath = res.FullImagePath
			chanAPath = res.ChanAPath
			chanBPath = res.ChanBPath
			decodeMode = res.DecodeMode
			dayFraction = res.DayFraction
		}

		voiceWavPath := ""
		if decodeMode == "VOICE" {
			audioDir := filepath.Join(cfg.DataDir, "audio")
			_ = os.MkdirAll(audioDir, 0755)
			candidate := filepath.Join(audioDir, baseName+"_voice_clean.wav")
			if extracted, err := dsp.ProcessFMVoiceWAV(wavPath, candidate); err == nil {
				voiceWavPath = candidate
				logger.Infof("APP", "Enhanced FM voice WAV saved from WAV file: %s (extracted_active=%v)", voiceWavPath, extracted)
			}
		}

		record := &datastore.PassRecord{
			ID:             baseName,
			SatName:        satName,
			Frequency:      freq,
			Timestamp:      time.Now(),
			ObserverLat:    cfg.ObserverLat,
			ObserverLon:    cfg.ObserverLon,
			MaxElevation:   90.0,
			MaxElevationAz: 0.0,
			AvgRSSI:        0.0,
			PeakRSSI:       0.0,
			Gain:           cfg.TunerGain,
			GainAuto:       cfg.TunerGainAuto,
			ImagePath:      fullImgPath,
			ChannelA:       chanAPath,
			ChannelB:       chanBPath,
			AudioPath:      wavPath,
			VoiceAudioPath: voiceWavPath,
			DecodeMode:     decodeMode,
			DayFraction:    dayFraction,
			APRSPackets:    aprsPackets,
		}

		_ = a.store.AddRecord(record)
		logger.Infof("APP", "WAV decode completed and record saved: ID=%s, Image=%s", record.ID, record.ImagePath)

		if a.ctx != nil {
			runtime.EventsEmit(a.ctx, "decode_complete", record)
		}

		if cfg.AutoAnalyze && (record.ImagePath != "" || (record.DecodeMode == "VOICE" && (record.VoiceAudioPath != "" || record.AudioPath != "")) || len(record.APRSPackets) > 0) {
			logger.Infof("APP", "Triggering auto AI analysis for WAV test record %s", record.ID)
			a.RunAIAnalysis(record.ID, "ja")
		}
	}()

	return fmt.Sprintf("WAV decode started for %s...", base)
}

// SelectAndDecodeRawIQ opens a file dialog to select a Raw IQ (.iq / .raw) file and demodulate/decode it
func (a *App) SelectAndDecodeRawIQ() string {
	if a.ctx == nil {
		return "Error: App context not initialized"
	}

	selectedPath, err := runtime.OpenFileDialog(a.ctx, runtime.OpenDialogOptions{
		Title: "Select Raw IQ Data File",
		Filters: []runtime.FileFilter{
			{
				DisplayName: "Raw IQ File (*.iq, *.raw)",
				Pattern:     "*.iq;*.raw",
			},
		},
	})
	if err != nil {
		return fmt.Sprintf("Error selecting file: %v", err)
	}

	if selectedPath == "" {
		return "No file selected"
	}

	return a.DecodeRawIQFile(selectedPath)
}

// DecodeRawIQFile demodulates a raw 8-bit interleaved IQ file and generates decoded APT images
func (a *App) DecodeRawIQFile(iqPath string) string {
	if _, err := os.Stat(iqPath); os.IsNotExist(err) {
		return fmt.Sprintf("Error: File %s does not exist", iqPath)
	}

	cfg := a.store.GetConfig()
	satName := "IQ_Test"

	base := filepath.Base(iqPath)
	ext := filepath.Ext(base)
	nameWithoutExt := base[:len(base)-len(ext)]
	if len(nameWithoutExt) > 0 {
		satName = fmt.Sprintf("IQ_%s", nameWithoutExt)
	}

	baseName := fmt.Sprintf("%s_%s", satName, time.Now().Format("20060102_150405"))
	outDir := cfg.DataDir + "/images"
	audioDir := cfg.DataDir + "/audio"

	logger.Infof("APP", "Starting Raw IQ offline demodulation & decode: file=%s, baseName=%s", iqPath, baseName)

	go func() {
		f, err := os.Open(iqPath)
		if err != nil {
			logger.Errorf("APP", "Failed to open raw IQ file %s: %v", iqPath, err)
			if a.ctx != nil {
				runtime.EventsEmit(a.ctx, "decode_error", err.Error())
			}
			return
		}
		defer f.Close()

		upperBase := strings.ToUpper(base)
		isAPRSSat := strings.Contains(upperBase, "APRS")
		isVoiceSat := strings.Contains(upperBase, "VOICE") || strings.Contains(upperBase, "REPEATER")
		isSSTVSat := !isAPRSSat && !isVoiceSat && (strings.Contains(upperBase, "ISS") || strings.Contains(upperBase, "SONATE") || strings.Contains(upperBase, "SSTV"))

		dspEngine := dsp.NewDSP(cfg.SampleRate, 20800)
		dspEngine.SetNarrowband(isAPRSSat || isVoiceSat || isSSTVSat)
		if isSSTVSat {
			dspEngine.SetNarrowbandShift(0)
		}
		buf := make([]byte, 1024*128)
		var pcmSamples []float64

		for {
			n, err := f.Read(buf)
			if n > 0 {
				iqComplex := dsp.ConvertIQToComplex(buf[:n])
				audio := dspEngine.DemodulateFM(iqComplex)
				pcmSamples = append(pcmSamples, audio...)
			}
			if err != nil {
				break
			}
		}

		if len(pcmSamples) == 0 {
			logger.Errorf("APP", "No samples demodulated from IQ file %s", iqPath)
			if a.ctx != nil {
				runtime.EventsEmit(a.ctx, "decode_error", "Empty IQ file")
			}
			return
		}

		var res *decoder.DecodeResult
		freq := 137100000
		var aprsPackets []datastore.APRSPacket

		if strings.Contains(upperBase, "APRS") {
			if strings.Contains(upperBase, "VHF") || strings.Contains(upperBase, "145") {
				freq = 145825000
			} else {
				freq = 437825000
			}
			aprsDec := decoder.NewAPRSDecoder(20800)
			pkts := aprsDec.DecodeSamples(pcmSamples)
			res = &decoder.DecodeResult{DecodeMode: "APRS"}
			for _, p := range pkts {
				dsPkt := datastore.APRSPacket{
					Timestamp:   p.Timestamp,
					SourceCall:  p.SourceCall,
					DestCall:    p.DestCall,
					Path:        p.Path,
					PathDisplay: p.PathDisplay,
					PayloadType: p.PayloadType,
					HasLocation: p.HasLocation,
					Latitude:    p.Latitude,
					Longitude:   p.Longitude,
					Comment:     p.Comment,
					Message:     p.Message,
					RawPayload:  p.RawPayload,
					RawTNC:      p.RawTNC,
					RSSI:        p.RSSI,
				}
				aprsPackets = append(aprsPackets, dsPkt)
				a.addRecentPacket(*p)
				if a.ctx != nil {
					runtime.EventsEmit(a.ctx, "aprs_packet", p)
				}
			}
		} else if strings.Contains(upperBase, "VOICE") || strings.Contains(upperBase, "REPEATER") {
			freq = 437800000
			res = &decoder.DecodeResult{DecodeMode: "VOICE"}
		} else if strings.Contains(upperBase, "ISS") || strings.Contains(upperBase, "SONATE") || strings.Contains(upperBase, "SSTV") {
			if strings.Contains(upperBase, "UHF") || strings.Contains(upperBase, "437") {
				freq = 437550000
			} else if strings.Contains(upperBase, "SONATE") {
				freq = 145880000
			} else {
				freq = 145800000
			}
			res, err = decoder.DecodeSSTV(pcmSamples, 20800, outDir, baseName)
		} else if strings.Contains(upperBase, "METEOR") {
			freq = 137900000
			res, err = decoder.DecodeLRPT(iqPath, cfg.SampleRate, outDir, baseName)
		} else {
			res, err = decoder.DecodeAPT(pcmSamples, 20800, outDir, baseName)
		}
		if err != nil {
			logger.Errorf("APP", "Decode from IQ failed: %v", err)
			if a.ctx != nil {
				runtime.EventsEmit(a.ctx, "decode_error", err.Error())
			}
			return
		}

		// Save intermediate demodulated audio WAV
		_ = os.MkdirAll(audioDir, 0755)
		wavPath := fmt.Sprintf("%s/%s_audio.wav", audioDir, baseName)
		int16Audio := dsp.ConvertFloatToINT16(pcmSamples)
		if err := dsp.SaveWAV(wavPath, 20800, int16Audio); err != nil {
			wavPath = ""
		}

		voiceWavPath := ""
		if res.DecodeMode == "VOICE" && len(pcmSamples) > 0 {
			voiceWavPath = buildEnhancedVoiceWAV(pcmSamples, audioDir, baseName)
		}

		record := &datastore.PassRecord{
			ID:             baseName,
			SatName:        satName,
			Frequency:      freq,
			Timestamp:      time.Now(),
			ObserverLat:    cfg.ObserverLat,
			ObserverLon:    cfg.ObserverLon,
			MaxElevation:   90.0,
			MaxElevationAz: 0.0,
			AvgRSSI:        0.0,
			PeakRSSI:       0.0,
			Gain:           cfg.TunerGain,
			GainAuto:       cfg.TunerGainAuto,
			ImagePath:      res.FullImagePath,
			ChannelA:       res.ChanAPath,
			ChannelB:       res.ChanBPath,
			AudioPath:      wavPath,
			VoiceAudioPath: voiceWavPath,
			RawIQPath:      iqPath,
			DecodeMode:     res.DecodeMode,
			DayFraction:    res.DayFraction,
			APRSPackets:    aprsPackets,
		}

		_ = a.store.AddRecord(record)
		logger.Infof("APP", "Raw IQ decode completed and record saved: ID=%s, Image=%s", record.ID, record.ImagePath)

		if a.ctx != nil {
			runtime.EventsEmit(a.ctx, "decode_complete", record)
		}

		if cfg.AutoAnalyze && (record.ImagePath != "" || (record.DecodeMode == "VOICE" && (record.VoiceAudioPath != "" || record.AudioPath != "")) || len(record.APRSPackets) > 0) {
			a.RunAIAnalysis(record.ID, "ja")
		}
	}()

	return fmt.Sprintf("Raw IQ offline decode started for %s...", base)
}

// GetRecordSpectrum calculates and returns spectrum timeline data for a pass record
func (a *App) GetRecordSpectrum(recordID string, preferredSource string) (*dsp.SpectrumData, error) {
	records := a.store.GetRecords()
	var target *datastore.PassRecord
	for _, r := range records {
		if r.ID == recordID {
			target = r
			break
		}
	}

	if target == nil {
		return nil, fmt.Errorf("record %s not found", recordID)
	}

	cfg := a.store.GetConfig()
	sampleRate := cfg.SampleRate
	if sampleRate <= 0 {
		sampleRate = 2080000
	}

	hasRawIQ := target.RawIQPath != ""
	if hasRawIQ {
		if _, err := os.Stat(target.RawIQPath); os.IsNotExist(err) {
			hasRawIQ = false
		}
	}

	hasWAV := target.AudioPath != ""
	if hasWAV {
		if _, err := os.Stat(target.AudioPath); os.IsNotExist(err) {
			hasWAV = false
		}
	}

	if preferredSource == "raw_iq" || (preferredSource != "audio_wav" && hasRawIQ) {
		if !hasRawIQ {
			return nil, fmt.Errorf("raw IQ file not found for record %s", recordID)
		}
		freq := target.Frequency
		if freq <= 0 {
			freq = 137100000
		}
		logger.Infof("SPECTRUM", "Analyzing Raw IQ spectrum for record %s (%s)", recordID, target.RawIQPath)
		return dsp.AnalyzeRawIQSpectrum(target.RawIQPath, freq, sampleRate, 128, 800)
	}

	if hasWAV {
		logger.Infof("SPECTRUM", "Analyzing Audio WAV spectrum for record %s (%s)", recordID, target.AudioPath)
		return dsp.AnalyzeWAVSpectrum(target.AudioPath, 128, 800)
	}

	return nil, fmt.Errorf("no raw IQ or audio WAV file available for record %s", recordID)
}

// AnalyzeSpectrumFile analyzes a specified Raw IQ or WAV audio file and returns spectrum timeline data
func (a *App) AnalyzeSpectrumFile(filePath string) (*dsp.SpectrumData, error) {
	if _, err := os.Stat(filePath); os.IsNotExist(err) {
		return nil, fmt.Errorf("file not found: %s", filePath)
	}

	cfg := a.store.GetConfig()
	sampleRate := cfg.SampleRate
	if sampleRate <= 0 {
		sampleRate = 2080000
	}

	ext := filepath.Ext(filePath)
	if ext == ".iq" || ext == ".raw" {
		logger.Infof("SPECTRUM", "Analyzing external Raw IQ file: %s", filePath)
		return dsp.AnalyzeRawIQSpectrum(filePath, 137100000, sampleRate, 128, 800)
	}

	logger.Infof("SPECTRUM", "Analyzing external WAV file: %s", filePath)
	return dsp.AnalyzeWAVSpectrum(filePath, 128, 800)
}

// SelectSpectrumFile opens a file dialog to select a Raw IQ (.iq/.raw) or WAV (.wav) file
func (a *App) SelectSpectrumFile() string {
	if a.ctx == nil {
		return ""
	}

	selectedPath, err := runtime.OpenFileDialog(a.ctx, runtime.OpenDialogOptions{
		Title: "Select Raw IQ or WAV Audio File",
		Filters: []runtime.FileFilter{
			{
				DisplayName: "Raw IQ & WAV Files (*.iq, *.raw, *.wav)",
				Pattern:     "*.iq;*.raw;*.wav",
			},
			{
				DisplayName: "Raw IQ Files (*.iq, *.raw)",
				Pattern:     "*.iq;*.raw",
			},
			{
				DisplayName: "WAV Audio Files (*.wav)",
				Pattern:     "*.wav",
			},
		},
	})
	if err != nil {
		logger.Warnf("APP", "Error selecting spectrum file: %v", err)
		return ""
	}

	return selectedPath
}
