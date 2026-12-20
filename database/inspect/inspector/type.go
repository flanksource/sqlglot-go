package inspector

import (
	"fmt"
	"strings"
)

// sqlServerType is a type as sys.parameters and sys.types describe it.
// MaxLength is in bytes, -1 for (max).
type sqlServerType struct {
	Name        string
	Schema      string
	UserDefined bool
	MaxLength   int
	Precision   int
	Scale       int
}

// Spelling is the type as a declaration writes it. A user-defined type (a
// table type or an alias type) is named by its schema and takes no arguments.
func (t sqlServerType) Spelling() string {
	if t.UserDefined {
		return t.Schema + "." + t.Name
	}
	switch strings.ToLower(t.Name) {
	case "varchar", "char", "varbinary", "binary":
		return t.withLength(t.MaxLength)
	case "nvarchar", "nchar":
		return t.withLength(t.MaxLength / 2)
	case "decimal", "numeric":
		return fmt.Sprintf("%s(%d,%d)", t.Name, t.Precision, t.Scale)
	case "datetime2", "datetimeoffset", "time":
		return fmt.Sprintf("%s(%d)", t.Name, t.Scale)
	}
	return t.Name
}

func (t sqlServerType) withLength(length int) string {
	if t.MaxLength == -1 {
		return t.Name + "(max)"
	}
	return fmt.Sprintf("%s(%d)", t.Name, length)
}
