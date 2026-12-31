// Package layers checks the dependency rules of docs/driver-and-sync.md section 2.
package layers

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const module = "github.com/AllenXu93/oneAgent/"

// pkg is one package directory with its non-test files.
type pkg struct {
	path    string // relative to the module, such as "store/postgres"
	imports map[string]token.Pos
	files   []*ast.File
	fset    *token.FileSet
}

func load(t *testing.T) []pkg {
	t.Helper()
	root := filepath.Join("..", "..")
	byDir := map[string]*pkg{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		// .claude holds the tool's own worktrees, which are copies of the module and not
		// part of it.
		if d.IsDir() && (d.Name() == ".git" || d.Name() == ".claude" || d.Name() == "scripts" || d.Name() == "docs") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		p := byDir[rel]
		if p == nil {
			p = &pkg{path: filepath.ToSlash(rel), imports: map[string]token.Pos{}, fset: token.NewFileSet()}
			byDir[rel] = p
		}
		file, err := parser.ParseFile(p.fset, path, nil, 0)
		if err != nil {
			return err
		}
		p.files = append(p.files, file)
		for _, spec := range file.Imports {
			name, _ := strconv.Unquote(spec.Path.Value)
			p.imports[name] = spec.Pos()
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	pkgs := []pkg{}
	for _, p := range byDir {
		pkgs = append(pkgs, *p)
	}
	slices.SortFunc(pkgs, func(a, b pkg) int { return strings.Compare(a.path, b.path) })
	return pkgs
}

// internal returns the module packages p imports, relative to the module.
func (p pkg) internal() []string {
	var out []string
	for name := range p.imports {
		if rest, ok := strings.CutPrefix(name, module); ok {
			out = append(out, rest)
		}
	}
	slices.Sort(out)
	return out
}

// isLibrary reports whether a package is meant to be called by programs. The entry
// points (cli, cmd, the desktop app and its assistant supervisor) and test helpers are not.
func isLibrary(path string) bool {
	return path != "app/cli" && path != "app/desktop" && path != "app/desktop/cmd/assistant" &&
		!strings.HasPrefix(path, "cmd") && !strings.HasPrefix(path, "internal")
}

func TestLibrariesDoNotReachTheEntryPoint(t *testing.T) {
	for _, p := range load(t) {
		if !isLibrary(p.path) {
			continue
		}
		for _, name := range []string{module + "app/cli", "flag"} {
			if _, bad := p.imports[name]; bad {
				t.Errorf("%s imports %s: libraries take parameters and return values, and leave flags to cli", p.path, name)
			}
		}
	}
}

// The client side of the daemon must stay usable without the server: a program
// that only calls the local socket should not compile collection, upload,
// gateways or stores. daemonctl is shared with the server, so it is held to the
// same rule.
func TestDaemonClientsDoNotImportTheServer(t *testing.T) {
	found := 0
	for _, p := range load(t) {
		if p.path != "pkg/daemonclient" && p.path != "pkg/daemonctl" {
			continue
		}
		found++
		for _, name := range p.internal() {
			if name == "daemon" || strings.HasPrefix(name, "app/") {
				t.Errorf("%s imports %s; the client side must not pull in the server or an entry point", p.path, name)
			}
		}
	}
	if found != 2 {
		t.Fatalf("found %d of 2 client packages", found)
	}
}

// The driver and result contracts sit below the stores and orchestration.
// turnview is one of those contracts: it projects engine events and prices,
// and the store's transcript carries its folded rows.
func TestLowerLayersImportNothingAbove(t *testing.T) {
	allowed := map[string][]string{
		// testwait is a leaf: it imports the standard library only, and caps the
		// intervals a driver keeps for a real CLI.
		// Message and action contracts are leaves. Native codecs may use
		// them without depending on orchestration, storage or the registry.
		"engine/driver/message": {},
		"engine/driver/action":  {},
		"engine/driver/claude":  {"engine/driver/action"},
		"engine/driver/acp":     {"engine/driver/action"},
		"engine/driver/codex":   {"engine/driver/message", "engine/driver/action"},
		"engine/driver/pi":      {"engine/driver/message", "engine/driver/action"},
		"engine":                {"internal/testwait", "engine/driver/message", "engine/driver/action", "engine/driver/codex", "engine/driver/pi", "engine/driver/acp", "engine/driver/claude"},
		"pkg/gatewayhttp":       {},
		"pkg/turnreview":        {},
		"pkg/pullreview":        {},
		"pkg/pricing":           {"engine"},
		"pkg/turnview":          {"engine", "pkg/pricing"},
		"pkg/turnresult":        {"pkg/turnreview"},
		"store":                 {"engine", "pkg/turnresult", "pkg/pullreview", "pkg/turnview"},
		"store/postgres":        {"engine", "store", "pkg/turnresult"},
		"store/local":           {"engine", "store", "pkg/turnresult"},
	}
	found := 0
	for _, p := range load(t) {
		ok, checked := allowed[p.path]
		if !checked {
			continue
		}
		found++
		for _, name := range p.internal() {
			if !slices.Contains(ok, name) {
				t.Errorf("%s imports %s, which is above it (allowed: %v)", p.path, name, ok)
			}
		}
	}
	if found != len(allowed) {
		t.Fatalf("found %d of %d lower packages", found, len(allowed))
	}
}

// entryPoints are library files that take over the process. A host's main calls
// session.ServeWorkerIfRequested so its own binary can run as a worker, and that means
// reading os.Args and exiting. Keep this list to that handover and nothing else.
var entryPoints = map[string]bool{"session/serve.go": true}

// Libraries return data and errors. Printing, reading os.Args and exiting belong to
// the entry point.
func TestLibrariesDoNotPrintOrExit(t *testing.T) {
	banned := map[string]bool{
		"os.Args": true, "os.Exit": true, "os.Stdout": true, "os.Stderr": true, "os.Stdin": true,
		"fmt.Print": true, "fmt.Printf": true, "fmt.Println": true,
	}
	for _, p := range load(t) {
		if !isLibrary(p.path) {
			continue
		}
		for _, file := range p.files {
			rel := p.path + "/" + filepath.Base(p.fset.Position(file.Pos()).Filename)
			if entryPoints[rel] {
				continue
			}
			ast.Inspect(file, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if id, ok := sel.X.(*ast.Ident); ok && banned[id.Name+"."+sel.Sel.Name] {
					t.Errorf("%s: %s.%s in a library", p.fset.Position(sel.Pos()), id.Name, sel.Sel.Name)
				}
				return true
			})
		}
	}
}
