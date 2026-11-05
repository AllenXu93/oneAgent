//go:build darwin || linux

package cli

import (
	"fmt"
	"io"
	"strings"
)

// runeWidth is how many terminal cells a rune takes. tabwriter counts every rune as
// one, which misaligns columns holding Chinese titles, so tables are padded here.
func runeWidth(r rune) int {
	switch {
	case r < 0x20:
		return 0
	case r < 0x1100:
		return 1
	case r <= 0x115F, // Hangul Jamo
		r >= 0x2E80 && r <= 0xA4CF, // CJK, Hiragana, Katakana, Yi
		r >= 0xAC00 && r <= 0xD7A3, // Hangul syllables
		r >= 0xF900 && r <= 0xFAFF,
		r >= 0xFE30 && r <= 0xFE4F,
		r >= 0xFF00 && r <= 0xFF60,
		r >= 0xFFE0 && r <= 0xFFE6,
		r >= 0x1F300 && r <= 0x1FAFF, // emoji
		r >= 0x20000 && r <= 0x3FFFD:
		return 2
	}
	return 1
}

func displayWidth(text string) int {
	width := 0
	for _, r := range text {
		width += runeWidth(r)
	}
	return width
}

// printTable writes cells padded to the widest one in each column.
func printTable(stdout io.Writer, header []string, rows [][]string) {
	widths := make([]int, len(header))
	for i, cell := range header {
		widths[i] = displayWidth(cell)
	}
	for _, row := range rows {
		for i, cell := range row {
			if i < len(widths) && displayWidth(cell) > widths[i] {
				widths[i] = displayWidth(cell)
			}
		}
	}
	write := func(cells []string) {
		var line strings.Builder
		for i, cell := range cells {
			line.WriteString(cell)
			if i < len(cells)-1 {
				line.WriteString(strings.Repeat(" ", widths[i]-displayWidth(cell)+2))
			}
		}
		fmt.Fprintln(stdout, strings.TrimRight(line.String(), " "))
	}
	write(header)
	for _, row := range rows {
		write(row)
	}
}

// shortenWidth cuts text at max terminal cells, ending with an ellipsis.
func shortenWidth(text string, max int) string {
	if displayWidth(text) <= max {
		return text
	}
	var cut strings.Builder
	width := 0
	for _, r := range text {
		w := runeWidth(r)
		if width+w > max-1 {
			break
		}
		cut.WriteRune(r)
		width += w
	}
	return cut.String() + "…"
}

// shortenMiddleWidth keeps the start and the end of text, for paths where both the root
// and the last directory say something.
func shortenMiddleWidth(text string, max int) string {
	if displayWidth(text) <= max {
		return text
	}
	runes := []rune(text)
	headBudget := (max - 1) / 2
	tailBudget := max - 1 - headBudget
	headWidth, head := 0, 0
	for head < len(runes) {
		w := runeWidth(runes[head])
		if headWidth+w > headBudget {
			break
		}
		headWidth += w
		head++
	}
	tailWidth, tail := 0, len(runes)
	for tail > head {
		w := runeWidth(runes[tail-1])
		if tailWidth+w > tailBudget {
			break
		}
		tailWidth += w
		tail--
	}
	return string(runes[:head]) + "…" + string(runes[tail:])
}
