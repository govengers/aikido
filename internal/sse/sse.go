// Package sse reads the lines of a server-sent event stream, the format the
// streaming endpoints of OpenRouter, the Codex backend and Mistral's speech
// API answer in.
package sse

import "strings"

// Data returns the payload of a `data:` line. Blank lines, comment lines
// (OpenRouter sends `: OPENROUTER PROCESSING` as a keepalive), other fields
// such as `event:` and empty payloads are not payloads.
func Data(line string) (string, bool) {
	data, isData := strings.CutPrefix(strings.TrimRight(line, "\r"), "data:")
	if !isData {
		return "", false
	}
	payload := strings.TrimSpace(data)
	return payload, payload != ""
}
