package eval

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// Dimension identifies the physical unit family of a Quantity.
type Dimension int

const (
	DimNumber   Dimension = iota // plain numeric values (int/float)
	DimDuration                  // time durations (normalized to seconds)
	DimBytes                     // byte/memory sizes (normalized to bytes)
	DimAmbigM                    // bare "<n>m" suffix: minutes when paired with Duration, millicores when paired with Number
)

// Quantity represents a parsed numeric value with its unit dimension.
type Quantity struct {
	Value     float64
	Dim       Dimension
	Raw       string
	Unit      string // preserved unit suffix for formatting/mutations (e.g. "ms", "Mi", "m", "")
	RawNumber float64
}

// ParseQuantity parses plain numbers, durations (500ms, 5s, 2m, 1h, 1m30s),
// Kubernetes CPU millicores (250m, 500m), and Kubernetes/SI byte sizes (512Mi, 1Gi, 256Ki, 100MB).
func ParseQuantity(s string) (Quantity, bool) {
	raw := strings.TrimSpace(s)
	if raw == "" {
		return Quantity{}, false
	}

	// Plain integer or float.
	if v, err := strconv.ParseFloat(raw, 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) {
		return Quantity{
			Value:     v,
			Dim:       DimNumber,
			Raw:       raw,
			Unit:      "",
			RawNumber: v,
		}, true
	}

	// Single "<num>m" is ambiguous between minutes (duration) and millicores (Kubernetes CPU).
	if strings.HasSuffix(raw, "m") && len(raw) > 1 && !strings.HasSuffix(raw, "ms") {
		numStr := raw[:len(raw)-1]
		if v, err := strconv.ParseFloat(numStr, 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) {
			return Quantity{
				Value:     v,
				Dim:       DimAmbigM,
				Raw:       raw,
				Unit:      "m",
				RawNumber: v,
			}, true
		}
	}

	// Explicit duration suffixes (days + standard Go time.ParseDuration).
	if strings.HasSuffix(raw, "d") && len(raw) > 1 {
		if v, err := strconv.ParseFloat(raw[:len(raw)-1], 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) {
			return Quantity{
				Value:     v * 86400,
				Dim:       DimDuration,
				Raw:       raw,
				Unit:      "d",
				RawNumber: v,
			}, true
		}
	}
	if d, err := time.ParseDuration(raw); err == nil {
		unit := extractTrailingAlpha(raw)
		rawNum := d.Seconds()
		if unit != "" && strings.HasSuffix(raw, unit) {
			if v, err := strconv.ParseFloat(strings.TrimSuffix(raw, unit), 64); err == nil {
				rawNum = v
			}
		}
		return Quantity{
			Value:     d.Seconds(),
			Dim:       DimDuration,
			Raw:       raw,
			Unit:      unit,
			RawNumber: rawNum,
		}, true
	}

	// Byte / Kubernetes memory sizes.
	byteUnits := []struct {
		suffix string
		mult   float64
	}{
		{"Pi", 1024 * 1024 * 1024 * 1024 * 1024},
		{"Ti", 1024 * 1024 * 1024 * 1024},
		{"Gi", 1024 * 1024 * 1024},
		{"Mi", 1024 * 1024},
		{"Ki", 1024},
		{"PB", 1e15},
		{"TB", 1e12},
		{"GB", 1e9},
		{"MB", 1e6},
		{"KB", 1e3},
		{"kB", 1e3},
		{"P", 1e15},
		{"T", 1e12},
		{"G", 1e9},
		{"M", 1e6},
		{"K", 1e3},
		{"k", 1e3},
		{"B", 1},
	}
	for _, u := range byteUnits {
		if strings.HasSuffix(raw, u.suffix) && len(raw) > len(u.suffix) {
			numStr := strings.TrimSuffix(raw, u.suffix)
			if v, err := strconv.ParseFloat(numStr, 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) {
				return Quantity{
					Value:     v * u.mult,
					Dim:       DimBytes,
					Raw:       raw,
					Unit:      u.suffix,
					RawNumber: v,
				}, true
			}
		}
	}

	return Quantity{}, false
}

// CompareQuantities compares two quantities, resolving compatible units (e.g. 500ms vs 2m, 512Mi vs 1Gi, 500m vs 1).
// Returns -1 if a < b, 0 if a == b, +1 if a > b.
func CompareQuantities(a, b Quantity) (int, error) {
	va, vb, err := alignQuantities(a, b)
	if err != nil {
		return 0, err
	}
	// Tolerate tiny floating-point rounding differences (e.g. 1000ms == 1s).
	diff := va - vb
	eps := math.Max(1e-9, math.Max(math.Abs(va), math.Abs(vb))*1e-9)
	if math.Abs(diff) <= eps {
		return 0, nil
	}
	if diff < 0 {
		return -1, nil
	}
	return 1, nil
}

func alignQuantities(a, b Quantity) (float64, float64, error) {
	if a.Dim == b.Dim {
		return a.Value, b.Value, nil
	}
	// Resolve ambiguous "m" suffix against explicit duration (minutes) or plain number (millicores).
	if a.Dim == DimAmbigM {
		switch b.Dim {
		case DimDuration:
			return a.Value * 60, b.Value, nil
		case DimNumber:
			return a.Value * 0.001, b.Value, nil
		}
	}
	if b.Dim == DimAmbigM {
		switch a.Dim {
		case DimDuration:
			return a.Value, b.Value * 60, nil
		case DimNumber:
			return a.Value, b.Value * 0.001, nil
		}
	}
	// Allow comparing 0 across any dimension (e.g., http.timeout > 0 or limits.memory > 0).
	if a.Dim == DimNumber && a.Value == 0 {
		return 0, b.Value, nil
	}
	if b.Dim == DimNumber && b.Value == 0 {
		return a.Value, 0, nil
	}
	return 0, 0, fmt.Errorf("incompatible units: %q vs %q", a.Raw, b.Raw)
}

// FormatScaled returns a formatted string representing q multiplied by factor while preserving its unit.
func (q Quantity) FormatScaled(factor float64) string {
	scaled := q.RawNumber * factor
	if q.Unit == "" {
		return formatNumber(scaled)
	}
	// If the original was a composite Go duration (e.g. 1m30s), scale the duration directly.
	if q.Dim == DimDuration && !strings.HasSuffix(q.Raw, q.Unit) {
		return (time.Duration(q.Value * factor * float64(time.Second))).String()
	}
	// Verify raw was simple "<number><unit>" before reconstructing.
	if _, err := strconv.ParseFloat(strings.TrimSuffix(q.Raw, q.Unit), 64); err != nil && q.Dim == DimDuration {
		return (time.Duration(q.Value * factor * float64(time.Second))).String()
	}
	return formatNumber(scaled) + q.Unit
}

func formatNumber(v float64) string {
	if math.Abs(v-math.Round(v)) < 1e-9 {
		return strconv.FormatInt(int64(math.Round(v)), 10)
	}
	return strconv.FormatFloat(v, 'f', -1, 64)
}

func extractTrailingAlpha(s string) string {
	i := len(s)
	for i > 0 {
		b := s[i-1]
		if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '\xb5' || b == '\xce' {
			i--
			continue
		}
		break
	}
	// Handle UTF-8 'µ' (0xC2 0xB5) cleanly.
	trimmed := strings.TrimLeft(s[i:], "0123456789.-+")
	return trimmed
}
