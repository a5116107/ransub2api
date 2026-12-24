package httputil

import (
	"encoding/json"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"
)

// DecodeFields consumes the supplied map. Only listed optional keys may be
// absent. Missing and null values must never silently turn a rate into zero.
func DecodeFields(c *gin.Context, fields map[string]any, optional ...string) bool {
	dec := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 16<<10))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return false
	}
	for dec.More() {
		tok, err := dec.Token()
		key, ok := tok.(string)
		if err != nil || !ok || fields[key] == nil {
			return false
		}
		var raw json.RawMessage
		if dec.Decode(&raw) != nil || string(raw) == "null" {
			return false
		}
		if _, number := fields[key].(*json.Number); number && raw[0] == '"' {
			return false
		}
		if json.Unmarshal(raw, fields[key]) != nil {
			return false
		}
		delete(fields, key)
	}
	for _, key := range optional {
		delete(fields, key)
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') || len(fields) != 0 {
		return false
	}
	_, err := dec.Token()
	return err == io.EOF
}
