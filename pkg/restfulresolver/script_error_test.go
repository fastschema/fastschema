package restfulresolver

import (
	"testing"

	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/stretchr/testify/assert"
)

func TestWithoutScriptPlaces(t *testing.T) {
	for message, want := range map[string]string{
		"":                        "",
		"no disk\n":               "no disk\n",
		"open at 10:30":           "open at 10:30",
		"text\n    at noon 12:30": "text\n    at noon 12:30",
		"Error: a\n    at f (x/plugin.js:1:2)\n    at async g (x/plugin.js:3:4)\n":                "Error: a",
		"Error: a\n    at f (x/plugin.js:1:2)\n\n    at call (native)\n":                          "Error: a",
		"hook: Error: a\n    at get value (C:/a (b)/plugin.js:1:2)\n: more":                       "hook: Error: a\n: more",
		"SyntaxError: a\n    at <input>:1:8\n    at x/my file.js:3:5":                             "SyntaxError: a",
		"ReferenceError: could not load module filename '/x/y.js'\n":                              "",
		"hook: SyntaxError: circular reference when looking for export 'a' in module 'x/y.js'":    "",
		"Error: functionProxy [3]: broken\ngoroutine 7 [running]:\nruntime/debug.Stack()\n\tx.go": "",
		"Error: could not load module 'orders', it is turned off":                                 "Error: could not load module 'orders', it is turned off",
	} {
		assert.Equal(t, want, withoutScriptPlaces(message), message)
	}

	err := &errors.Error{Status: 400, Code: "C", Message: "a\n    at f (x.js:1:2)", Detail: "b\n    at f (x.js:1:2)", Data: 5}
	assert.Equal(t, &errors.Error{Status: 400, Code: "C", Message: "a", Detail: "b", Data: 5}, publicError(err))
	assert.Equal(t, "[C] a: b", publicMessage(err))
	assert.Equal(t, "Internal Server Error", publicMessage(errors.New("ReferenceError: could not load module 'x.js'")))
}
