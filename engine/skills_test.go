package engine

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
)

// Each CLI looks for project skills in the directories Senate wrote its installed
// skills into for that CLI.
func TestProjectSkillDirs(t *testing.T) {
	cwd := filepath.Join("work", "project")
	want := map[string]string{
		"claude": filepath.Join(".claude", "skills"),
		"codex":  filepath.Join(".agents", "skills"),
		"agy":    filepath.Join(".agents", "skills"),
		"pi":     filepath.Join(".pi", "skills"),
	}
	for id, relative := range want {
		d, err := Lookup(id)
		if err != nil {
			t.Fatal(err)
		}
		got := ProjectSkillDirs(d, cwd)
		if !slices.Equal(got, []string{filepath.Join(cwd, relative)}) {
			t.Errorf("%s = %q", id, got)
		}
	}
	if got := ProjectSkillDirs(stubDriver{id: "stub"}, cwd); got != nil {
		t.Fatalf("a driver without project skills gave %q", got)
	}
}

// stubDriver is a driver that declares nothing optional.
type stubDriver struct{ id string }

func (d stubDriver) ID() string                                     { return d.id }
func (stubDriver) DisplayName() string                              { return "Stub" }
func (stubDriver) Command() string                                  { return "stub" }
func (stubDriver) Capabilities() Capabilities                       { return Capabilities{} }
func (stubDriver) Sessions() SessionFiles                           { return nil }
func (stubDriver) Models(context.Context, string, []string) Catalog { return Catalog{} }
func (stubDriver) Start(context.Context, Request, Sink) (*Turn, error) {
	return nil, ErrUnsupported
}
