package csvdata

import (
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

func (c column) bind(value any) (any, error) {
	if value == nil {
		return nil, nil
	}
	text := value.(string)
	if text == "" && !contains([]string{"nvarchar", "varchar", "nchar", "char", "text", "ntext"}, c.Type) {
		return nil, fmt.Errorf("empty string is incompatible with %s", c.Type)
	}
	switch c.Type {
	case "decimal", "numeric":
		return decimalText(text, c.Type)
	case "uniqueidentifier":
		if len(text) != 36 {
			return nil, fmt.Errorf("expected a 36-character UUID")
		}
		id, err := uuid.Parse(text)
		if err != nil {
			return nil, fmt.Errorf("invalid UUID")
		}
		return id.String(), nil
	case "binary", "varbinary", "image":
		data, ok := strings.CutPrefix(text, "0x")
		if !ok {
			return nil, fmt.Errorf("binary value requires 0x-prefixed hex")
		}
		binary, err := hex.DecodeString(data)
		if err != nil {
			return nil, fmt.Errorf("invalid hex value")
		}
		return binary, nil
	case "bit":
		switch strings.ToLower(text) {
		case "0", "false":
			return false, nil
		case "1", "true":
			return true, nil
		default:
			return nil, fmt.Errorf("expected a bit value")
		}
	default:
		return text, nil
	}
}

var decimalMantissa = regexp.MustCompile(`^[+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)$`)

func decimalText(text, kind string) (string, error) {
	input := strings.TrimSpace(text)
	marker := strings.IndexAny(input, "eE")
	if marker < 0 || !decimalMantissa.MatchString(input[:marker]) {
		return text, nil
	}
	value, err := decimal.NewFromString(input)
	if err != nil {
		return "", fmt.Errorf("invalid %s in scientific notation", kind)
	}
	if value.IsZero() {
		return "0", nil
	}
	// Bound the zero padding before expanding compact input. SQL Server applies
	// the destination precision and scale to the resulting exact decimal text.
	const maxPadding = 4000
	if exponent := value.Exponent(); exponent < -maxPadding || exponent > maxPadding {
		return "", fmt.Errorf("%s exponent is too large to expand", kind)
	}
	return value.String(), nil
}
