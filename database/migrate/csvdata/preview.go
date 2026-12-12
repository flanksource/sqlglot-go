package csvdata

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// RowPreview contains display values for interactive review outside the saved artifact.
type RowPreview struct {
	Action string
	Key    string
	Source string
	Fields []FieldPreview
}

type FieldPreview struct {
	Column string
	Before string
	After  string
}

type TablePreview struct {
	Route string
	Plan  TablePlan
	Rows  []RowPreview
}

type tablePreviewKey struct{}

func WithTablePreview(ctx context.Context, report func(TablePreview)) context.Context {
	return context.WithValue(ctx, tablePreviewKey{}, report)
}

func (w *tableWork) addPreview(state rowState, action, source string, fields []string) {
	if w.previewLimit <= 0 || w.previewCounts[action] >= w.previewLimit {
		return
	}
	if w.previewCounts == nil {
		w.previewCounts = make(map[string]int)
	}
	columns := make(map[string]string, len(w.meta.Columns))
	for _, col := range w.meta.Columns {
		columns[col.Name] = col.Type
	}
	keyValues := state.desired
	if action == "delete" {
		keyValues = state.existing
	}
	keys := make([]string, 0, len(w.key))
	for _, key := range w.key {
		keys = append(keys, key+"="+previewValue(keyValues[key], columns[key]))
	}
	row := RowPreview{Action: action, Key: strings.Join(keys, ", "), Source: source}
	for _, name := range fields {
		field := FieldPreview{Column: name}
		if action != "insert" {
			field.Before = previewValue(state.existing[name], columns[name])
		}
		if action != "delete" {
			field.After = previewValue(state.desired[name], columns[name])
		}
		row.Fields = append(row.Fields, field)
	}
	w.previews = append(w.previews, row)
	w.previewCounts[action]++
}

func previewValue(value any, sqlType string) string {
	switch v := value.(type) {
	case nil:
		return "NULL"
	case string:
		return previewText(v)
	case []byte:
		switch sqlType {
		case "binary", "varbinary", "image", "timestamp", "rowversion":
			if len(v) > 256 {
				return fmt.Sprintf("0x%X…", v[:256])
			}
			return fmt.Sprintf("0x%X", v)
		case "decimal", "numeric", "money", "smallmoney":
			return string(v)
		default:
			return previewText(string(v))
		}
	case time.Time:
		return v.Format(time.RFC3339Nano)
	default:
		return fmt.Sprint(v)
	}
}

func previewText(value string) string {
	if len(value) > 512 {
		return strconv.Quote(strings.ToValidUTF8(value[:512], "")) + "…"
	}
	return strconv.Quote(value)
}
