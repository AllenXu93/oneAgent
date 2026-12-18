package engine

import (
	"context"
	"database/sql"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

func sameFileStamp(a, b os.FileInfo) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

// refreshAgy reads Agy's local conversation SQLite database for context window
// limits and native token breakdown counters. Prompt text never leaves the reader.
func (r *TranscriptContext) refreshAgy(ctx context.Context, rootDir, native string) ContextInventory {
	if native == "" || filepath.Base(native) != native || native == "." || native == ".." {
		return ContextInventory{}
	}
	dbPath := filepath.Join(rootDir, "conversations", native+".db")
	stat, err := os.Stat(dbPath)
	if err != nil || !stat.Mode().IsRegular() {
		return r.data
	}
	walStat, err := os.Stat(dbPath + "-wal")
	if err != nil || !walStat.Mode().IsRegular() {
		walStat = nil
	}
	if sameFileStamp(r.file, stat) && sameFileStamp(r.wal, walStat) {
		return r.data
	}
	db, err := openEngineDB(dbPath)
	if err != nil {
		return r.data
	}
	defer db.Close()

	inv, ok := readAgyContextDB(ctx, db)
	if !ok {
		return r.data
	}
	if inv.At.IsZero() {
		inv.At = stat.ModTime().UTC()
		if walStat != nil && walStat.ModTime().UTC().After(inv.At) {
			inv.At = walStat.ModTime().UTC()
		}
	}
	r.file, r.wal = stat, walStat
	r.data = inv
	return r.data
}

type agyTokenGroup struct {
	name     string
	kind     uint64
	tokens   int64
	children []agyTokenChild
}

type agyTokenChild struct {
	name   string
	tokens int64
}

type agyGenRecord struct {
	model       string
	usageID     string
	usageTokens int64
	used        int64
	window      int64
	groups      []agyTokenGroup
}

func readAgyContextDB(ctx context.Context, db *sql.DB) (ContextInventory, bool) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ContextInventory{}, false
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `SELECT data FROM gen_metadata ORDER BY idx DESC LIMIT 6`)
	if err != nil {
		return ContextInventory{}, false
	}
	var rec agyGenRecord
	for rows.Next() {
		var blob []byte
		if rows.Scan(&blob) != nil {
			continue
		}
		rec = parseAgyGenRecord(blob)
		if rec.model != "" || rec.used > 0 || rec.usageTokens > 0 || rec.window > 0 {
			break
		}
	}
	_ = rows.Close()
	if rows.Err() != nil {
		return ContextInventory{}, false
	}

	// Agy strips older breakdowns. A missing field in the newest generation
	// cannot be filled from another call just because both share a session.
	at, stepTokens := readAgyGenerationStep(ctx, tx, rec.usageID)
	tokens := rec.used
	if tokens <= 0 {
		tokens = rec.usageTokens
	}
	if tokens <= 0 {
		tokens = stepTokens
	}
	if tokens <= 0 && rec.window <= 0 {
		return ContextInventory{}, false
	}
	inv := ContextInventory{
		Sample: ContextSnapshot{Model: rec.model, Tokens: max(0, tokens), Window: max(0, rec.window)},
		At:     at,
	}
	if rec.used > 0 {
		applyAgyBreakdown(&inv, rec.groups)
	}
	if skills := readAgyExecutorSkills(ctx, tx); len(skills) > 0 {
		inv.Skills = skills
	}
	return inv, ctx.Err() == nil
}

func parseAgyGenRecord(blob []byte) agyGenRecord {
	var rec agyGenRecord
	for _, top := range agyProtoFields(blob) {
		if top.num != 1 || top.wire != 2 {
			continue
		}
		for _, field := range agyProtoFields(top.data) {
			switch field.num {
			case 4:
				if field.wire == 2 {
					var u TokenUsage
					for _, part := range agyProtoFields(field.data) {
						switch part.num {
						case 2:
							u.Input = int64(part.val)
						case 3:
							u.Output = int64(part.val)
						case 5:
							u.CacheRead = int64(part.val)
						case 11:
							if part.wire == 2 && len(part.data) > 0 {
								rec.usageID = string(part.data)
							}
						}
					}
					if n := u.ContextTokens(); n > 0 {
						rec.usageTokens = n
					}
				}
			case 9:
				if field.wire == 2 {
					parseAgyContextWindowMeta(field.data, &rec)
				}
			case 19:
				if field.wire == 2 && len(field.data) > 0 {
					rec.model = string(field.data)
				}
			}
		}
	}
	return rec
}

func parseAgyContextWindowMeta(buf []byte, rec *agyGenRecord) {
	for _, field := range agyProtoFields(buf) {
		if field.num != 10 || field.wire != 2 {
			continue
		}
		for _, meta := range agyProtoFields(field.data) {
			switch meta.num {
			case 1:
				if meta.wire == 0 && int64(meta.val) > 0 {
					rec.used = int64(meta.val)
				}
			case 3:
				if meta.wire == 2 {
					rec.groups = parseAgyTokenBreakdown(meta.data)
				}
			case 4:
				if meta.wire == 0 && int64(meta.val) > 0 {
					rec.window = int64(meta.val)
				}
			}
		}
	}
}

func parseAgyTokenBreakdown(buf []byte) []agyTokenGroup {
	var groups []agyTokenGroup
	for _, field := range agyProtoFields(buf) {
		if field.num != 1 || field.wire != 2 {
			continue
		}
		var g agyTokenGroup
		for _, part := range agyProtoFields(field.data) {
			switch part.num {
			case 1:
				if part.wire == 2 {
					g.name = string(part.data)
				}
			case 2:
				if part.wire == 0 {
					g.kind = part.val
				}
			case 4:
				if part.wire == 0 {
					g.tokens = int64(part.val)
				}
			case 5:
				if part.wire == 2 {
					var c agyTokenChild
					for _, cp := range agyProtoFields(part.data) {
						switch cp.num {
						case 1:
							if cp.wire == 2 {
								c.name = string(cp.data)
							}
						case 3:
							if cp.wire == 0 {
								c.tokens = int64(cp.val)
							}
						}
					}
					if c.name != "" || c.tokens > 0 {
						g.children = append(g.children, c)
					}
				}
			}
		}
		if g.tokens > 0 || len(g.children) > 0 {
			groups = append(groups, g)
		}
	}
	return groups
}

func applyAgyBreakdown(inv *ContextInventory, groups []agyTokenGroup) {
	if len(groups) == 0 {
		return
	}
	tools := map[string]bool{}
	mcpNames := map[string]bool{}
	agentNames := map[string]bool{}
	for _, g := range groups {
		tokens := max(0, g.tokens)
		kind := g.kind
		if kind == 0 {
			switch strings.ToLower(strings.TrimSpace(g.name)) {
			case "system prompt":
				kind = 1
			case "tools":
				kind = 2
			case "rules":
				kind = 3
			case "mcp tools":
				kind = 4
			case "skills":
				kind = 5
			case "subagents":
				kind = 6
			case "chat messages":
				kind = 7
			}
		}
		var parts *[]ContextPart
		switch kind {
		case 1:
			parts = &inv.AgyParts.SystemPrompt
			inv.SystemPrompt += tokens
		case 2:
			parts = &inv.AgyParts.Tools
			inv.ToolDefinitions += tokens
			for _, child := range g.children {
				if child.name != "" {
					tools[child.name] = true
				}
			}
		case 3:
			parts = &inv.AgyParts.Rules
			inv.Instructions += tokens
		case 4:
			parts = &inv.AgyParts.MCP
			inv.MCPText += tokens
			for _, child := range g.children {
				if child.name != "" && child.name != "mcp_servers" {
					mcpNames[child.name] = true
				}
			}
		case 5:
			parts = &inv.AgyParts.Skills
			inv.SkillTokens += tokens
			if tokens > 0 {
				inv.SkillMeasured = true
			}
		case 6:
			parts = &inv.AgyParts.Agents
			inv.AgentText += tokens
			for _, child := range g.children {
				if child.name != "" && child.name != "subagents" {
					agentNames[child.name] = true
				}
			}
		case 7:
			var sum int64
			for _, child := range g.children {
				n := max(0, child.tokens)
				if n == 0 {
					continue
				}
				sum += n
				upper := strings.ToUpper(child.name)
				switch {
				case strings.Contains(upper, "USER_INPUT"):
					inv.Text.User += n
				case strings.Contains(upper, "SYSTEM_MESSAGE"):
					inv.Text.Developer += n
				case strings.Contains(upper, "GENERIC") || strings.Contains(upper, "TOOL"):
					inv.Text.Output += n
				default:
					inv.Text.Assistant += n
				}
			}
			if rem := tokens - sum; rem > 0 {
				inv.Text.Assistant += rem
			}
		}
		if parts != nil {
			for _, child := range g.children {
				name := child.name
				if name == "" || child.tokens <= 0 {
					continue
				}
				if kind == 5 && strings.EqualFold(filepath.Base(name), "SKILL.md") {
					name = filepath.Dir(name)
				}
				if kind == 3 || kind == 5 {
					name = filepath.Base(name)
				}
				if isAgyGroupWrapper(kind, name, len(g.children)) {
					continue
				}
				*parts = append(*parts, ContextPart{Name: name, Tokens: child.tokens})
			}
		}
	}
	if len(tools) > 0 {
		inv.SystemTools = slices.Sorted(maps.Keys(tools))
	}
	if len(mcpNames) > 0 {
		inv.MCP = slices.Sorted(maps.Keys(mcpNames))
	}
	if len(agentNames) > 0 {
		inv.Agents = slices.Sorted(maps.Keys(agentNames))
	}
}

func isAgyGroupWrapper(kind uint64, name string, childCount int) bool {
	switch kind {
	case 3:
		return childCount == 1 && name == "user_rules"
	case 4:
		return name == "mcp_servers"
	case 5:
		return name == "skills"
	case 6:
		return name == "subagents"
	default:
		return false
	}
}

func readAgyGenerationStep(ctx context.Context, tx *sql.Tx, usageID string) (time.Time, int64) {
	rows, err := tx.QueryContext(ctx, `SELECT metadata FROM steps WHERE step_type = 15 ORDER BY idx DESC LIMIT 8`)
	if err != nil {
		return time.Time{}, 0
	}
	defer rows.Close()
	for rows.Next() {
		var meta []byte
		if rows.Scan(&meta) != nil {
			continue
		}
		at, usage, id := agyStepUsage(meta)
		if usageID != "" && id != usageID {
			continue
		}
		if usage != nil {
			return at, usage.ContextTokens()
		}
		return at, 0
	}
	return time.Time{}, 0
}

func readAgyExecutorSkills(ctx context.Context, tx *sql.Tx) []string {
	var blob []byte
	if err := tx.QueryRowContext(ctx, `SELECT data FROM executor_metadata ORDER BY idx DESC LIMIT 1`).Scan(&blob); err != nil || len(blob) == 0 {
		return nil
	}
	names := map[string]bool{}
	for _, top := range agyProtoFields(blob) {
		if top.num != 18 || top.wire != 2 {
			continue
		}
		for _, entry := range agyProtoFields(top.data) {
			if entry.num != 1 || entry.wire != 2 {
				continue
			}
			for _, part := range agyProtoFields(entry.data) {
				if part.num != 3 || part.wire != 2 || len(part.data) == 0 {
					continue
				}
				raw := strings.TrimSpace(string(part.data))
				if raw == "" {
					continue
				}
				name := raw
				if strings.EqualFold(filepath.Base(name), "SKILL.md") {
					name = filepath.Dir(name)
				}
				base := filepath.Base(name)
				if base != "" && base != "." && base != "/" {
					names[base] = true
				}
			}
		}
	}
	if len(names) == 0 {
		return nil
	}
	return slices.Sorted(maps.Keys(names))
}
