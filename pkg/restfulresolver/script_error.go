package restfulresolver

import (
	"regexp"
	"strings"
)

// The errors of plugins only are texts, which hooks and services put into other texts.
// So the lines about the place in the code are found by their form.
var (
	// scriptFrames are lines such as "    at name (file.js:1:2)" and "    at name (native)".
	// The first one can follow a text in the same line.
	scriptFrames = regexp.MustCompile(`(?m) {4}at (?:.*\((?:native|.*:\d+:\d+)\)|.*:\d+:\d+)$\n?`)
	// scriptInternals are texts that have a path or the stack of the server in the middle.
	scriptInternals = regexp.MustCompile(
		`(?m)^goroutine \d+ \[|(?:Reference|Syntax)Error: .*(?:could not load .*'|could not load file: |module ')`,
	)
)

// withoutScriptPlaces removes the places in the code of a plugin from a message. It
// returns an empty text if the message is only useful for the developer of the plugin.
func withoutScriptPlaces(message string) string {
	if scriptInternals.MatchString(message) {
		return ""
	}

	text := scriptFrames.ReplaceAllString(message, "")
	if text == message {
		return message
	}

	return strings.TrimRight(text, "\n")
}
