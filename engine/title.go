package engine

import "strings"

// titleLimit is how much of the first user message a session title keeps, in bytes.
const titleLimit = 300

// Title condenses a user message into one line for lists: whitespace collapsed and
// cut to titleLimit bytes.
func Title(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	if len(text) > titleLimit {
		text = strings.ToValidUTF8(text[:titleLimit], "")
	}
	return text
}
