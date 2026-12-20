package pricing

import (
	"context"
	"errors"
	"hash/fnv"
	"math/rand"
	"sync"

	"github.com/shopspring/decimal"
)

// ErrProviderDown is returned when the mock simulates an outage.
var ErrProviderDown = errors.New("price provider unavailable")

var basePrices = map[string]float64{
	"RELIANCE": 2900, "TCS": 4100, "INFY": 1800, "HDFCBANK": 1650, "ITC": 450,
}

// Mock is the hypothetical price service: each call moves the price by up to +/-2%.
// failRate (0 to 1) makes it fail randomly, to test downtime handling.
type Mock struct {
	mu       sync.Mutex
	last     map[string]float64
	failRate float64
	rng      *rand.Rand
}

func NewMock(failRate float64) *Mock {
	return &Mock{last: map[string]float64{}, failRate: failRate, rng: rand.New(rand.NewSource(rand.Int63()))}
}

func (m *Mock) GetPrice(_ context.Context, symbol string) (decimal.Decimal, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failRate > 0 && m.rng.Float64() < m.failRate {
		return decimal.Zero, ErrProviderDown
	}
	p, ok := m.last[symbol]
	if !ok {
		if p, ok = basePrices[symbol]; !ok {
			h := fnv.New32a()
			_, _ = h.Write([]byte(symbol))
			p = 100 + float64(h.Sum32()%2900) // stable 100..3000 for unknown symbols
		}
	}
	p *= 1 + (m.rng.Float64()-0.5)*0.04
	if p < 1 {
		p = 1
	}
	m.last[symbol] = p
	return decimal.NewFromFloat(p).Round(2), nil
}

// ScalePrice rebases a symbol's price (used after a stock split).
func (m *Mock) ScalePrice(symbol string, factor decimal.Decimal) {
	m.mu.Lock()
	defer m.mu.Unlock()
	base, ok := m.last[symbol]
	if !ok {
		base = basePrices[symbol]
	}
	f, _ := factor.Float64()
	if base > 0 && f > 0 {
		m.last[symbol] = base * f
	}
}
