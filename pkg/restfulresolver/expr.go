package restfulresolver

import (
	"bytes"
	"encoding/json"
	"slices"

	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/pkg/errors"
)

// exprKey is the update block whose values are written to the query as raw SQL.
// Only application code may use it, so it is never accepted from a request body.
const exprKey = "$expr"

// maxJSONDepth is the nesting limit of encoding/json.
const maxJSONDepth = 10000

// maxPayloadDepth is the nesting limit of the content of a schema. Every level is
// parsed again with all levels in it, so the time grows with the depth.
const maxPayloadDepth = 200

var errPayloadTooDeep = errors.BadRequest("The request body has more than %d levels", maxPayloadDepth)

// jsonDepthExceeds reports whether arrays and objects are nested deeper than the
// limit. It does not check if the JSON is valid.
func jsonDepthExceeds(body []byte, limit int) bool {
	depth, inString := 0, false
	for i := 0; i < len(body); i++ {
		switch c := body[i]; {
		case inString && c == '\\':
			i++
		case c == '"':
			inString = !inString
		case inString:
		case c == '{' || c == '[':
			if depth++; depth > limit {
				return true
			}
		case c == '}' || c == ']':
			depth--
		}
	}

	return false
}

var errExprInBody = errors.BadRequest(exprKey + " is not allowed in the request body")

// containsExpr reports whether a decoded value has an $expr key at any level.
func containsExpr(value any) bool {
	switch v := value.(type) {
	case *entity.Entity:
		for pair := v.First(); pair != nil; pair = pair.Next() {
			if pair.Key == exprKey || containsExpr(pair.Value) {
				return true
			}
		}
	case []*entity.Entity:
		return slices.ContainsFunc(v, func(item *entity.Entity) bool { return containsExpr(item) })
	case map[string]any:
		for key, item := range v {
			if key == exprKey || containsExpr(item) {
				return true
			}
		}
	case []any:
		return slices.ContainsFunc(v, containsExpr)
	}

	return false
}

// rejectExprInBody returns an error if a JSON body has an $expr key at any level.
// It reads the tokens instead of a decoded value because decoding into an
// existing map merges duplicate keys, which a separate decoding would not show.
// Malformed JSON is left for the body parser to report.
func rejectExprInBody(body []byte) error {
	// A key can only match if it is written literally or with \u escapes.
	if !bytes.Contains(body, []byte(exprKey)) && !bytes.Contains(body, []byte(`\u`)) {
		return nil
	}

	if found, err := scanExprKey(json.NewDecoder(bytes.NewReader(body)), 0); err == nil && found {
		return errExprInBody
	}

	return nil
}

// scanExprKey reads one JSON value and reports whether it has an $expr key.
func scanExprKey(dec *json.Decoder, depth int) (bool, error) {
	token, err := dec.Token()
	if err != nil {
		return false, err
	}

	delim, ok := token.(json.Delim)
	if !ok || depth > maxJSONDepth {
		return false, nil
	}

	for dec.More() {
		if delim == '{' {
			key, err := dec.Token()
			if err != nil {
				return false, err
			}
			if key == exprKey {
				return true, nil
			}
		}

		if found, err := scanExprKey(dec, depth+1); found || err != nil {
			return found, err
		}
	}

	_, err = dec.Token()
	return false, err
}
