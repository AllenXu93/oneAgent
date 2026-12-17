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
		r.file, r.wal = stat, walStat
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
	usageTokens int64
	used        int64
	window      int64
	groups      []agyTokenGroup
}

func readAgyContextDB(ctx context.Context, db *sql.DB) (ContextInventory, bool) {
	rows, err := db.QueryContext(ctx, `SELECT data FROM gen_metadata ORDER BY idx DESC LIMIT 6`)
	if err != nil {
		return ContextInventory{}, false
	}
	defer rows.Close()

	var model string
	var used, usageTokens, window int64
	var groups []agyTokenGroup
	for rows.Next() {
		var blob []byte
		if rows.Scan(&blob) != nil || len(blob) == 0 {
			continue
		}
		rec := parseAgyGenRecord(blob)
		if model == "" && rec.model != "" {
			model = rec.model
		}
		if used == 0 && rec.used > 0 {
			used = rec.used
		}
		if usageTokens == 0 && rec.usageTokens > 0 {
			usageTokens = rec.usageTokens
		}
		if window == 0 && rec.window > 0 {
			window = rec.window
		}
		if len(groups) == 0 && len(rec.groups) > 0 {
			groups = rec.groups
		}
		if model != "" && (used > 0 || usageTokens > 0) && window > 0 && len(groups) > 0 {
			break
		}
	}

	at, stepTokens := readAgyLatestStep(ctx, db)
	tokens := used
	if tokens <= 0 {
		tokens = usageTokens
	}
	if tokens <= 0 {
		tokens = stepTokens
	}
	if tokens <= 0 && window <= 0 {
		return ContextInventory{}, false
	}

	inv := ContextInventory{
		Sample: ContextSnapshot{
			Model:  model,
			Tokens: max(0, tokens),
			Window: max(0, window),
		},
		At: at,
	}
	applyAgyBreakdown(&inv, groups)
	if skills := readAgyExecutorSkills(ctx, db); len(skills) > 0 {
		inv.Skills = skills
	}
	return inv, true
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
		switch kind {
		case 1:
			inv.SystemPrompt += tokens
		case 2:
			inv.ToolDefinitions += tokens
			for _, child := range g.children {
				if child.name != "" {
					tools[child.name] = true
				}
			}
		case 3:
			inv.Instructions += tokens
		case 4:
			inv.MCPText += tokens
			for _, child := range g.children {
				if child.name != "" && child.name != "mcp_servers" {
					mcpNames[child.name] = true
				}
			}
		case 5:
			inv.SkillTokens += tokens
			if tokens > 0 {
				inv.SkillMeasured = true
			}
		case 6:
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

func readAgyLatestStep(ctx context.Context, db *sql.DB) (time.Time, int64) {
	var meta []byte
	if err := db.QueryRowContext(ctx, `SELECT metadata FROM steps WHERE step_type = 15 ORDER BY idx DESC LIMIT 1`).Scan(&meta); err != nil {
		return time.Time{}, 0
	}
	at, usage, _ := agyStepUsage(meta)
	var tokens int64
	if usage != nil {
		tokens = usage.ContextTokens()
	}
	return at, tokens
}

func readAgyExecutorSkills(ctx context.Context, db *sql.DB) []string {
	var blob []byte
	if err := db.QueryRowContext(ctx, `SELECT data FROM executor_metadata ORDER BY idx DESC LIMIT 1`).Scan(&blob); err != nil || len(blob) == 0 {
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
