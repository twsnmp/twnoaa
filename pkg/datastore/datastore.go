package datastore

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	bolt "go.etcd.io/bbolt"
)

var (
	bucketConfig       = []byte("config")
	bucketRecords      = []byte("records")
	bucketScanSignals  = []byte("scan_signals")
	bucketScanBaseline = []byte("scan_baseline")

	configKey   = []byte("system")
	baselineKey = []byte("spurious_list")
)

type Config struct {
	// Observer location
	ObserverLat  float64 `json:"observer_lat"`
	ObserverLon  float64 `json:"observer_lon"`
	ObserverAlt  float64 `json:"observer_alt"`
	ObserverCity string  `json:"observer_city"`

	// LLM settings
	ActiveProvider   string `json:"active_provider"` // gemini | openai | openrouter | ollama | anthropic
	APIKeyGemini     string `json:"api_key_gemini"`
	GeminiModel      string `json:"gemini_model"`
	APIKeyOpenAI     string `json:"api_key_openai"`
	OpenAIBaseURL    string `json:"openai_base_url"`
	OpenAIModel      string `json:"openai_model"`
	APIKeyOpenRouter string `json:"api_key_openrouter"`
	OpenRouterModel  string `json:"openrouter_model"`
	APIKeyAnthropic  string `json:"api_key_anthropic"`
	OllamaURL        string `json:"ollama_url"`
	OllamaModel      string `json:"ollama_model"`
	AutoAnalyze      bool   `json:"auto_analyze"`

	// SDR Receiver settings
	CenterFreq         int  `json:"center_freq"`
	SampleRate         int  `json:"sample_rate"`
	TunerGain          int  `json:"tuner_gain"`
	TunerGainAuto      bool `json:"tuner_gain_auto"`
	BiasTee            bool `json:"bias_tee"`
	SimulationMode     bool `json:"simulation_mode"`
	AutoRecord         bool   `json:"auto_record"`
	AutoRecordDuration int    `json:"auto_record_duration"`
	ISSRecordMode      string `json:"iss_record_mode"` // "aprs" | "aprs_uhf" | "aprs_vhf" | "voice" | "sstv_vhf" | "sstv_uhf" | "off"
	SaveRawIQ          bool   `json:"save_raw_iq"`

	// Data storage
	DataDir string `json:"data_dir"`

	// Idle Spectrum Scanner settings
	AutoScan           bool    `json:"auto_scan"`
	ScanStartFreq      int     `json:"scan_start_freq"`
	ScanEndFreq        int     `json:"scan_end_freq"`
	ScanSNRThreshold   float64 `json:"scan_snr_threshold"`
	ScanPreemptMinutes int     `json:"scan_preempt_minutes"`
	ScanCaptureSec     int     `json:"scan_capture_sec"`
	ScanRegion         string  `json:"scan_region"` // "auto" | "jp" | "us" | "eu" | "itu_r3"
}

// ScanSignal represents an aggregated artificial RF signal discovered during idle spectrum scanning.
type ScanSignal struct {
	ID                    string    `json:"id"`
	FreqHz                int       `json:"freq_hz"`
	FirstSeen             time.Time `json:"first_seen"`
	LastSeen              time.Time `json:"last_seen"`
	HitCount              int       `json:"hit_count"`
	MaxSNR                float64   `json:"max_snr"`
	AvgSNR                float64   `json:"avg_snr"`
	BandwidthHz           int       `json:"bandwidth_hz"`
	Flatness              float64   `json:"flatness"`
	HourlyHits            [24]int   `json:"hourly_hits"`
	WeeklyHourlyHits      [7][24]int `json:"weekly_hourly_hits"`
	SpectrogramPath       string    `json:"spectrogram_path,omitempty"`
	SpectrogramCapturedAt time.Time `json:"spectrogram_captured_at,omitempty"`
	BandAllocation        string    `json:"band_allocation,omitempty"`
	BandAllocationEN      string    `json:"band_allocation_en,omitempty"`
	BandCategory          string    `json:"band_category,omitempty"`
	BandRegion            string    `json:"band_region,omitempty"`
	AIAnalyzed            bool      `json:"ai_analyzed"`
	AIStatus              string    `json:"ai_status,omitempty"` // "known" | "unknown" | "noise" | ""
	AILabel               string    `json:"ai_label,omitempty"`
	AIConfidence          string    `json:"ai_confidence,omitempty"` // "high" | "medium" | "low"
	AIAnalysis            string    `json:"ai_analysis,omitempty"`
	AIAnalysisDate        time.Time `json:"ai_analysis_date,omitempty"`
	PendingReobserve      bool      `json:"pending_reobserve,omitempty"`
}

// BaselineEntry represents a self-generated spurious frequency recorded during dummy-load calibration.
type BaselineEntry struct {
	FreqHz    int       `json:"freq_hz"`
	PeakDB    float64   `json:"peak_db"`
	SNR       float64   `json:"snr"`
	CreatedAt time.Time `json:"created_at"`
}

type SignalPoint struct {
	TimeSec float64 `json:"time_sec"`
	Signal  float64 `json:"signal"`
	Noise   float64 `json:"noise"`
	SNR     float64 `json:"snr"`
}

type PassRecord struct {
	ID             string        `json:"id"`
	SatName        string        `json:"sat_name"`
	Frequency      int           `json:"frequency"`
	Timestamp      time.Time     `json:"timestamp"`
	ObserverLat    float64       `json:"observer_lat"`
	ObserverLon    float64       `json:"observer_lon"`
	MaxElevation   float64       `json:"max_elevation"`
	MaxElevationAz float64       `json:"max_elevation_az"`
	AvgRSSI        float64       `json:"avg_rssi"`
	PeakRSSI       float64       `json:"peak_rssi"`
	Gain           int           `json:"gain"`
	GainAuto       bool          `json:"gain_auto"`
	ImagePath      string        `json:"image_path"`
	ChannelA       string        `json:"channel_a"`
	ChannelB       string        `json:"channel_b"`
	AudioPath      string        `json:"audio_path"`
	VoiceAudioPath string        `json:"voice_audio_path,omitempty"`
	RawIQPath      string        `json:"raw_iq_path,omitempty"`
	DecodeMode     string        `json:"decode_mode,omitempty"`
	DayFraction    float64       `json:"day_fraction,omitempty"`
	AIAnalysis     string        `json:"ai_analysis"`
	AnalysisDate   time.Time     `json:"analysis_date"`
	SignalHistory  []SignalPoint `json:"signal_history,omitempty"`
	APRSPackets    []APRSPacket  `json:"aprs_packets,omitempty"`
}

type APRSPacket struct {
	Timestamp   time.Time `json:"timestamp"`
	SourceCall  string    `json:"source_call"`
	DestCall    string    `json:"dest_call"`
	Path        []string  `json:"path"`
	PathDisplay string    `json:"path_display"`
	PayloadType string    `json:"payload_type"`
	HasLocation bool      `json:"has_location"`
	Latitude    float64   `json:"latitude,omitempty"`
	Longitude   float64   `json:"longitude,omitempty"`
	Comment     string    `json:"comment"`
	Message     string    `json:"message,omitempty"`
	RawPayload  string    `json:"raw_payload"`
	RawTNC      string    `json:"raw_tnc"`
	RSSI        float64   `json:"rssi"`
}

type Store struct {
	conn *bolt.DB
	mu   sync.Mutex
	key  []byte
}

func NewStore() (*Store, error) {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		homeDir = "."
	}
	baseDir := filepath.Join(homeDir, ".twnoaa")
	return NewStorePath(baseDir)
}

func NewStorePath(baseDir string) (*Store, error) {
	if err := os.MkdirAll(baseDir, 0755); err != nil {
		baseDir = "."
	}

	imagesDir := filepath.Join(baseDir, "images")
	_ = os.MkdirAll(imagesDir, 0755)

	dbPath := filepath.Join(baseDir, "twnoaa.db")
	conn, err := bolt.Open(dbPath, 0600, &bolt.Options{Timeout: 1 * time.Second})
	if err != nil {
		return nil, fmt.Errorf("failed to open bbolt db at %s: %w", dbPath, err)
	}

	key, err := loadOrCreateKey(baseDir)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("failed to initialize encryption key: %w", err)
	}

	store := &Store{
		conn: conn,
		key:  key,
	}

	if err := store.initBuckets(baseDir); err != nil {
		conn.Close()
		return nil, err
	}

	return store, nil
}

func (s *Store) initBuckets(baseDir string) error {
	return s.conn.Update(func(tx *bolt.Tx) error {
		buckets := [][]byte{bucketConfig, bucketRecords, bucketScanSignals, bucketScanBaseline}
		for _, b := range buckets {
			if _, err := tx.CreateBucketIfNotExists(b); err != nil {
				return fmt.Errorf("failed to create bucket %s: %w", b, err)
			}
		}

		// Initialize default config if not present
		cb := tx.Bucket(bucketConfig)
		if cb.Get(configKey) == nil {
			defaultCfg := Config{
				ObserverLat:        36.028, // Default: Kitamoto, Saitama
				ObserverLon:        139.533,
				ObserverAlt:        0.02,
				ObserverCity:       "Kitamoto, Saitama",
				ActiveProvider:     "ollama",
				GeminiModel:        "gemini-2.5-flash",
				OpenRouterModel:    "google/gemma-4-31b-it:free",
				OllamaURL:          "http://localhost:11434",
				OllamaModel:        "llama3",
				AutoAnalyze:        true,
				CenterFreq:         137900000,
				SampleRate:         2080000,
				TunerGain:          144, // 14.4 dB optimal gain for LNA with Bias-T
				TunerGainAuto:      false,
				BiasTee:            true,
				SimulationMode:     false, // Default to hardware mode (falls back automatically if no hardware)
				AutoRecord:         true,
				AutoRecordDuration: 600,
				ISSRecordMode:      "aprs",
				SaveRawIQ:          true,
				DataDir:            baseDir,
			}
			data, err := json.Marshal(&defaultCfg)
			if err != nil {
				return err
			}
			if err := cb.Put(configKey, data); err != nil {
				return err
			}
		}

		return nil
	})
}

func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conn != nil {
		return s.conn.Close()
	}
	return nil
}

func (s *Store) GetConfig() Config {
	defaultCfg := Config{
		ObserverLat:        36.028,
		ObserverLon:        139.533,
		ObserverAlt:        0.02,
		ObserverCity:       "Kitamoto, Saitama",
		ActiveProvider:     "ollama",
		GeminiModel:        "gemini-2.5-flash",
		OpenRouterModel:    "google/gemma-4-31b-it:free",
		OllamaURL:          "http://localhost:11434",
		OllamaModel:        "llama3",
		AutoAnalyze:        true,
		CenterFreq:         137900000,
		SampleRate:         2080000,
		TunerGain:          144, // 14.4 dB optimal gain for external LNA
		TunerGainAuto:      false,
		BiasTee:            true,
		SimulationMode:     false,
		AutoRecord:         true,
		AutoRecordDuration: 600,
		ISSRecordMode:      "aprs",
		SaveRawIQ:          true,
	}

	if s == nil || s.conn == nil {
		return defaultCfg
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	var cfg Config

	err := s.conn.View(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketConfig)
		if b == nil {
			cfg = defaultCfg
			return nil
		}
		data := b.Get(configKey)
		if data == nil {
			cfg = defaultCfg
			return nil
		}
		return json.Unmarshal(data, &cfg)
	})

	if err != nil {
		cfg = defaultCfg
	}

	cfg.APIKeyGemini = decryptField(s.key, cfg.APIKeyGemini)
	cfg.APIKeyOpenAI = decryptField(s.key, cfg.APIKeyOpenAI)
	cfg.APIKeyAnthropic = decryptField(s.key, cfg.APIKeyAnthropic)

	if cfg.ISSRecordMode == "" {
		cfg.ISSRecordMode = "aprs"
	}
	if cfg.ScanStartFreq <= 0 {
		cfg.ScanStartFreq = 24000000 // 24 MHz (RTL-SDR R820T2 lower bound)
	}
	if cfg.ScanEndFreq <= 0 {
		cfg.ScanEndFreq = 1766000000 // 1766 MHz (RTL-SDR R820T2 upper bound)
	}
	if cfg.ScanSNRThreshold <= 0 {
		cfg.ScanSNRThreshold = 12.0
	}
	if cfg.ScanPreemptMinutes <= 0 {
		cfg.ScanPreemptMinutes = 4
	}
	if cfg.ScanCaptureSec <= 0 {
		cfg.ScanCaptureSec = 10
	}
	if cfg.ScanRegion == "" {
		cfg.ScanRegion = "auto"
	}

	return cfg
}

func (s *Store) UpdateConfig(cfg Config) error {
	if s == nil || s.conn == nil {
		return fmt.Errorf("datastore is not initialized")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	encrypted := cfg
	var err error
	if encrypted.APIKeyGemini, err = encryptField(s.key, cfg.APIKeyGemini); err != nil {
		return fmt.Errorf("failed to encrypt Gemini API key: %w", err)
	}
	if encrypted.APIKeyOpenAI, err = encryptField(s.key, cfg.APIKeyOpenAI); err != nil {
		return fmt.Errorf("failed to encrypt OpenAI API key: %w", err)
	}
	if encrypted.APIKeyAnthropic, err = encryptField(s.key, cfg.APIKeyAnthropic); err != nil {
		return fmt.Errorf("failed to encrypt Anthropic API key: %w", err)
	}

	return s.conn.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketConfig)
		data, err := json.Marshal(&encrypted)
		if err != nil {
			return err
		}
		return b.Put(configKey, data)
	})
}

func (s *Store) GetRecords() []*PassRecord {
	if s == nil || s.conn == nil {
		return []*PassRecord{}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	records := []*PassRecord{}
	_ = s.conn.View(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketRecords)
		if b == nil {
			return nil
		}
		return b.ForEach(func(k, v []byte) error {
			var rec PassRecord
			if err := json.Unmarshal(v, &rec); err == nil {
				records = append(records, &rec)
			}
			return nil
		})
	})

	// Sort records newest first by Timestamp
	sort.Slice(records, func(i, j int) bool {
		return records[i].Timestamp.After(records[j].Timestamp)
	})

	return records
}

func (s *Store) AddRecord(rec *PassRecord) error {
	return s.UpdateRecord(rec)
}

func (s *Store) UpdateRecord(rec *PassRecord) error {
	if s == nil || s.conn == nil {
		return fmt.Errorf("datastore is not initialized")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	return s.conn.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketRecords)
		data, err := json.Marshal(rec)
		if err != nil {
			return err
		}
		return b.Put([]byte(rec.ID), data)
	})
}

func (s *Store) DeleteRecord(id string) error {
	if s == nil || s.conn == nil {
		return fmt.Errorf("datastore is not initialized")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	return s.conn.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketRecords)
		if b == nil {
			return nil
		}
		return b.Delete([]byte(id))
	})
}

func (s *Store) DeleteRecords(ids []string) error {
	if s == nil || s.conn == nil {
		return fmt.Errorf("datastore is not initialized")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	return s.conn.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketRecords)
		if b == nil {
			return nil
		}
		for _, id := range ids {
			if err := b.Delete([]byte(id)); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) GetScanSignals() []*ScanSignal {
	if s == nil || s.conn == nil {
		return []*ScanSignal{}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	signals := []*ScanSignal{}
	_ = s.conn.View(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketScanSignals)
		if b == nil {
			return nil
		}
		return b.ForEach(func(k, v []byte) error {
			var sig ScanSignal
			if err := json.Unmarshal(v, &sig); err == nil {
				signals = append(signals, &sig)
			}
			return nil
		})
	})

	sort.Slice(signals, func(i, j int) bool {
		return signals[i].LastSeen.After(signals[j].LastSeen)
	})

	return signals
}

func (s *Store) GetScanSignal(id string) (*ScanSignal, bool) {
	if s == nil || s.conn == nil {
		return nil, false
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	var sig ScanSignal
	var found bool
	_ = s.conn.View(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketScanSignals)
		if b == nil {
			return nil
		}
		data := b.Get([]byte(id))
		if data == nil {
			return nil
		}
		if err := json.Unmarshal(data, &sig); err == nil {
			found = true
		}
		return nil
	})

	if !found {
		return nil, false
	}
	return &sig, true
}

func (s *Store) UpsertScanSignal(sig *ScanSignal) error {
	if s == nil || s.conn == nil {
		return fmt.Errorf("datastore is not initialized")
	}
	if sig == nil || sig.ID == "" {
		return fmt.Errorf("invalid scan signal")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	return s.conn.Update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(bucketScanSignals)
		if err != nil {
			return err
		}
		data, err := json.Marshal(sig)
		if err != nil {
			return err
		}
		return b.Put([]byte(sig.ID), data)
	})
}

func (s *Store) DeleteScanSignals(ids []string) error {
	if s == nil || s.conn == nil {
		return fmt.Errorf("datastore is not initialized")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	return s.conn.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketScanSignals)
		if b == nil {
			return nil
		}
		for _, id := range ids {
			if err := b.Delete([]byte(id)); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) ClearScanSignals() error {
	if s == nil || s.conn == nil {
		return fmt.Errorf("datastore is not initialized")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	return s.conn.Update(func(tx *bolt.Tx) error {
		if tx.Bucket(bucketScanSignals) != nil {
			if err := tx.DeleteBucket(bucketScanSignals); err != nil {
				return err
			}
		}
		_, err := tx.CreateBucketIfNotExists(bucketScanSignals)
		return err
	})
}

func (s *Store) GetScanBaseline() []BaselineEntry {
	if s == nil || s.conn == nil {
		return []BaselineEntry{}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	var entries []BaselineEntry
	_ = s.conn.View(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketScanBaseline)
		if b == nil {
			return nil
		}
		data := b.Get(baselineKey)
		if data == nil {
			return nil
		}
		return json.Unmarshal(data, &entries)
	})

	if entries == nil {
		return []BaselineEntry{}
	}
	return entries
}

func (s *Store) SaveScanBaseline(entries []BaselineEntry) error {
	if s == nil || s.conn == nil {
		return fmt.Errorf("datastore is not initialized")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	return s.conn.Update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(bucketScanBaseline)
		if err != nil {
			return err
		}
		data, err := json.Marshal(entries)
		if err != nil {
			return err
		}
		return b.Put(baselineKey, data)
	})
}
