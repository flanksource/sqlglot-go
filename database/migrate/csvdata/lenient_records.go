package csvdata

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

func readLenientRecords(body []byte, delimiter rune) ([][]cell, error) {
	input := strings.ReplaceAll(strings.ReplaceAll(string(body), "\r\n", "\n"), "\r", "\n")
	var records [][]cell
	var record lenientRecord
	lineNumber, startLine := 0, 1
	for line := range strings.Lines(input) {
		lineNumber++
		if !record.quoted {
			startLine = lineNumber
		}
		record.readLine(strings.TrimSuffix(line, "\n"), delimiter)
		if record.quoted {
			record.field.WriteByte('\n')
			continue
		}
		record.finishField()
		fields := record.fields
		record.fields = nil
		if len(records) > 0 {
			width := len(records[0])
			if width > 1 && len(fields) == 1 && fields[0].text == "" {
				continue
			}
			if len(fields) != width {
				return nil, fmt.Errorf("CSV line %d: got %d fields, want %d", startLine, len(fields), width)
			}
		}
		records = append(records, fields)
	}
	if record.quoted {
		return nil, fmt.Errorf("CSV line %d: unterminated quoted CSV field", startLine)
	}
	if len(records) == 0 {
		return nil, fmt.Errorf("missing CSV header")
	}
	return records, nil
}

type lenientRecord struct {
	fields []cell
	field  strings.Builder
	quoted bool
}

func (r *lenientRecord) readLine(line string, delimiter rune) {
	for len(line) > 0 {
		ch, width := utf8.DecodeRuneInString(line)
		line = line[width:]
		switch {
		case ch == '"':
			if r.quoted && strings.HasPrefix(line, `"`) {
				r.field.WriteByte('"')
				line = line[1:]
			} else {
				r.quoted = !r.quoted
			}
		case ch == delimiter && !r.quoted:
			r.finishField()
		default:
			r.field.WriteRune(ch)
		}
	}
}

func (r *lenientRecord) finishField() {
	// Apply blank and NULL rules to the decoded text regardless of quoting.
	r.fields = append(r.fields, cell{text: strings.TrimFunc(r.field.String(), func(ch rune) bool { return ch <= ' ' })})
	r.field.Reset()
}
