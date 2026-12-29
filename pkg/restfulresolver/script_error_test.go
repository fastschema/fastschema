package restfulresolver

import (
	"strings"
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
		"Error: a\n    at <eval> (<input>:1:8)\n    at f (x/plugin.js)\n":                         "Error: a\n    at <eval> (<input>:1:8)\n    at f (x/plugin.js)\n",
		"Error: a\n    at f (<evalScript>:1:8)\n    at <anonymous> (x/plugin.js:1:2)\n":           "Error: a",
		"ReferenceError: could not load module filename '/x/y.js'\n":                              "",
		"hook: SyntaxError: circular reference when looking for export 'a' in module 'x/y.js'":    "",
		"Error: functionProxy [3]: broken\ngoroutine 7 [running]:\nruntime/debug.Stack()\n\tx.go": "",
		"Error: could not load module 'orders', it is turned off":                                 "Error: could not load module 'orders', it is turned off",
	} {
		assert.Equal(t, want, withoutScriptPlaces(message), message)
	}

	for _, joined := range []string{"role update error: %s, rollback error: <nil>", "commit error: hook: %s, rollback error: sql: closed"} {
		frames := "Error: no\n    at refuse (data/plugins/a b/plugin.js:2:37)\n    at call (native)\n"
		want := strings.Replace(joined, "%s", "Error: no\n", 1)
		assert.Equal(t, want, withoutScriptPlaces(strings.Replace(joined, "%s", frames, 1)))
	}

	for _, message := range []string{ // sent on purpose
		"Error: Schedule:\n    at 10:30:00\n    at 11:30:15\nend", "Tour starts    at 10:30:00", "Price list:\n    at 12:30:45",
		"Error: SyntaxError: in module 'orders'", "SyntaxError: in module 'orders'", "ReferenceError: x could not load module 'a'",
		"File C:\\data\\a.txt:3:5 is missing", "see /srv/app/plugin.js:10:2", "Meet\n    at office (room:1:2)\nbye",
		"goroutine 5 [running]", "goroutine count is 5", "ends with newline\n", "two\nlines: a:b\n  indented", "10:30\n    at 5:6:7\n",
		"Doors open:\n    at Berlin (10:30:00)", "Tour starts    at Berlin (10:30:00)", "Slots:\n    at room (A:1:2)",
	} {
		assert.Equal(t, message, withoutScriptPlaces(message))
		assert.Equal(t, message, withoutScriptPlaces(message+"\n    at f (x/plugin.js:1:2)\n    at call (native)\n"), message)
		assert.Equal(t, message+"\n: more", withoutScriptPlaces(message+"\n    at f (x/plugin.js:1:2)\n    at call (native)\n: more"), message)
	}
	for _, message := range []string{
		"SyntaxError: Could not find export 'a' in module 'x/y.js'", "SyntaxError: export 'a' in module 'x.js' is ambiguous",
		"SyntaxError: circular import: binding 'a' is not resolvable in module 'x.js'", "ReferenceError: could not load file: x.js",
		"ReferenceError: could not load JSON module filename 'x.json'", "ReferenceError: could not load 'data/none.js'",
	} {
		assert.Empty(t, withoutScriptPlaces("hook: "+message+"\n"), message)
	}

	err := &errors.Error{Status: 400, Code: "C", Message: "a\n    at f (x.js:1:2)", Detail: "b\n    at f (x.js:1:2)", Data: 5}
	assert.Equal(t, &errors.Error{Status: 400, Code: "C", Message: "a", Detail: "b", Data: 5}, publicError(err))
	assert.Equal(t, "[C] a: b", publicMessage(err))
	assert.Equal(t, "Internal Server Error", publicMessage(errors.New("ReferenceError: could not load module 'x.js'")))
}
