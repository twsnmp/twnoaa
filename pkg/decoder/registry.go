package decoder

import (
	"context"
	"sort"
	"sync"

	"twnoaa/pkg/datastore"
	"twnoaa/pkg/dsp"
)

// DecodedRecord aliases datastore.DecodedRecord so decoders share the persisted schema with zero copy.
type DecodedRecord = datastore.DecodedRecord

// SignalDecoder defines the plugin contract for protocol-specific RF decoders.
// Future Phase 2 decoders (Radiosonde, AIS, ISM, ACARS) simply implement this interface and register themselves.
type SignalDecoder interface {
	ID() string
	DisplayName() string
	TargetFreqsHz() []int
	PreferredSampleRateHz() int
	OutputKind() string // "map" | "timeseries" | "textlog" | "image"
	MatchRule(features dsp.SignalFeatures) float64
	Probe(ctx context.Context, iq []complex64) float64
	Decode(ctx context.Context, iq <-chan []complex64, out chan<- DecodedRecord) error
}

// DecoderInfo summarizes a registered decoder for UI preset lists and quick-start actions.
type DecoderInfo struct {
	ID                    string `json:"id"`
	DisplayName           string `json:"display_name"`
	TargetFreqsHz         []int  `json:"target_freqs_hz"`
	PreferredSampleRateHz int    `json:"preferred_sample_rate_hz"`
	OutputKind            string `json:"output_kind"`
}

// Registry manages registered SignalDecoder plugins in a thread-safe manner.
type Registry struct {
	mu       sync.RWMutex
	decoders map[string]SignalDecoder
}

// NewRegistry creates an empty decoder registry.
func NewRegistry() *Registry {
	return &Registry{
		decoders: make(map[string]SignalDecoder),
	}
}

// NewDefaultRegistry creates a registry preloaded with Phase 1 decoders (terrestrial APRS & ADS-B).
func NewDefaultRegistry() *Registry {
	r := NewRegistry()
	r.Register(NewTerrestrialAPRSDecoder())
	r.Register(NewADSBDecoder())
	return r
}

// Register adds or replaces a decoder plugin.
func (r *Registry) Register(d SignalDecoder) {
	if d == nil || d.ID() == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.decoders[d.ID()] = d
}

// Get retrieves a decoder plugin by ID.
func (r *Registry) Get(id string) (SignalDecoder, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	d, ok := r.decoders[id]
	return d, ok
}

// List returns all registered decoders sorted by ID.
func (r *Registry) List() []SignalDecoder {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]SignalDecoder, 0, len(r.decoders))
	for _, d := range r.decoders {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].ID() < out[j].ID()
	})
	return out
}

// ListInfos returns UI metadata for all registered decoders.
func (r *Registry) ListInfos() []DecoderInfo {
	list := r.List()
	infos := make([]DecoderInfo, 0, len(list))
	for _, d := range list {
		freqs := make([]int, len(d.TargetFreqsHz()))
		copy(freqs, d.TargetFreqsHz())
		infos = append(infos, DecoderInfo{
			ID:                    d.ID(),
			DisplayName:           d.DisplayName(),
			TargetFreqsHz:         freqs,
			PreferredSampleRateHz: d.PreferredSampleRateHz(),
			OutputKind:            d.OutputKind(),
		})
	}
	return infos
}

// BestMatch returns the highest-scoring decoder whose MatchRule >= minScore.
func (r *Registry) BestMatch(features dsp.SignalFeatures, minScore float64) (SignalDecoder, float64) {
	list := r.List()
	var best SignalDecoder
	bestScore := 0.0
	for _, d := range list {
		s := d.MatchRule(features)
		if s > bestScore {
			bestScore = s
			best = d
		}
	}
	if best == nil || bestScore < minScore {
		return nil, 0
	}
	return best, bestScore
}
