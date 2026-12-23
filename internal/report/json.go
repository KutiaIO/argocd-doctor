package report

import (
	"encoding/json"
	"io"
)

// JSON writes a report or a comparison for other programs.
func JSON(w io.Writer, v any) error {
	e := json.NewEncoder(w)
	e.SetEscapeHTML(false)
	e.SetIndent("", "  ")
	return e.Encode(v)
}
