package view

import (
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"
)

// workspaceDirs returns all absolute directories belonging to the matched
// workspace, or nil when the session is not in a multi-directory workspace.
func (a *App) workspaceDirs(wsName, cwd string) []string {
	cwd = localWorkingDir(strings.TrimSpace(cwd))
	var best string
	var dirs []string
	for _, w := range a.workspaces {
		if wsName != "" && w.Name == wsName {
			return w.Directories()
		}
		for _, d := range w.Directories() {
			d = localWorkingDir(d)
			if filepath.IsAbs(d) && len(d) > len(best) && sameOrUnderDir(cwd, d) {
				best, dirs = d, w.Directories()
			}
		}
	}
	return dirs
}

// sessionFileRoots returns the deduplicated local search roots for a session:
// its own CWD first, followed by any sibling directories in the same workspace.
// Remote sessions return nil so local disk is never probed.
func (a *App) sessionFileRoots(s model.Session) []string {
	if s.Remote {
		return nil
	}
	cwd := localWorkingDir(strings.TrimSpace(s.CWD))
	return normalizedFileRoots(cwd, a.workspaceDirs(s.Workspace, cwd))
}

func normalizedFileRoots(cwd string, dirs []string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(path string) {
		path = localWorkingDir(strings.TrimSpace(path))
		if !filepath.IsAbs(path) {
			return
		}
		clean := filepath.Clean(path)
		if !seen[clean] {
			seen[clean] = true
			out = append(out, clean)
		}
	}
	add(cwd)
	for _, d := range dirs {
		add(d)
	}
	return out
}

func (a *App) sessionForMarkdownOptions(options *markdown.Options) (model.Session, bool) {
	if options == nil {
		return model.Session{}, false
	}
	if options == &a.md && a.detail != nil {
		return a.detail.Session, true
	}
	for _, h := range a.reviews.histories {
		if h != nil && options == &h.md && h.detail != nil {
			return h.detail.Session, true
		}
	}
	return model.Session{}, false
}

func isKnownExtensionlessFile(name string) bool {
	switch name {
	case "Makefile", "GNUmakefile", "Dockerfile", "Containerfile", "LICENSE", "README", "Procfile", "Jenkinsfile", "Vagrantfile":
		return true
	}
	return false
}

func hasRecognizedFileExt(path string) bool {
	base := filepath.Base(path)
	if isKnownExtensionlessFile(base) {
		return true
	}
	ext := filepath.Ext(base)
	return ext != "" && fileExtension.MatchString(ext)
}

func inlineFileCandidate(text string) bool {
	text = strings.TrimSpace(text)
	if text == "" || strings.ContainsAny(text, "\n\r\t") {
		return false
	}
	// Backticks delimit a single path, including app names with spaces.
	if strings.EqualFold(filepath.Ext(text), ".app") && !strings.Contains(text, "://") {
		return true
	}
	if strings.ContainsAny(text, " =(){};*?") {
		return false
	}
	if strings.Contains(text, "://") && !strings.HasPrefix(text, "file://") && !strings.HasPrefix(text, "sandbox:") {
		return false
	}
	bare, _ := splitFileLine(text)
	if bare == "" || bare == "/" || bare == "." || bare == ".." {
		return false
	}
	return hasRecognizedFileExt(bare) || strings.Contains(bare, "/")
}

func localFileURL(absPath string, line int) string {
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(absPath)}
	if line > 0 {
		u.Fragment = "L" + strconv.Itoa(line)
	}
	return u.String()
}

// Local paths in prose and code are literal. Markdown destinations are
// URL-decoded by the caller before searching the same workspace roots.
type fileLookup func(string) (exists, isDir bool)

func (lookup fileLookup) resolve(raw string, roots []string, allowDir bool) (string, int, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.HasPrefix(raw, "#") {
		return "", 0, false
	}
	path, line := splitFileLine(raw)
	if strings.Contains(raw, "://") || strings.HasPrefix(raw, "sandbox:") {
		var ok bool
		path, line, ok = fileTargetAtLine(raw, firstRoot(roots))
		if !ok {
			return "", 0, false
		}
	}
	path = localWorkingDir(path)
	if path == "" || strings.HasPrefix(path, "~/") {
		return "", 0, false
	}
	for _, candidate := range fileCandidates(path, roots) {
		if exists, dir := lookup(candidate); exists && (!dir || allowDir) {
			return candidate, line, true
		}
	}
	return "", 0, false
}

// Text like 打开/tmp/a.go may also be a genuine relative path with a
// Chinese directory name. Prefer the full path when both exist.
func (lookup fileLookup) plain(raw string, roots []string, allowDir bool) (path string, line, skip int, ok bool) {
	path, line, ok = lookup.resolve(raw, roots, allowDir)
	if ok || raw == "" || raw[0] < utf8.RuneSelf {
		return
	}
	for i, r := range raw {
		if r >= utf8.RuneSelf {
			continue
		}
		if r == '.' || r == '/' {
			path, line, ok = lookup.resolve(raw[i:], roots, allowDir)
			skip = i
		}
		break
	}
	return
}

func fileCandidates(path string, roots []string) []string {
	if filepath.IsAbs(path) {
		return []string{filepath.Clean(path)}
	}
	if len(roots) == 0 {
		return nil
	}
	path = filepath.Clean(path)
	candidates := []string{filepath.Join(roots[0], path)}
	if len(roots) > 1 {
		for _, root := range roots {
			if rel, ok := strings.CutPrefix(path, filepath.Base(root)+"/"); ok {
				candidates = append(candidates, filepath.Join(root, rel))
			}
		}
	}
	for _, root := range roots[1:] {
		candidates = append(candidates, filepath.Join(root, path))
	}
	return candidates
}

func workspaceFileTarget(dest, primary string, roots []string) string {
	if len(roots) < 2 {
		return primary
	}
	raw, _ := splitFileLine(dest)
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "" || filepath.IsAbs(u.Path) || strings.HasPrefix(u.Path, "~/") {
		return primary
	}
	path, _ := splitFileLine(u.Path)
	for _, cand := range fileCandidates(path, roots) {
		if exists, _ := statLocalFile(cand); exists {
			return cand
		}
	}
	return primary
}

func firstRoot(roots []string) string {
	if len(roots) > 0 {
		return roots[0]
	}
	return ""
}

func isASCIIPathStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') ||
		b == '/' || b == '.' || b == '_' || b == '~'
}

func isASCIIPathChar(b byte) bool {
	return isASCIIPathStart(b) || b == '-' || b == '+' || b == '@'
}

func isDisallowedPrevByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') ||
		b == '_' || b == '.' || b == '/' || b == '@' || b == '~' || b == '-'
}

func isUnicodePathChar(r rune) bool {
	if r < utf8.RuneSelf {
		return isASCIIPathChar(byte(r))
	}
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

type byteSpan struct{ start, end int }

// findPlainFileSpans scans a plain Markdown text node for path-like tokens
// (relative paths with '/', absolute paths, ~/ paths, or bare filenames with a
// lowercase extension), skipping URLs and stripping trailing punctuation.
func findPlainFileSpans(s string) []byteSpan {
	var out []byteSpan
	i := 0
	for i < len(s) {
		b := s[i]
		if !isASCIIPathStart(b) {
			r, size := utf8.DecodeRuneInString(s[i:])
			if r < utf8.RuneSelf || !isUnicodePathChar(r) {
				i += size
				continue
			}
			// Keep unseparated Chinese prose before an ASCII path outside the link.
			j := i + size
			for j < len(s) && s[j] >= utf8.RuneSelf {
				r, size = utf8.DecodeRuneInString(s[j:])
				if !isUnicodePathChar(r) {
					break
				}
				j += size
			}
			if j == len(s) || s[j] >= utf8.RuneSelf || (isASCIIPathStart(s[j]) && s[j] != '.' && s[j] != '/') {
				i = j
				continue
			}
		}
		if i > 0 && isDisallowedPrevByte(s[i-1]) {
			i++
			continue
		}
		end := i
		for end < len(s) {
			if s[end] < utf8.RuneSelf {
				if !isASCIIPathChar(s[end]) {
					break
				}
				end++
				continue
			}
			r, size := utf8.DecodeRuneInString(s[end:])
			if !isUnicodePathChar(r) || (end > i && s[end-1] != '/' && s[end-1] < utf8.RuneSelf && hasRecognizedFileExt(s[i:end])) {
				break
			}
			end += size
		}
		// Skip entire URLs (http://..., https://..., mailto:...) so nothing
		// inside a URL path is ever misidentified as a local file.
		if strings.HasPrefix(s[end:], "://") {
			end += 3
			for end < len(s) {
				r, size := utf8.DecodeRuneInString(s[end:])
				if unicode.IsSpace(r) || strings.ContainsRune("()（）[]「」『』<>\"'，。、；！？", r) {
					break
				}
				end += size
			}
			i = end
			continue
		}
		trimEnd := end
		for trimEnd > i {
			last := s[trimEnd-1]
			if last == '.' || last == '-' || last == '/' {
				trimEnd--
				continue
			}
			break
		}
		if trimEnd <= i {
			i = max(end, i+1)
			continue
		}
		candEnd := trimEnd
		if sufLen := matchFileLineSuffix(s[trimEnd:]); sufLen > 0 {
			candEnd = trimEnd + sufLen
		}
		bare := s[i:trimEnd]
		if bare != "" && (strings.Contains(bare, "/") || hasRecognizedFileExt(bare)) {
			// Avoid matching numeric ratios like 1/2 unless they have a file extension.
			if hasRecognizedFileExt(bare) || hasPathLetter(bare) {
				out = append(out, byteSpan{start: i, end: candEnd})
			}
		}
		i = max(candEnd, end)
	}
	return out
}

// matchFileLineSuffix matches a leading :line, :line:col, #Lline, or #LlineCcol
// suffix at the start of s and returns its byte length.
func matchFileLineSuffix(s string) int {
	if len(s) < 2 {
		return 0
	}
	if s[0] == ':' {
		j := scanDigits(s, 1)
		if j == 1 {
			return 0
		}
		if j < len(s) && s[j] == ':' {
			k := scanDigits(s, j+1)
			if k > j+1 {
				return k
			}
		}
		return j
	}
	if strings.HasPrefix(s, "#L") {
		j := scanDigits(s, 2)
		if j == 2 {
			return 0
		}
		if j < len(s) && s[j] == 'C' {
			k := scanDigits(s, j+1)
			if k > j+1 {
				return k
			}
		}
		return j
	}
	return 0
}

func scanDigits(s string, start int) int {
	j := start
	for j < len(s) && s[j] >= '0' && s[j] <= '9' {
		j++
	}
	return j
}

func hasPathLetter(p string) bool {
	for _, r := range p {
		if unicode.IsLetter(r) {
			return true
		}
	}
	return false
}

type textLinkSpan struct {
	start, end int
	dest       string
}

// buildPaperDisplay rewrites text with paper highlights (<mark>...) and
// verified local file links ([raw](<file:///...>)), returning both the display
// Markdown and an exact byte offset map back to text.
func (lookup fileLookup) buildPaperDisplay(text string, doc *parser.Document, roots []string, decorates bool, userHighlights []source.PaperRange) (string, []int) {
	var marks []source.PaperRange
	if decorates {
		marks = append(marks, userHighlights...)
	}
	var links []textLinkSpan
	for i := 1; i < doc.Len(); i++ {
		in := doc.Inlines(i)
		for k := 0; k < len(in); {
			n := in[k]
			switch n.Kind {
			case parser.Link:
				if decorates && !n.Auto && n.Start < n.End {
					if _, ok := fileTarget(n.Dest, "/"); ok {
						marks = append(marks, source.PaperRange{Start: n.Start, End: n.End})
					}
				}
				if n.Next > k {
					k = n.Next
				} else {
					k++
				}
			case parser.Image:
				if n.Next > k {
					k = n.Next
				} else {
					k++
				}
			case parser.Text:
				if n.Start >= 0 && n.End <= len(text) && text[n.Start:n.End] == n.Text {
					var sessions []textLinkSpan
					if strings.Contains(n.Text, "://") {
						for _, match := range sessionURL.FindAllStringIndex(n.Text, -1) {
							raw := strings.TrimRight(n.Text[match[0]:match[1]], ".")
							start := n.Start + match[0]
							if _, ok := parseSessionLink(raw); ok && !splitsRange(start, start+len(raw), userHighlights) {
								sessions = append(sessions, textLinkSpan{start: start, end: start + len(raw), dest: raw})
							}
						}
						links = append(links, sessions...)
					}
					if len(roots) == 0 {
						k++
						continue
					}
					for _, sp := range findPlainFileSpans(n.Text) {
						if slices.ContainsFunc(sessions, func(l textLinkSpan) bool { return l.start < n.Start+sp.end && n.Start+sp.start < l.end }) {
							continue
						}
						raw := n.Text[sp.start:sp.end]
						bare, _ := splitFileLine(raw)
						allowDir := strings.Contains(bare, "/") && !strings.HasPrefix(bare, ".") || strings.EqualFold(filepath.Ext(bare), ".app")
						if absPath, line, skip, ok := lookup.plain(raw, roots, allowDir); ok {
							absStart, absEnd := n.Start+sp.start+skip, n.Start+sp.end
							if !splitsRange(absStart, absEnd, userHighlights) {
								links = append(links, textLinkSpan{
									start: absStart,
									end:   absEnd,
									dest:  localFileURL(absPath, line),
								})
								if decorates {
									marks = append(marks, source.PaperRange{Start: absStart, End: absEnd})
								}
							}
						}
					}
				}
				k++
			default:
				k++
			}
		}
	}
	if len(marks) == 0 && len(links) == 0 {
		return text, nil
	}
	return applyDisplayEdits(text, marks, links)
}

func splitsRange(start, end int, ranges []source.PaperRange) bool {
	for _, r := range ranges {
		if r.Start < end && r.End > start {
			// Contained wholly inside r is fine; partial boundary overlap would
			// break Markdown link delimiters across <mark> tags.
			if !(r.Start <= start && r.End >= end) {
				return true
			}
		}
	}
	return false
}

// applyDisplayEdits merges mark spans and link spans into one left-to-right
// pass over text and builds an exact display-byte -> original-byte map.
func applyDisplayEdits(text string, marks []source.PaperRange, links []textLinkSpan) (string, []int) {
	mergedMarks := mergePaperRanges(marks)
	slices.SortFunc(links, func(x, y textLinkSpan) int { return x.start - y.start })

	var out strings.Builder
	byteMap := make([]int, 0, len(text)+64)
	writeLiteral := func(from, to int) {
		for p := from; p < to; p++ {
			out.WriteByte(text[p])
			byteMap = append(byteMap, p)
		}
	}
	writeSynthetic := func(s string, origPos int) {
		for k := 0; k < len(s); k++ {
			out.WriteByte(s[k])
			byteMap = append(byteMap, origPos)
		}
	}
	writeLinkLabel := func(from, to int) {
		for p := from; p < to; p++ {
			if text[p] == '[' || text[p] == ']' {
				out.WriteByte('\\')
				byteMap = append(byteMap, p)
			}
			out.WriteByte(text[p])
			byteMap = append(byteMap, p)
		}
	}

	mi, li := 0, 0
	pos := 0
	inMark := false
	markEnd := 0

	nextMarkStart := func() int {
		if mi < len(mergedMarks) {
			return mergedMarks[mi].Start
		}
		return len(text) + 1
	}
	nextLinkStart := func() int {
		if li < len(links) {
			return links[li].start
		}
		return len(text) + 1
	}

	for pos < len(text) || inMark {
		if inMark && pos == markEnd {
			writeSynthetic("</mark>", pos)
			inMark = false
			continue
		}
		if !inMark && pos == nextMarkStart() {
			writeSynthetic("<mark>", pos)
			inMark = true
			markEnd = mergedMarks[mi].End
			mi++
			continue
		}
		if pos == nextLinkStart() {
			lnk := links[li]
			li++
			if lnk.start < pos {
				continue
			}
			writeSynthetic("[", lnk.start)
			writeLinkLabel(lnk.start, lnk.end)
			writeSynthetic("](<"+lnk.dest+">)", lnk.end)
			pos = lnk.end
			continue
		}
		stop := len(text)
		if inMark && markEnd < stop {
			stop = markEnd
		}
		if !inMark && nextMarkStart() < stop {
			stop = nextMarkStart()
		}
		if nextLinkStart() < stop {
			stop = nextLinkStart()
		}
		writeLiteral(pos, stop)
		pos = stop
	}
	byteMap = append(byteMap, len(text))
	return out.String(), byteMap
}

func mergePaperRanges(ranges []source.PaperRange) []source.PaperRange {
	if len(ranges) == 0 {
		return nil
	}
	sorted := slices.Clone(ranges)
	slices.SortFunc(sorted, func(x, y source.PaperRange) int {
		if x.Start != y.Start {
			return x.Start - y.Start
		}
		return x.End - y.End
	})
	var out []source.PaperRange
	for _, r := range sorted {
		if r.Start >= r.End {
			continue
		}
		if len(out) == 0 || r.Start > out[len(out)-1].End {
			out = append(out, r)
		} else if r.End > out[len(out)-1].End {
			out[len(out)-1].End = r.End
		}
	}
	return out
}
