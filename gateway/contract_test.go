//go:build darwin || linux

package gateway

import (
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/turnview"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

// contract maps a TypeScript interface of a client to the Go struct whose JSON
// the gateway sends. The clients list only the fields they render, so a
// TypeScript field with no Go counterpart is the drift that breaks a client at
// runtime; a Go field the client omits is fine.
var contract = []struct {
	file  string
	iface string
	typ   any
}{
	// Both clients speak to the same gateway; the phone lists more of it.
	{"../shared/conversation-summary.ts", "SummaryPage", store.Transcript{}},
	{"../shared/conversation-summary.ts", "SummaryRow", turnview.TurnView{}},
	{"../shared/conversation-summary.ts", "SummaryBlock", turnview.Block{}},
	{"../shared/conversation-summary.ts", "StepGroup", turnview.StepGroup{}},
	{"../app/web/src/lib/api.ts", "Ref", store.Ref{}},
	{"../app/web/src/lib/api.ts", "Session", store.Session{}},
	{"../app/web/src/lib/api.ts", "Usage", engine.TokenUsage{}},
	{"../app/web/src/lib/api.ts", "TranscriptEvent", engine.Event{}},
	{"../app/web/src/lib/api.ts", "Transcript", store.Transcript{}},
	{"../app/web/src/lib/api.ts", "SendResult", session.SendResult{}},
	{"../app/web/src/lib/api.ts", "QueuedMessage", store.QueuedMessage{}},

	{"../app/mobile/src/lib/api.ts", "Ref", store.Ref{}},
	{"../app/mobile/src/lib/api.ts", "Session", store.Session{}},
	{"../app/mobile/src/lib/api.ts", "Usage", engine.TokenUsage{}},
	{"../app/mobile/src/lib/api.ts", "PromptDisplay", engine.PromptDisplay{}},
	{"../app/mobile/src/lib/api.ts", "TranscriptEvent", engine.Event{}},
	{"../app/mobile/src/lib/api.ts", "Transcript", store.Transcript{}},
	{"../app/mobile/src/lib/api.ts", "WorkspaceMember", store.WorkspaceRef{}},
	{"../app/mobile/src/lib/api.ts", "WorkspaceGroup", store.WorkspaceGroup{}},
	{"../app/mobile/src/lib/api.ts", "ModelInfo", engine.Model{}},
	{"../app/mobile/src/lib/api.ts", "Catalog", engine.Catalog{}},
	{"../app/mobile/src/lib/api.ts", "MachineStatus", store.MachineStatus{}},
	{"../app/mobile/src/lib/api.ts", "MachineInfo", store.MachineInfo{}},
	{"../app/mobile/src/lib/api.ts", "UsageRow", pricedUsage{}},
	{"../app/mobile/src/lib/api.ts", "SessionCost", sessionCost{}},
	{"../app/mobile/src/lib/api.ts", "CostModel", costModel{}},
	{"../app/mobile/src/lib/api.ts", "SendResult", session.SendResult{}},
	{"../app/mobile/src/lib/api.ts", "SendOptions", sendRequest{}},
	{"../app/mobile/src/lib/api.ts", "NewSession", newRequest{}},
}

// clientOnly names fields a client adds to a served type for what it draws
// itself. They never travel on the wire, so Go has nothing to match.
var clientOnly = map[string]bool{
	"../app/mobile/src/lib/api.ts:NewSession.interactive":  true, // selects the route, never part of RunRequest
	"../app/mobile/src/lib/api.ts:TranscriptEvent.pending": true,
}

// TestClientsMatchTheWireFormat fails when a client declares a field the Go
// struct does not send, which would leave the field undefined at runtime and
// only show up as a missing value on a device.
func TestClientsMatchTheWireFormat(t *testing.T) {
	files := map[string]string{}
	for _, c := range contract {
		if _, ok := files[c.file]; ok {
			continue
		}
		body, err := os.ReadFile(c.file)
		if err != nil {
			t.Fatalf("read %s: %v", c.file, err)
		}
		files[c.file] = stripTSComments(string(body))
	}
	for _, c := range contract {
		fields := interfaceFields(t, files[c.file], c.file, c.iface)
		if len(fields) == 0 {
			t.Errorf("%s: interface %s has no fields", c.file, c.iface)
			continue
		}
		goFields := jsonFields(reflect.TypeOf(c.typ))
		for _, f := range fields {
			if goFields[f] || clientOnly[c.file+":"+c.iface+"."+f] {
				continue
			}
			t.Errorf("%s: %s.%s has no field %q in %T", c.file, c.iface, f, f, c.typ)
		}
	}
}

// jsonFields is the set of JSON names a struct sends, with embedded structs
// flattened as encoding/json flattens them.
func jsonFields(t reflect.Type) map[string]bool {
	out := map[string]bool{}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "-" {
			continue
		}
		if f.Anonymous && name == "" {
			for n := range jsonFields(f.Type) {
				out[n] = true
			}
			continue
		}
		if name == "" {
			name = f.Name
		}
		out[name] = true
	}
	return out
}

// memberLine matches a top-level member of an interface body: its name before
// the optional ? and the colon.
var memberLine = regexp.MustCompile(`^\s*(?:readonly\s+)?([A-Za-z_$][\w$]*)\??\s*:`)

// interfaceFields reads the member names of one export interface. Nested object
// types are skipped: depth counts the braces opened inside the body.
func interfaceFields(t *testing.T, src, file, name string) []string {
	t.Helper()
	head := regexp.MustCompile(`\bexport interface ` + regexp.QuoteMeta(name) + `\b`)
	loc := head.FindStringIndex(src)
	if loc == nil {
		t.Fatalf("%s: no interface %s", file, name)
	}
	rest := src[loc[1]:]
	open := strings.IndexByte(rest, '{')
	if open < 0 {
		t.Fatalf("%s: %s has no body", file, name)
	}
	depth := 0
	var fields []string
	for _, line := range strings.Split(rest[open:], "\n") {
		if depth == 1 {
			if m := memberLine.FindStringSubmatch(line); m != nil {
				fields = append(fields, m[1])
			}
		}
		depth += strings.Count(line, "{") - strings.Count(line, "}")
		if depth <= 0 {
			break
		}
	}
	return fields
}

// stripTSComments removes line and block comments, which may hold braces or
// colons that would otherwise confuse the interface reader.
func stripTSComments(src string) string {
	var b strings.Builder
	for i := 0; i < len(src); i++ {
		switch {
		case strings.HasPrefix(src[i:], "//"):
			for i < len(src) && src[i] != '\n' {
				i++
			}
			b.WriteByte('\n')
		case strings.HasPrefix(src[i:], "/*"):
			end := strings.Index(src[i+2:], "*/")
			if end < 0 {
				return b.String()
			}
			i += 2 + end + 1
			b.WriteByte('\n')
		default:
			b.WriteByte(src[i])
		}
	}
	return b.String()
}
