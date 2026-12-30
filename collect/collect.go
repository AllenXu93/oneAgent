// Package collect gathers the session files of every registered CLI, whoever started
// the session. What each CLI's files look like is its driver's business; this package
// holds the generic parts: incremental reads, positions and titles.
package collect

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/engine"
)

// Source is one session's file.
type Source = engine.SessionFile

// Meta accumulates a session's metadata across incremental reads.
type Meta = engine.SessionMeta

// Record is an event with its position. (Offset, Index) identifies it, so writing the
// same record twice has no effect.
type Record struct {
	Offset int64
	Index  int
	Event  engine.Event
	// ClientMessageID links the previously collected user event at this position.
	ClientMessageID string
}

// Root is one driver's configured session storage.
type Root struct {
	Engine string
	Path   string
	Files  engine.SessionFiles
}

func Roots(cfg config.Config) []Root {
	var roots []Root
	for _, driver := range engine.All() {
		if files := driver.Sessions(); files != nil {
			path := cfg.SessionRoot(driver.ID(), files.DefaultRoot())
			if absolute, err := filepath.Abs(path); err == nil {
				path = absolute
			}
			roots = append(roots, Root{Engine: driver.ID(), Path: path, Files: files})
		}
	}
	return roots
}

func (r Root) Discover() ([]Source, error) {
	files, err := r.Files.Discover(r.Path)
	for i := range files {
		files[i].Engine = r.Engine
	}
	return files, err
}

// Discover lists the session files on this machine.
func Discover(cfg config.Config) ([]Source, error) {
	var sources []Source
	var failures []error
	for _, root := range Roots(cfg) {
		files, err := root.Discover()
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", root.Engine, err))
		}
		sources = append(sources, files...)
	}
	return sources, errors.Join(failures...)
}

// EffectiveState is the state to store for a source: what a source outside the file
// says when it says something, otherwise what the file's last line implied.
func EffectiveState(source Source, meta Meta) string {
	if source.State != "" {
		return source.State
	}
	return meta.StateFromFile
}

// Open opens a driver's native transcript, decompressing it when necessary.
func Open(source Source) (io.ReadCloser, error) {
	driver, err := engine.Lookup(source.Engine)
	if err != nil {
		return nil, err
	}
	files := driver.Sessions()
	if files == nil {
		return nil, fmt.Errorf("%s has no native session files", source.Engine)
	}
	return files.Open(source.Path)
}

// Read returns up to limit lines' worth of records after offset, and the next offset.
// A line without its newline is still being written and is left for the next read.
func Read(source Source, offset int64, limit int, meta *Meta) ([]Record, int64, error) {
	return read(source, offset, limit, meta, nil)
}

// ReadMatching is Read over only the lines match accepts. A second pass looking
// for one kind of content uses it to skip parsing the rest of a large file.
func ReadMatching(source Source, offset int64, limit int, meta *Meta, match func([]byte) bool) ([]Record, int64, error) {
	return read(source, offset, limit, meta, match)
}

func read(source Source, offset int64, limit int, meta *Meta, match func([]byte) bool) ([]Record, int64, error) {
	if source.Engine == "codex" && source.NativeID != "" {
		meta.NativeID = source.NativeID
	}
	if source.CWD != "" {
		meta.CWD = source.CWD
	}
	// A file that belongs to a parent session is a subagent's transcript, whose
	// lines the driver may mark differently from a session's own.
	meta.Subagent = source.Parent != ""
	// The name the CLI keeps for the session outranks a title read from its file.
	if source.Title != "" {
		meta.Title = source.Title
	}
	// A CLI that tracks a running turn outside the file knows better than the lines,
	// where every finished step looks like the end of the turn. What the file implied
	// is kept, so the state returns to it when the outside source says nothing.
	parsed := false
	defer func() {
		source.ApplyProject(meta)
		if parsed {
			meta.StateFromFile = meta.State
		}
		if state := EffectiveState(source, *meta); state != "" {
			meta.State = state
		}
	}()
	driver, err := engine.Lookup(source.Engine)
	if err != nil {
		return nil, offset, err
	}
	files := driver.Sessions()
	if files == nil {
		return nil, offset, fmt.Errorf("%s has no native session files", source.Engine)
	}
	input, err := files.Open(source.Path)
	if err != nil {
		return nil, offset, err
	}
	defer input.Close()
	if seeker, ok := input.(io.Seeker); ok {
		if _, err = seeker.Seek(offset, io.SeekStart); err != nil {
			return nil, offset, err
		}
	} else if _, err = io.CopyN(io.Discard, input, offset); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, offset, nil
		}
		return nil, offset, err
	}
	reader := bufio.NewReader(input)
	var records []Record
	for lines := 0; lines < limit; lines++ {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			if errors.Is(err, io.EOF) {
				return records, offset, nil
			}
			return records, offset, err
		}
		if match != nil && !match(line) {
			offset += int64(len(line))
			continue
		}
		model, effort := meta.Model, meta.Effort
		events, at := files.ParseLine(line, meta)
		parsed = true
		if meta.Started.IsZero() {
			meta.Started = at
		}
		// A change is a status event before the line's own events: model first.
		if meta.Effort != effort {
			events = append([]engine.Event{{Type: engine.TypeNotice, Text: "effort: " + meta.Effort}}, events...)
		}
		if meta.Model != model {
			events = append([]engine.Event{{Type: engine.TypeNotice, Text: "model: " + meta.Model}}, events...)
		}
		if source.Engine == "codex" && match == nil {
			row := meta.CodexUserRow
			prompt := meta.CodexPrompt
			if row.Completed && prompt != nil && prompt.TurnID == row.TurnID && prompt.Index >= 0 {
				if row.ClientID != "" {
					records = append(records, Record{Offset: prompt.Offset, Index: prompt.Index, ClientMessageID: row.ClientID})
				}
				meta.CodexPrompt = nil
			}
		}
		for index, event := range events {
			if event.Type == engine.TypeUser && source.Engine == "codex" && match == nil {
				turn := meta.CodexUserRow.TurnID
				switch {
				case turn == "":
					meta.CodexPrompt = nil
				case meta.CodexPrompt != nil && meta.CodexPrompt.TurnID == turn:
					// Two unconfirmed user rows in this turn cannot be attributed by position.
					meta.CodexPrompt = &engine.CodexPromptPosition{TurnID: turn, Index: -1}
				default:
					meta.CodexPrompt = &engine.CodexPromptPosition{TurnID: turn, Offset: offset, Index: index}
				}
			}
			event.Time = at
			// A slash command says little, so the first real message replaces it.
			if event.Type == "user" && (meta.Title == "" || (strings.HasPrefix(meta.Title, "/") && !strings.HasPrefix(event.Text, "/"))) {
				if source.Engine == "codex" {
					meta.Title = engine.CodexTitle(event.Text)
				} else {
					meta.Title = engine.PromptTitle(source.Engine, event.Text)
				}
			}
			// Only the cut content is stored; the full text stays in the CLI's file.
			records = append(records, Record{Offset: offset, Index: index, Event: engine.Trim(event)})
		}
		offset += int64(len(line))
	}
	return records, offset, nil
}
