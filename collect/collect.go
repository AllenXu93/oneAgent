// Package collect gathers the session files of every registered CLI, whoever started
// the session. What each CLI's files look like is its driver's business; this package
// holds the generic parts: incremental reads, positions and titles.
package collect

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/engine"
)

const titleLimit = 300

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
}

// Discover lists the session files on this machine.
func Discover(cfg config.Config) ([]Source, error) {
	var sources []Source
	for _, driver := range engine.All() {
		files := driver.Sessions()
		if files == nil {
			continue
		}
		found, err := files.Discover(cfg.SessionRoot(driver.ID(), files.DefaultRoot()))
		if err != nil {
			return nil, err
		}
		for _, source := range found {
			source.Engine = driver.ID()
			sources = append(sources, source)
		}
	}
	return sources, nil
}

// Read returns up to limit lines' worth of records after offset, and the next offset.
// A line without its newline is still being written and is left for the next read.
func Read(source Source, offset int64, limit int, meta *Meta) ([]Record, int64, error) {
	if source.CWD != "" {
		meta.CWD = source.CWD
	}
	driver, err := engine.Lookup(source.Engine)
	if err != nil {
		return nil, offset, err
	}
	files := driver.Sessions()
	if files == nil {
		return nil, offset, fmt.Errorf("%s 没有原生会话文件", source.Engine)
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
		model, effort := meta.Model, meta.Effort
		events, at := files.ParseLine(line, meta)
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
		for index, event := range events {
			event.Time = at
			// A slash command says little, so the first real message replaces it.
			if event.Type == "user" && (meta.Title == "" || (strings.HasPrefix(meta.Title, "/") && !strings.HasPrefix(event.Text, "/"))) {
				meta.Title = title(event.Text)
			}
			// Only the cut content is stored; the full text stays in the CLI's file.
			records = append(records, Record{Offset: offset, Index: index, Event: engine.Trim(event)})
		}
		offset += int64(len(line))
	}
	return records, offset, nil
}

func title(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	if len(text) > titleLimit {
		text = strings.ToValidUTF8(text[:titleLimit], "")
	}
	return text
}
