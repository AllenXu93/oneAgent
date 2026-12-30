// Package assistantprompts shares the creation form's templates with mobile.
package assistantprompts

import (
	_ "embed"
	"encoding/json"
)

//go:embed templates.json
var catalog []byte

type Template struct {
	Label   string
	Name    string
	Body    string
	Example string
}

// New returns independent drafts so editing a template never changes the next assistant.
func New() []Template {
	var drafts []Template
	if err := json.Unmarshal(catalog, &drafts); err != nil {
		panic(err)
	}
	return drafts
}
