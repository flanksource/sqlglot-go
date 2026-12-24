package atlasdriver

import (
	"fmt"
	"math"
	"strconv"

	"github.com/zclconf/go-cty/cty"
)

// Heap reloptions in PostgreSQL 16–18, src/backend/access/common/reloptions.c.
// These are relation limits, not the limits of the similarly named GUCs.
var storageParams = map[string]struct {
	kind     string
	min, max int
}{
	"fillfactor":                            {"integer", 10, 100},
	"autovacuum_enabled":                    {"boolean", 0, 0},
	"autovacuum_vacuum_threshold":           {"integer", 0, math.MaxInt32},
	"autovacuum_vacuum_insert_threshold":    {"integer", -1, math.MaxInt32},
	"autovacuum_vacuum_max_threshold":       {"integer", -1, math.MaxInt32}, // PG 18+
	"autovacuum_analyze_threshold":          {"integer", 0, math.MaxInt32},
	"autovacuum_vacuum_cost_limit":          {"integer", 1, 10_000},
	"autovacuum_freeze_min_age":             {"integer", 0, 1_000_000_000},
	"autovacuum_multixact_freeze_min_age":   {"integer", 0, 1_000_000_000},
	"autovacuum_freeze_max_age":             {"integer", 100_000, 2_000_000_000},
	"autovacuum_multixact_freeze_max_age":   {"integer", 10_000, 2_000_000_000},
	"autovacuum_freeze_table_age":           {"integer", 0, 2_000_000_000},
	"autovacuum_multixact_freeze_table_age": {"integer", 0, 2_000_000_000},
	"autovacuum_vacuum_cost_delay":          {"number", 0, 100},
	"autovacuum_vacuum_scale_factor":        {"number", 0, 100},
	"autovacuum_vacuum_insert_scale_factor": {"number", 0, 100},
	"autovacuum_analyze_scale_factor":       {"number", 0, 100},
}

// ValidateStorageParam accepts only managed names and canonical SQL literals.
// An empty value explicitly resets a managed option to its default.
func ValidateStorageParam(name, value string) error {
	p, ok := storageParams[name]
	if !ok {
		return fmt.Errorf("unsupported storage parameter %q", name)
	}
	if value == "" {
		return nil
	}
	if p.kind == "boolean" {
		if value != "true" && value != "false" {
			return fmt.Errorf("%s must be true or false", name)
		}
		return nil
	}
	n, err := strconv.ParseFloat(value, 64)
	if err != nil || math.IsNaN(n) || n < float64(p.min) || n > float64(p.max) ||
		(p.kind == "integer" && math.Trunc(n) != n) || storageNumber(n) != value {
		return fmt.Errorf("%s must be a canonical %s between %d and %d", name, p.kind, p.min, p.max)
	}
	return nil
}

func storageNumber(n float64) string {
	if n == 0 { // Normalize negative zero.
		return "0"
	}
	return strconv.FormatFloat(n, 'f', -1, 64)
}

func storageValue(name string, v cty.Value) (string, error) {
	var value string
	switch {
	case !v.IsKnown():
		return "", fmt.Errorf("%s must be known", name)
	case v.IsNull(): // RESET
	case v.Type() == cty.Bool:
		value = strconv.FormatBool(v.True())
	case v.Type() == cty.Number:
		n := v.AsBigFloat()
		if storageParams[name].kind == "integer" && !n.IsInt() {
			return "", fmt.Errorf("%s must be an integer", name)
		}
		f, _ := n.Float64()
		if f == 0 && n.Sign() != 0 {
			return "", fmt.Errorf("%s is out of range", name)
		}
		value = storageNumber(f)
	default:
		return "", fmt.Errorf("%s must be a number, boolean or null", name)
	}
	return value, ValidateStorageParam(name, value)
}
