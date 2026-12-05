package semantic

import (
	"encoding/binary"
	"math"
)

type cachedVectorScorer struct {
	query []float32
	norm  float64
}

func newCachedVectorScorer(query []float32) (cachedVectorScorer, bool) {
	if len(query) == 0 || len(query) > 8192 {
		return cachedVectorScorer{}, false
	}
	var squared float64
	for _, component := range query {
		value := float64(component)
		squared += value * value
	}
	if !validSquaredNorm(squared) {
		return cachedVectorScorer{}, false
	}
	return cachedVectorScorer{query: query, norm: math.Sqrt(squared)}, true
}

func validSquaredNorm(squared float64) bool {
	// A zero vector, NaN component, or infinity cannot form a cosine.
	return squared > 0 && squared < math.Inf(1)
}

// score reads the little-endian float32 blob directly while it is valid for
// the current SQLite row. The operation order matches embed.Cosine.
func (s cachedVectorScorer) score(encoded []byte) (float64, bool) {
	if len(encoded) != len(s.query)*4 {
		return 0, false
	}
	var dot, squared float64
	for i, component := range s.query {
		value := float64(math.Float32frombits(binary.LittleEndian.Uint32(encoded[i*4:])))
		dot += float64(component) * value
		squared += value * value
	}
	if !validSquaredNorm(squared) {
		return 0, false
	}
	cosine := dot / (s.norm * math.Sqrt(squared))
	return math.Max(-1, math.Min(1, cosine)), true
}
