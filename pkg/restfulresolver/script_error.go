package restfulresolver

import "regexp"

// The errors of plugins only are texts, which hooks and services put into other texts.
// So the lines about the place in the code are found by their form. A plugin can also send
// a text that looks similar, for example with a time, so the form is strict. Only a line
// at the end such as "    at once (native)" or "    at a.b:1:2" is not told apart.
var (
	// lastFrames are the lines at the end, such as "    at name (file.js:1:2)",
	// "    at name (native)" and "    at file.js:1:2", and the line break before them.
	lastFrames = regexp.MustCompile(
		`\n?(?: {4}at (?:.+ \((?:native|(?:.*\.\w+|<\w+>):\d+:\d+)\)|(?:.*\.\w+|<\w+>):\d+:\d+)(?:\n+|$))+$`,
	)
	// innerFrames are such lines before another text. The first one can follow a text in
	// the same line.
	innerFrames = regexp.MustCompile(`(?m) {4}at .+ \((?:native|.*\.\w+:\d+:\d+)\)$\n?`)
	// scriptInternals are texts that have a path or the stack of the server in the middle.
	scriptInternals = regexp.MustCompile(
		`(?m)^goroutine \d+ \[[^\]]+\]:$|ReferenceError: could not load |` +
			`SyntaxError: (?:Could not find export|export|circular (?:import|reference)).*' .*in module '`,
	)
)

// withoutScriptPlaces removes the places in the code of a plugin from a message. It
// returns an empty text if the message is only useful for the developer of the plugin.
func withoutScriptPlaces(message string) string {
	if scriptInternals.MatchString(message) {
		return ""
	}

	return innerFrames.ReplaceAllString(lastFrames.ReplaceAllString(message, ""), "")
}
