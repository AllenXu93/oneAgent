package view

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"
)

// The desktop draws TeX math locally with a small, bounded subset typesetter.
// It never runs TeX or fetches anything: a formula that is not understood is
// left as readable source by the Markdown view (or by the block fallback).

// applyMathOptions enables single-dollar math and hooks the local typesetter
// into a Markdown options value. It keeps the options' other settings intact.
func applyMathOptions(o *markdown.Options) {
	if o == nil {
		return
	}
	o.Extensions = parser.Default | parser.ExtDollarMath
	o.InlineMath = func(tex string, size float32) (markdown.InlineObject, bool) {
		box, ok := mathLayoutCached(tex, size, markdownOptionFont(o), false)
		if !ok || box.w <= 0 || box.h+box.d <= 0 {
			return markdown.InlineObject{}, false
		}
		return markdown.InlineObject{
			Width:  box.w,
			Height: box.h,
			Depth:  box.d,
			Draw: func(p *ui.Painter, r ui.Rect) {
				drawMathBox(p, box, r.X, r.Y+box.h, p.Theme().Text)
			},
		}, true
	}
	o.Math = func(c *ui.Context, tex string) {
		renderMathBlock(c, o, tex)
	}
}

func markdownOptionFont(o *markdown.Options) string {
	if o != nil && o.Theme != nil {
		return o.Theme.Font
	}
	return ""
}

func markdownOptionSize(o *markdown.Options, c *ui.Context) float32 {
	if o != nil && o.Theme != nil && o.Theme.FontSize > 0 {
		return o.Theme.FontSize
	}
	if c != nil {
		if t := c.Theme(); t != nil && t.FontSize > 0 {
			return t.FontSize
		}
	}
	return 14
}

type mathBlockViewState struct {
	asked bool
}

// renderMathBlock builds a display formula. Formulas are centered when they
// fit and stay in a horizontal scroller when they do not. The viewport width
// is known after the first layout pass, so that pass asks for one settle
// frame when it had to fall back to the formula's own width.
func renderMathBlock(c *ui.Context, o *markdown.Options, tex string) {
	tex = strings.TrimSpace(tex)
	if tex == "" {
		return
	}
	size := markdownOptionSize(o, c)
	family := markdownOptionFont(o)
	if family == "" {
		family = c.Theme().Font
	}
	box, ok := mathLayoutCached(tex, size, family, true)
	if !ok || box.w <= 0 {
		renderMathFallbackBlock(c, tex, size)
		return
	}

	padY := max(float32(4), size*0.48)
	padX := max(float32(6), size*0.5)
	h := box.h + box.d + 2*padY
	formulaW := box.w + 2*padX

	scroll := ui.ScrollHorizontal(c).AlignSelf(ui.Stretch).FillWidth()
	state := ui.Local(scroll, "math-block-frame", func() mathBlockViewState { return mathBlockViewState{} })
	viewportW := scroll.LayoutBounds().W
	if viewportW <= 0 && !state.asked {
		state.asked = true
		c.Invalidate()
	}
	innerW := formulaW
	if viewportW > innerW {
		innerW = viewportW
	}
	scroll.Children(func() {
		ui.Box(c).Width(innerW).Height(h).Shrink(0).Draw(func(p *ui.Painter, r ui.Rect) {
			x := (r.W - box.w) / 2
			if x < padX {
				x = padX
			}
			drawMathBox(p, box, r.X+x, r.Y+padY+box.h, p.Theme().Text)
		})
	})
}

func renderMathFallbackBlock(c *ui.Context, tex string, size float32) {
	t := c.Theme()
	padY := max(float32(4), size*0.42)
	padX := max(float32(6), size*0.5)
	ui.ScrollHorizontal(c).AlignSelf(ui.Stretch).FillWidth().Padding(padY, padX).Children(func() {
		ui.Text(c, tex).Font("monospace").FontSize(max(float32(11), size*0.9)).
			TextColor(t.TextMuted).NoWrap()
	})
}

// mathStyle selects TeX's four size/position styles.
type mathStyle uint8

const (
	mathStyleDisplay mathStyle = iota
	mathStyleText
	mathStyleScript
	mathStyleScriptScript
)

func (s mathStyle) size(base float32) float32 {
	switch s {
	case mathStyleDisplay, mathStyleText:
		return base
	case mathStyleScript:
		return base * 0.7
	default:
		return base * 0.5
	}
}

func (s mathStyle) script() mathStyle {
	if s == mathStyleDisplay || s == mathStyleText {
		return mathStyleScript
	}
	return mathStyleScriptScript
}

func (s mathStyle) frac() mathStyle {
	switch s {
	case mathStyleDisplay:
		return mathStyleText
	case mathStyleText:
		return mathStyleScript
	default:
		return mathStyleScriptScript
	}
}

type mathClass uint8

const (
	classOrd mathClass = iota
	classOp
	classBin
	classRel
	classOpen
	classClose
	classPunct
	classInner
)

type mathNodeKind uint8

const (
	mnRow mathNodeKind = iota
	mnSym
	mnSpace
	mnFrac
	mnScript
	mnSqrt
	mnDelim
	mnHat
	mnUnderbrace
	mnSizedDelim
)

type mathFont uint8

const (
	mfMath mathFont = iota
	mfRoman
	mfBold
	mfItalic
	mfBoldItalic
	mfText
	mfBlackboard
)

type mathNode struct {
	kind  mathNodeKind
	class mathClass
	font  mathFont
	text  string
	// space width in em for mnSpace.
	width float32

	children []*mathNode // mnRow, and arguments stay rows when braced
	num, den *mathNode   // mnFrac
	base     *mathNode   // mnScript
	sup, sub *mathNode   // mnScript
	body     *mathNode   // mnDelim, mnSqrt
	index    *mathNode   // mnSqrt

	left, right string  // mnDelim canonical delimiter tokens ("." means none)
	delimScale  float32 // mnSizedDelim fixed delimiter scale

	bigOp         bool
	defaultLimits bool
	limitMode     int8 // 0 default, 1 \limits, 2 \nolimits
}

const (
	maxMathSourceBytes = 8192
	maxMathParseDepth  = 64
	maxMathNodes       = 4096
	maxMathLayoutDepth = 64
	maxMathLayoutOps   = 50000
	maxMathLayoutPts   = 200000
)

type texParser struct {
	r     []rune
	pos   int
	depth int
	nodes int
}

func (p *texParser) enterScope() error {
	p.nodes++
	if p.nodes > maxMathNodes {
		return fmt.Errorf("formula has too many nodes")
	}
	p.depth++
	if p.depth > maxMathParseDepth {
		return fmt.Errorf("formula nested too deeply")
	}
	return nil
}

func (p *texParser) leaveScope() { p.depth-- }

func (p *texParser) touchNode() error {
	p.nodes++
	if p.nodes > maxMathNodes {
		return fmt.Errorf("formula has too many nodes")
	}
	return nil
}

func mathParse(tex string) (*mathNode, error) {
	trimmed := strings.TrimSpace(tex)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("empty formula")
	}
	if len(trimmed) > maxMathSourceBytes {
		return nil, fmt.Errorf("formula source too long")
	}
	p := &texParser{r: []rune(trimmed)}
	root, err := p.parseList(0, false)
	if err != nil {
		return nil, err
	}
	p.skipSpaces()
	if p.pos != len(p.r) {
		return nil, fmt.Errorf("unexpected %q", string(p.r[p.pos]))
	}
	return root, nil
}

func (p *texParser) eof() bool { return p.pos >= len(p.r) }

func (p *texParser) peek() rune {
	if p.eof() {
		return 0
	}
	return p.r[p.pos]
}

func (p *texParser) next() rune {
	if p.eof() {
		return 0
	}
	ch := p.r[p.pos]
	p.pos++
	return ch
}

func (p *texParser) skipSpaces() {
	for !p.eof() && unicode.IsSpace(p.r[p.pos]) {
		p.pos++
	}
}

func mathASCIILetter(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
}

func (p *texParser) peekCommand() (name string, word bool, end int, ok bool) {
	if p.eof() || p.r[p.pos] != '\\' {
		return "", false, p.pos, false
	}
	i := p.pos + 1
	if i >= len(p.r) {
		return "", false, p.pos, false
	}
	if mathASCIILetter(p.r[i]) {
		j := i + 1
		for j < len(p.r) && mathASCIILetter(p.r[j]) {
			j++
		}
		return string(p.r[i:j]), true, j, true
	}
	if unicode.IsSpace(p.r[i]) {
		return " ", false, i + 1, true
	}
	return string(p.r[i]), false, i + 1, true
}

func (p *texParser) takeCommand() (name string, word bool, err error) {
	name, word, end, ok := p.peekCommand()
	if !ok {
		return "", false, fmt.Errorf("expected a command")
	}
	p.pos = end
	return name, word, nil
}

// parseList parses atoms until EOF, stopRune (not consumed), or, when
// stopRight is set, a \right command (not consumed).
func (p *texParser) parseList(stopRune rune, stopRight bool) (*mathNode, error) {
	if err := p.enterScope(); err != nil {
		return nil, err
	}
	defer p.leaveScope()
	row := &mathNode{kind: mnRow, class: classOrd}
	for {
		p.skipSpaces()
		if p.eof() {
			break
		}
		if stopRune != 0 && p.peek() == stopRune {
			break
		}
		if p.peek() == '}' {
			return nil, fmt.Errorf("unmatched }")
		}
		if p.peek() == '\\' {
			name, word, _, ok := p.peekCommand()
			if ok && word && name == "right" {
				if stopRight {
					break
				}
				return nil, fmt.Errorf("unexpected \\right")
			}
			if ok && word && name == "end" {
				return nil, fmt.Errorf("environments are not supported")
			}
		}
		if p.peek() == '&' {
			return nil, fmt.Errorf("alignment is not supported")
		}
		var atom *mathNode
		var err error
		if p.peek() == '^' || p.peek() == '_' {
			atom = &mathNode{kind: mnSym, class: classOrd}
		} else {
			atom, err = p.parseAtom()
			if err != nil {
				return nil, err
			}
		}
		atom, err = p.parseScripts(atom)
		if err != nil {
			return nil, err
		}
		row.children = append(row.children, atom)
	}
	return row, nil
}

func (p *texParser) parseScripts(atom *mathNode) (*mathNode, error) {
	var sup, sub *mathNode
	hasSup, hasSub := false, false
	for {
		save := p.pos
		p.skipSpaces()
		if p.eof() {
			p.pos = save
			break
		}
		switch p.peek() {
		case '^':
			p.next()
			if hasSup {
				return nil, fmt.Errorf("double superscript")
			}
			arg, err := p.parseArg()
			if err != nil {
				return nil, err
			}
			sup, hasSup = arg, true
			continue
		case '_':
			p.next()
			if hasSub {
				return nil, fmt.Errorf("double subscript")
			}
			arg, err := p.parseArg()
			if err != nil {
				return nil, err
			}
			sub, hasSub = arg, true
			continue
		case '\\':
			name, word, _, ok := p.peekCommand()
			if ok && word && (name == "limits" || name == "nolimits") {
				p.takeCommand()
				if name == "limits" {
					atom.limitMode = 1
				} else {
					atom.limitMode = 2
				}
				continue
			}
		}
		p.pos = save
		break
	}
	if atom.kind == mnUnderbrace && hasSub {
		// The subscript of \underbrace is its explanatory label beneath the
		// brace, laid out as part of the brace rather than as a side script.
		atom.sub = sub
		hasSub = false
	}
	if !hasSup && !hasSub {
		return atom, nil
	}
	if err := p.touchNode(); err != nil {
		return nil, err
	}
	return &mathNode{kind: mnScript, class: atom.class, base: atom, sup: sup, sub: sub}, nil
}

func (p *texParser) parseAtom() (*mathNode, error) {
	if err := p.touchNode(); err != nil {
		return nil, err
	}
	if p.eof() {
		return nil, fmt.Errorf("unexpected end of formula")
	}
	ch := p.peek()
	if ch == '{' {
		p.next()
		inner, err := p.parseList('}', false)
		if err != nil {
			return nil, err
		}
		if p.eof() || p.peek() != '}' {
			return nil, fmt.Errorf("missing }")
		}
		p.next()
		inner.class = classOrd
		return inner, nil
	}
	if ch == '\\' {
		return p.parseCommand()
	}
	if ch == '}' || ch == ']' || ch == ')' {
		// Delimiters as ordinary symbols in a row are fine; '}' was caught by
		// parseList. Keep ']' and ')' usable after grouping checks.
	}
	p.next()
	return mathRuneNode(ch)
}

// parseArg parses one macro or script argument: a braced group or one token.
func (p *texParser) parseArg() (*mathNode, error) {
	if err := p.enterScope(); err != nil {
		return nil, err
	}
	defer p.leaveScope()
	p.skipSpaces()
	if p.eof() {
		return nil, fmt.Errorf("missing argument")
	}
	ch := p.peek()
	if ch == '{' {
		return p.parseAtom()
	}
	if ch == '}' || ch == ']' || ch == ')' || ch == '^' || ch == '_' || ch == '&' {
		return nil, fmt.Errorf("invalid argument %q", string(ch))
	}
	if ch == '\\' {
		return p.parseCommand()
	}
	p.next()
	return mathRuneNode(ch)
}

func (p *texParser) parseCommand() (*mathNode, error) {
	name, word, err := p.takeCommand()
	if err != nil {
		return nil, err
	}
	if !word {
		return p.symbolCommand(name)
	}
	switch name {
	case "frac", "dfrac", "tfrac":
		num, err := p.parseArg()
		if err != nil {
			return nil, err
		}
		den, err := p.parseArg()
		if err != nil {
			return nil, err
		}
		return &mathNode{kind: mnFrac, class: classInner, num: num, den: den}, nil
	case "sqrt":
		p.skipSpaces()
		var index *mathNode
		if !p.eof() && p.peek() == '[' {
			p.next()
			idx, err := p.parseList(']', false)
			if err != nil {
				return nil, err
			}
			if p.eof() || p.peek() != ']' {
				return nil, fmt.Errorf("missing ] in root index")
			}
			p.next()
			index = idx
		}
		body, err := p.parseArg()
		if err != nil {
			return nil, err
		}
		return &mathNode{kind: mnSqrt, class: classOrd, body: body, index: index}, nil
	case "left":
		left, err := p.parseDelimiter()
		if err != nil {
			return nil, err
		}
		body, err := p.parseList(0, true)
		if err != nil {
			return nil, err
		}
		p.skipSpaces()
		name, word, _, ok := p.peekCommand()
		if !ok || !word || name != "right" {
			return nil, fmt.Errorf("missing \\right")
		}
		p.takeCommand()
		right, err := p.parseDelimiter()
		if err != nil {
			return nil, err
		}
		return &mathNode{kind: mnDelim, class: classInner, body: body, left: left, right: right}, nil
	case "right":
		return nil, fmt.Errorf("unexpected \\right")
	case "text", "textrm", "textnormal", "textup", "mbox":
		s, err := p.parseTextGroup()
		if err != nil {
			return nil, err
		}
		return &mathNode{kind: mnSym, class: classOrd, font: mfText, text: s}, nil
	case "textbf":
		s, err := p.parseTextGroup()
		if err != nil {
			return nil, err
		}
		return &mathNode{kind: mnSym, class: classOrd, font: mfBold, text: s}, nil
	case "textit":
		s, err := p.parseTextGroup()
		if err != nil {
			return nil, err
		}
		return &mathNode{kind: mnSym, class: classOrd, font: mfItalic, text: s}, nil
	case "mathrm":
		arg, err := p.parseArg()
		if err != nil {
			return nil, err
		}
		applyMathFont(arg, mfRoman)
		return arg, nil
	case "operatorname":
		arg, err := p.parseArg()
		if err != nil {
			return nil, err
		}
		applyMathFont(arg, mfRoman)
		arg.class = classOp
		return arg, nil
	case "mathbf":
		arg, err := p.parseArg()
		if err != nil {
			return nil, err
		}
		applyMathFont(arg, mfBold)
		return arg, nil
	case "mathit":
		arg, err := p.parseArg()
		if err != nil {
			return nil, err
		}
		applyMathFont(arg, mfItalic)
		return arg, nil
	case "boldsymbol", "bm":
		arg, err := p.parseArg()
		if err != nil {
			return nil, err
		}
		applyMathFont(arg, mfBoldItalic)
		return arg, nil
	case "mathbb":
		arg, err := p.parseArg()
		if err != nil {
			return nil, err
		}
		applyMathFont(arg, mfBlackboard)
		return arg, nil
	case "mathcal", "mathscr":
		arg, err := p.parseArg()
		if err != nil {
			return nil, err
		}
		applyMathFont(arg, mfItalic)
		return arg, nil
	case "mathsf", "mathtt":
		arg, err := p.parseArg()
		if err != nil {
			return nil, err
		}
		applyMathFont(arg, mfRoman)
		return arg, nil
	case "displaystyle", "textstyle", "scriptstyle", "scriptscriptstyle":
		return &mathNode{kind: mnRow, class: classOrd}, nil
	case "limits", "nolimits":
		return nil, fmt.Errorf("unexpected \\%s", name)
	}
	if name == "hat" || name == "widehat" {
		arg, err := p.parseArg()
		if err != nil {
			return nil, err
		}
		return &mathNode{kind: mnHat, class: classOrd, body: arg}, nil
	}
	if name == "underbrace" {
		body, err := p.parseArg()
		if err != nil {
			return nil, err
		}
		return &mathNode{kind: mnUnderbrace, class: classOrd, body: body}, nil
	}
	if scale, ok := mathSizedDelimCommands[name]; ok {
		tok, err := p.parseDelimiter()
		if err != nil {
			return nil, err
		}
		cls := classOrd
		switch tok {
		case "(", "[", "{", "⟨", "⌈", "⌊":
			cls = classOpen
		case ")", "]", "}", "⟩", "⌉", "⌋":
			cls = classClose
		}
		if strings.HasSuffix(name, "l") {
			cls = classOpen
		} else if strings.HasSuffix(name, "r") {
			cls = classClose
		} else if strings.HasSuffix(name, "m") {
			cls = classRel
		}
		return &mathNode{kind: mnSizedDelim, class: cls, left: tok, delimScale: scale}, nil
	}
	if spec, ok := mathBigOps[name]; ok {
		return &mathNode{kind: mnSym, class: classOp, font: mfRoman, text: spec.text,
			bigOp: true, defaultLimits: spec.limits}, nil
	}
	if spec, ok := mathFunctions[name]; ok {
		return &mathNode{kind: mnSym, class: classOp, font: mfRoman, text: spec.text,
			defaultLimits: spec.limits}, nil
	}
	if spaces, ok := mathSpacingCommands[name]; ok {
		return &mathNode{kind: mnSpace, class: classOrd, width: spaces}, nil
	}
	if text, ok := mathGreek[name]; ok {
		return &mathNode{kind: mnSym, class: classOrd, font: mfMath, text: text}, nil
	}
	if spec, ok := mathSymbols[name]; ok {
		return &mathNode{kind: mnSym, class: spec.class, font: mfMath, text: spec.text}, nil
	}
	return nil, fmt.Errorf("unsupported command \\%s", name)
}

func (p *texParser) symbolCommand(name string) (*mathNode, error) {
	switch name {
	case " ", "~":
		return &mathNode{kind: mnSpace, class: classOrd, width: 0.28}, nil
	case ",":
		return &mathNode{kind: mnSpace, class: classOrd, width: 3.0 / 18.0}, nil
	case ":":
		return &mathNode{kind: mnSpace, class: classOrd, width: 4.0 / 18.0}, nil
	case ">":
		return &mathNode{kind: mnSpace, class: classOrd, width: 4.0 / 18.0}, nil
	case ";":
		return &mathNode{kind: mnSpace, class: classOrd, width: 5.0 / 18.0}, nil
	case "!":
		return &mathNode{kind: mnSpace, class: classOrd, width: -3.0 / 18.0}, nil
	case "{", "lbrace":
		return &mathNode{kind: mnSym, class: classOpen, font: mfMath, text: "{"}, nil
	case "}", "rbrace":
		return &mathNode{kind: mnSym, class: classClose, font: mfMath, text: "}"}, nil
	case "|":
		return &mathNode{kind: mnSym, class: classOrd, font: mfMath, text: "‖"}, nil
	case "_":
		return &mathNode{kind: mnSym, class: classOrd, font: mfMath, text: "_"}, nil
	case "%":
		return &mathNode{kind: mnSym, class: classOrd, font: mfMath, text: "%"}, nil
	case "&":
		return &mathNode{kind: mnSym, class: classOrd, font: mfMath, text: "&"}, nil
	case "#":
		return &mathNode{kind: mnSym, class: classOrd, font: mfMath, text: "#"}, nil
	case "$":
		return &mathNode{kind: mnSym, class: classOrd, font: mfMath, text: "$"}, nil
	case "^":
		return &mathNode{kind: mnSym, class: classOrd, font: mfMath, text: "^"}, nil
	case "\\":
		return nil, fmt.Errorf("line breaks are not supported")
	}
	return nil, fmt.Errorf("unsupported control symbol \\%s", name)
}

func (p *texParser) parseDelimiter() (string, error) {
	p.skipSpaces()
	if p.eof() {
		return "", fmt.Errorf("missing delimiter")
	}
	if p.peek() == '\\' {
		name, _, err := p.takeCommand()
		if err != nil {
			return "", err
		}
		switch name {
		case "{", "lbrace":
			return "{", nil
		case "}", "rbrace":
			return "}", nil
		case "|", "Vert", "vert":
			return "‖", nil
		case "langle":
			return "⟨", nil
		case "rangle":
			return "⟩", nil
		case "lceil":
			return "⌈", nil
		case "rceil":
			return "⌉", nil
		case "lfloor":
			return "⌊", nil
		case "rfloor":
			return "⌋", nil
		case "backslash":
			return "\\", nil
		}
		return "", fmt.Errorf("unsupported delimiter \\%s", name)
	}
	ch := p.next()
	switch ch {
	case '(', ')', '[', ']', '|', '.', '/':
		return string(ch), nil
	case '\\':
		return "\\", nil
	}
	return "", fmt.Errorf("unsupported delimiter %q", string(ch))
}

func (p *texParser) parseTextGroup() (string, error) {
	p.skipSpaces()
	if p.eof() || p.peek() != '{' {
		return "", fmt.Errorf("missing text group")
	}
	p.next()
	depth := 1
	var b strings.Builder
	for !p.eof() {
		ch := p.next()
		switch ch {
		case '{':
			depth++
			if depth > maxMathParseDepth {
				return "", fmt.Errorf("text group nested too deeply")
			}
		case '}':
			depth--
			if depth == 0 {
				return b.String(), nil
			}
		case '~':
			b.WriteByte(' ')
		case '$':
			return "", fmt.Errorf("math inside text is not supported")
		case '\\':
			if p.eof() {
				return "", fmt.Errorf("dangling escape in text")
			}
			if mathASCIILetter(p.peek()) {
				start := p.pos
				for !p.eof() && mathASCIILetter(p.peek()) {
					p.pos++
				}
				name := string(p.r[start:p.pos])
				switch name {
				case "textbackslash":
					b.WriteByte('\\')
				case "ldots", "dots":
					b.WriteString("…")
				case "quad":
					b.WriteString("  ")
				default:
					return "", fmt.Errorf("unsupported command \\%s in text", name)
				}
				continue
			}
			esc := p.next()
			switch esc {
			case ' ', ',', ';', ':':
				b.WriteByte(' ')
			case '_', '%', '$', '&', '#', '{', '}', '\\':
				b.WriteRune(esc)
			default:
				return "", fmt.Errorf("unsupported escape \\%s in text", string(esc))
			}
		default:
			if ch == '\n' || ch == '\r' || ch == '\t' {
				b.WriteByte(' ')
			} else {
				b.WriteRune(ch)
			}
		}
	}
	return "", fmt.Errorf("missing } in text")
}

func applyMathFont(n *mathNode, font mathFont) {
	if n == nil {
		return
	}
	if n.kind == mnSym {
		n.font = font
		if font == mfBlackboard {
			var b strings.Builder
			for _, r := range n.text {
				if mapped, ok := mathBlackboard[r]; ok {
					b.WriteRune(mapped)
				} else {
					b.WriteRune(r)
				}
			}
			n.text = b.String()
		}
	}
	for _, child := range n.children {
		applyMathFont(child, font)
	}
	if n.num != nil {
		applyMathFont(n.num, font)
	}
	if n.den != nil {
		applyMathFont(n.den, font)
	}
	if n.base != nil {
		applyMathFont(n.base, font)
	}
	if n.sup != nil {
		applyMathFont(n.sup, font)
	}
	if n.sub != nil {
		applyMathFont(n.sub, font)
	}
	if n.body != nil {
		applyMathFont(n.body, font)
	}
	if n.index != nil {
		applyMathFont(n.index, font)
	}
}

func mathRuneNode(r rune) (*mathNode, error) {
	switch r {
	case '+', '-', '*':
		text := string(r)
		if r == '-' {
			text = "−"
		} else if r == '*' {
			text = "∗"
		}
		return &mathNode{kind: mnSym, class: classBin, font: mfMath, text: text}, nil
	case '=', '<', '>':
		return &mathNode{kind: mnSym, class: classRel, font: mfMath, text: string(r)}, nil
	case ':':
		return &mathNode{kind: mnSym, class: classRel, font: mfMath, text: ":"}, nil
	case ',', ';':
		return &mathNode{kind: mnSym, class: classPunct, font: mfMath, text: string(r)}, nil
	case '(', '[', '{':
		return &mathNode{kind: mnSym, class: classOpen, font: mfMath, text: string(r)}, nil
	case ')', ']':
		return &mathNode{kind: mnSym, class: classClose, font: mfMath, text: string(r)}, nil
	case '!':
		return &mathNode{kind: mnSym, class: classClose, font: mfMath, text: "!"}, nil
	case '|':
		return &mathNode{kind: mnSym, class: classOrd, font: mfMath, text: "|"}, nil
	case '/':
		return &mathNode{kind: mnSym, class: classOrd, font: mfMath, text: "/"}, nil
	case '~':
		return &mathNode{kind: mnSpace, class: classOrd, width: 0.28}, nil
	case '%':
		return &mathNode{kind: mnSym, class: classOrd, font: mfMath, text: "%"}, nil
	case '#':
		return &mathNode{kind: mnSym, class: classOrd, font: mfMath, text: "#"}, nil
	case '?':
		return &mathNode{kind: mnSym, class: classOrd, font: mfMath, text: "?"}, nil
	case '\'':
		return &mathNode{kind: mnSym, class: classOrd, font: mfMath, text: "′"}, nil
	case '&':
		return nil, fmt.Errorf("alignment is not supported")
	case 0:
		return nil, fmt.Errorf("unexpected NUL")
	}
	font := mfMath
	if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r) {
		font = mfText
	}
	return &mathNode{kind: mnSym, class: classOrd, font: font, text: string(r)}, nil
}

// mathLayout is a laid-out formula in coordinates relative to its baseline:
// x grows right, y grows down, and the baseline is y=0. h reaches above it
// (negative y), d below it (positive y).
type mathBox struct {
	w, h, d float32
	glyphs  []mathGlyphOp
	rules   []mathRuleOp
	paths   []mathPathOp
}

type mathGlyphOp struct {
	glyphs []ui.Glyph
	x, y   float32
}

type mathRuleOp struct {
	x, y, w, h float32
}

type mathPathOp struct {
	pts   [][2]float32
	width float32
}

type mathLayoutBudget struct {
	depth  int
	ops    int
	points int
}

func (b *mathLayoutBudget) addOps(n int) error {
	b.ops += n
	if b.ops > maxMathLayoutOps {
		return fmt.Errorf("formula layout budget exceeded")
	}
	return nil
}

func (b *mathLayoutBudget) addPoints(n int) error {
	b.points += n
	if b.points > maxMathLayoutPts {
		return fmt.Errorf("formula drawing budget exceeded")
	}
	return nil
}

func (b *mathBox) addBox(src mathBox, dx, dy float32, budget *mathLayoutBudget) error {
	if err := budget.addOps(len(src.glyphs) + len(src.rules) + len(src.paths)); err != nil {
		return err
	}
	for _, path := range src.paths {
		if err := budget.addPoints(len(path.pts)); err != nil {
			return err
		}
	}
	for _, g := range src.glyphs {
		b.glyphs = append(b.glyphs, mathGlyphOp{glyphs: g.glyphs, x: g.x + dx, y: g.y + dy})
	}
	for _, r := range src.rules {
		b.rules = append(b.rules, mathRuleOp{x: r.x + dx, y: r.y + dy, w: r.w, h: r.h})
	}
	for _, path := range src.paths {
		pts := make([][2]float32, len(path.pts))
		for i, pt := range path.pts {
			pts[i] = [2]float32{pt[0] + dx, pt[1] + dy}
		}
		b.paths = append(b.paths, mathPathOp{pts: pts, width: path.width})
	}
	return nil
}

func (b *mathBox) include(child mathBox) {
	if child.h > b.h {
		b.h = child.h
	}
	if child.d > b.d {
		b.d = child.d
	}
}

func drawMathBox(p *ui.Painter, b mathBox, x, baselineY float32, color ui.Color) {
	for _, g := range b.glyphs {
		p.Glyphs(g.glyphs, x+g.x, baselineY+g.y, color)
	}
	for _, r := range b.rules {
		p.Fill(ui.Rect{X: x + r.x, Y: baselineY + r.y, W: r.w, H: r.h}, color, 0)
	}
	for _, path := range b.paths {
		pts := make([][2]float32, len(path.pts))
		for i, pt := range path.pts {
			pts[i] = [2]float32{x + pt[0], baselineY + pt[1]}
		}
		p.StrokePolyline(pts, path.width, color)
	}
}

type mathCacheKey struct {
	tex     string
	size    float32
	family  string
	display bool
}

var mathCache struct {
	mu      sync.Mutex
	entries map[mathCacheKey]mathBox
}

func mathLayoutCached(tex string, size float32, family string, display bool) (mathBox, bool) {
	tex = strings.TrimSpace(tex)
	if tex == "" || size <= 0 || len(tex) > maxMathSourceBytes {
		return mathBox{}, false
	}
	if size < 6 {
		size = 6
	}
	key := mathCacheKey{tex: tex, size: size, family: family, display: display}
	mathCache.mu.Lock()
	if b, ok := mathCache.entries[key]; ok {
		mathCache.mu.Unlock()
		return b, true
	}
	mathCache.mu.Unlock()

	root, err := mathParse(tex)
	if err != nil {
		return mathBox{}, false
	}
	style := mathStyleText
	if display {
		style = mathStyleDisplay
	}
	budget := &mathLayoutBudget{}
	box, err := layoutMathNode(root, style, size, family, budget)
	if err != nil || box.w <= 0 {
		return mathBox{}, false
	}
	mathCache.mu.Lock()
	if mathCache.entries == nil {
		mathCache.entries = make(map[mathCacheKey]mathBox)
	}
	if len(mathCache.entries) > 512 {
		mathCache.entries = make(map[mathCacheKey]mathBox)
	}
	mathCache.entries[key] = box
	mathCache.mu.Unlock()
	return box, true
}

func layoutMathNode(n *mathNode, style mathStyle, base float32, family string, budget *mathLayoutBudget) (mathBox, error) {
	budget.depth++
	defer func() { budget.depth-- }()
	if budget.depth > maxMathLayoutDepth {
		return mathBox{}, fmt.Errorf("formula nested too deeply")
	}
	if n == nil {
		return mathBox{}, nil
	}
	switch n.kind {
	case mnRow:
		return layoutMathRow(n.children, style, base, family, budget)
	case mnSym:
		return layoutMathSym(n, style, base, family, budget)
	case mnSpace:
		return mathBox{w: n.width * style.size(base)}, nil
	case mnFrac:
		return layoutMathFrac(n, style, base, family, budget)
	case mnScript:
		return layoutMathScript(n, style, base, family, budget)
	case mnSqrt:
		return layoutMathSqrt(n, style, base, family, budget)
	case mnDelim:
		return layoutMathDelim(n, style, base, family, budget)
	case mnHat:
		return layoutMathHat(n, style, base, family, budget)
	case mnUnderbrace:
		return layoutMathUnderbrace(n, style, base, family, budget)
	case mnSizedDelim:
		return layoutMathSizedDelim(n, style, base, family, budget)
	}
	return mathBox{}, fmt.Errorf("unknown math node")
}

func mathSpacingClassTable(left, right mathClass) float32 {
	const (
		thin  = 3.0 / 18.0
		med   = 4.0 / 18.0
		thick = 5.0 / 18.0
	)
	table := [8][8]float32{
		// right: Ord Op Bin Rel Open Close Punct Inner
		{0, thin, med, thick, 0, 0, 0, thin},           // Ord
		{thin, thin, med, thick, 0, 0, 0, thin},        // Op
		{med, med, 0, 0, med, 0, 0, med},               // Bin
		{thick, thick, 0, thick, 0, 0, 0, thick},       // Rel
		{0, 0, 0, 0, 0, 0, 0, 0},                       // Open
		{0, thin, med, thick, 0, 0, 0, thin},           // Close
		{thin, thin, 0, thick, thin, thin, thin, thin}, // Punct
		{thin, thin, med, thick, thin, 0, thin, thin},  // Inner
	}
	return table[left][right]
}

func layoutMathRow(children []*mathNode, style mathStyle, base float32, family string, budget *mathLayoutBudget) (mathBox, error) {
	eff := make([]mathClass, len(children))
	atoms := make([]int, 0, len(children))
	for i, ch := range children {
		if ch.kind == mnSpace {
			eff[i] = classOrd
			continue
		}
		eff[i] = ch.class
		atoms = append(atoms, i)
	}
	// TeX demotes a binary operator with no operand on either side to Ord.
	for k, idx := range atoms {
		if eff[idx] != classBin {
			continue
		}
		demote := k == 0
		if k > 0 {
			switch eff[atoms[k-1]] {
			case classBin, classOp, classRel, classOpen, classPunct:
				demote = true
			}
		}
		if demote {
			eff[idx] = classOrd
		}
	}
	for k := len(atoms) - 1; k >= 0; k-- {
		idx := atoms[k]
		if eff[idx] != classBin {
			continue
		}
		demote := k == len(atoms)-1
		if k+1 < len(atoms) {
			switch eff[atoms[k+1]] {
			case classBin, classRel, classClose, classPunct:
				demote = true
			}
		}
		if demote {
			eff[idx] = classOrd
		}
	}

	var out mathBox
	x := float32(0)
	var prev mathClass
	havePrev := false
	styleSize := style.size(base)
	for i, ch := range children {
		if ch.kind == mnSpace {
			out.w = x + ch.width*styleSize
			x = out.w
			continue
		}
		cls := eff[i]
		if havePrev {
			x += mathSpacingClassTable(prev, cls) * styleSize
		}
		b, err := layoutMathNode(ch, style, base, family, budget)
		if err != nil {
			return mathBox{}, err
		}
		if err := out.addBox(b, x, 0, budget); err != nil {
			return mathBox{}, err
		}
		out.include(b)
		x += b.w
		prev = cls
		havePrev = true
		if x > out.w {
			out.w = x
		}
	}
	if x > out.w {
		out.w = x
	}
	return out, nil
}

func mathFontWeightItalic(font mathFont) (int, bool) {
	switch font {
	case mfBold:
		return 700, false
	case mfItalic:
		return 400, true
	case mfBoldItalic:
		return 700, true
	default:
		return 400, false
	}
}

func mathItalicRune(r rune) bool {
	if mathASCIILetter(r) {
		return true
	}
	if unicode.Is(unicode.Greek, r) && unicode.IsLower(r) {
		return true
	}
	return false
}

func glyphRunAdvance(glyphs []ui.Glyph) float32 {
	w := float32(0)
	for _, g := range glyphs {
		if g.X+g.Advance > w {
			w = g.X + g.Advance
		}
	}
	return w
}

func layoutMathSym(n *mathNode, style mathStyle, base float32, family string, budget *mathLayoutBudget) (mathBox, error) {
	text := n.text
	if text == "" {
		return mathBox{}, nil
	}
	size := style.size(base)
	bigDisplay := n.bigOp && style == mathStyleDisplay
	if bigDisplay {
		size *= 1.35
	}
	var out mathBox
	weight, italic := mathFontWeightItalic(n.font)

	addRun := func(run string, ital bool, weight int) error {
		glyphs := ui.Shape(run, ui.Font{Family: family, Size: size, Weight: weight, Italic: ital})
		adv := glyphRunAdvance(glyphs)
		if adv == 0 {
			if strings.TrimSpace(run) == "" {
				adv = float32(len([]rune(run))) * size * 0.28
			} else if len(glyphs) == 0 {
				return fmt.Errorf("no glyph for %q", run)
			}
		}
		if err := budget.addOps(1); err != nil {
			return err
		}
		out.glyphs = append(out.glyphs, mathGlyphOp{glyphs: glyphs, x: out.w, y: 0})
		out.w += adv
		return nil
	}

	if n.font == mfMath {
		var run strings.Builder
		runItalic := false
		have := false
		flush := func() error {
			if !have {
				return nil
			}
			err := addRun(run.String(), runItalic, 400)
			run.Reset()
			have = false
			return err
		}
		for _, r := range text {
			it := mathItalicRune(r)
			if have && it != runItalic {
				if err := flush(); err != nil {
					return mathBox{}, err
				}
			}
			runItalic = it
			have = true
			run.WriteRune(r)
		}
		if err := flush(); err != nil {
			return mathBox{}, err
		}
	} else if strings.ContainsRune(text, ' ') {
		// Text macros keep their spaces, including leading, trailing and
		// repeated ones; shape the words and add measured word gaps.
		start := 0
		for i := 0; i <= len(text); i++ {
			if i < len(text) && text[i] != ' ' {
				continue
			}
			if i > start {
				if err := addRun(text[start:i], italic, weight); err != nil {
					return mathBox{}, err
				}
			}
			if i < len(text) {
				out.w += size * 0.28
			}
			start = i + 1
		}
	} else {
		if err := addRun(text, italic, weight); err != nil {
			return mathBox{}, err
		}
	}

	for _, r := range text {
		h, d := mathRuneExtent(r, size)
		if h > out.h {
			out.h = h
		}
		if d > out.d {
			out.d = d
		}
	}
	if n.bigOp {
		axis := styleSizeAxis(style, base)
		dy := -axis + (out.h-out.d)/2
		shifted := mathBox{w: out.w}
		if err := shifted.addBox(out, 0, dy, budget); err != nil {
			return mathBox{}, err
		}
		shifted.h = out.h - dy
		shifted.d = out.d + dy
		if shifted.h < 0 {
			shifted.h = 0
		}
		if shifted.d < 0 {
			shifted.d = 0
		}
		return shifted, nil
	}
	return out, nil
}

func styleSizeAxis(style mathStyle, base float32) float32 {
	return style.size(base) * 0.25
}

func mathRuneExtent(r rune, size float32) (h, d float32) {
	switch r {
	case ' ', '\t':
		return 0, 0
	case '(', ')', '[', ']', '{', '}':
		return 0.76 * size, 0.22 * size
	case '|', '‖', '∣':
		return 0.82 * size, 0.26 * size
	case '/':
		return 0.76 * size, 0.20 * size
	case '+', '−', '-', '±', '∓', '×', '÷', '⋅', '∗', '=', '<', '>', '≤', '≥', '≠', '≈', '≡',
		'∼', '≃', '≅', '∝', '≪', '≫', '→', '←', '↔', '⇒', '⇐', '⇔', '↦', '∈', '∉', '⊂', '⊃',
		'⊆', '⊇', '∪', '∩', '∧', '∨', '⊕', '⊗', '⊙', '⊥', '∥':
		return 0.60 * size, 0.10 * size
	case ',', ';':
		return 0.12 * size, 0.16 * size
	case '.', ':':
		return 0.10 * size, 0.08 * size
	case '\'', '′':
		return 0.42 * size, 0
	case '_':
		return 0, 0.18 * size
	case '∑', '∏', '∐', '⋃', '⋂', '⋁', '⋀', '⨁', '⨂', '⨀', '⨆':
		return 0.82 * size, 0.20 * size
	case '∫', '∬', '∭', '∮':
		return 0.88 * size, 0.26 * size
	case '∞', '∂', '∇', '∀', '∃', '∄', '∅', 'ℵ', 'ℏ', 'ℓ', '℘', 'ℜ', 'ℑ':
		return 0.74 * size, 0.08 * size
	case '…', '⋯':
		return 0.10 * size, 0.08 * size
	case '⋮', '⋱':
		return 0.76 * size, 0.26 * size
	}
	if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r) {
		return 0.84 * size, 0.16 * size
	}
	if r >= '0' && r <= '9' {
		return 0.68 * size, 0
	}
	if r >= 'A' && r <= 'Z' {
		if r == 'Q' {
			return 0.70 * size, 0.08 * size
		}
		return 0.70 * size, 0.02 * size
	}
	if r >= 'a' && r <= 'z' {
		switch r {
		case 'b', 'd', 'f', 'h', 'k', 'l', 't':
			return 0.72 * size, 0
		case 'g', 'j', 'p', 'q', 'y':
			return 0.52 * size, 0.20 * size
		default:
			return 0.52 * size, 0
		}
	}
	if unicode.IsLetter(r) {
		if unicode.IsUpper(r) {
			return 0.70 * size, 0.03 * size
		}
		switch r {
		case 'β', 'γ', 'ζ', 'η', 'μ', 'ξ', 'ρ', 'φ', 'χ', 'ψ', 'ς', 'ϕ', 'ϱ', 'ϖ':
			return 0.54 * size, 0.18 * size
		default:
			return 0.52 * size, 0.08 * size
		}
	}
	if unicode.IsDigit(r) {
		return 0.68 * size, 0
	}
	return 0.72 * size, 0.16 * size
}

func layoutMathFrac(n *mathNode, style mathStyle, base float32, family string, budget *mathLayoutBudget) (mathBox, error) {
	childStyle := style.frac()
	num, err := layoutMathNode(n.num, childStyle, base, family, budget)
	if err != nil {
		return mathBox{}, err
	}
	den, err := layoutMathNode(n.den, childStyle, base, family, budget)
	if err != nil {
		return mathBox{}, err
	}
	size := style.size(base)
	axis := size * 0.25
	thickness := max(float32(1), size*0.055)
	var gap float32
	switch style {
	case mathStyleDisplay:
		gap = size * 0.16
	case mathStyleText:
		gap = size * 0.12
	default:
		gap = size * 0.09
	}
	side := size * 0.08
	barTop := -axis - thickness/2
	barBottom := -axis + thickness/2
	numBaseline := barTop - gap - num.d
	denBaseline := barBottom + gap + den.h
	width := max(num.w, den.w) + 2*side

	var out mathBox
	out.w = width
	if err := out.addBox(num, (width-num.w)/2, numBaseline, budget); err != nil {
		return mathBox{}, err
	}
	if err := out.addBox(den, (width-den.w)/2, denBaseline, budget); err != nil {
		return mathBox{}, err
	}
	if err := budget.addOps(1); err != nil {
		return mathBox{}, err
	}
	out.rules = append(out.rules, mathRuleOp{x: 0, y: barTop, w: width, h: thickness})
	numTop := numBaseline - num.h
	denBottom := denBaseline + den.d
	out.h = max(-numTop, -barTop)
	out.d = max(denBottom, barBottom)
	if out.h < 0 {
		out.h = 0
	}
	if out.d < 0 {
		out.d = 0
	}
	return out, nil
}

func layoutMathScript(n *mathNode, style mathStyle, base float32, family string, budget *mathLayoutBudget) (mathBox, error) {
	baseBox, err := layoutMathNode(n.base, style, base, family, budget)
	if err != nil {
		return mathBox{}, err
	}
	if style == mathStyleDisplay && mathBaseUsesLimits(n.base) {
		return layoutMathLimits(baseBox, n.sup, n.sub, style, base, family, budget)
	}
	scriptStyle := style.script()
	scriptSize := scriptStyle.size(base)
	var supBox, subBox mathBox
	if n.sup != nil {
		supBox, err = layoutMathNode(n.sup, scriptStyle, base, family, budget)
		if err != nil {
			return mathBox{}, err
		}
	}
	if n.sub != nil {
		subBox, err = layoutMathNode(n.sub, scriptStyle, base, family, budget)
		if err != nil {
			return mathBox{}, err
		}
	}
	size := style.size(base)
	gap := size * 0.035
	supRise := max(size*0.36, baseBox.h-size*0.28)
	subDrop := max(size*0.18, baseBox.d-scriptSize*0.35)
	supY := -supRise
	subY := subDrop
	if n.sup != nil && n.sub != nil {
		supBottom := supY + supBox.d
		subTop := subY - subBox.h
		want := scriptSize * 0.12
		if supBottom > subTop-want {
			overlap := supBottom - (subTop - want)
			supY -= overlap / 2
			subY += overlap / 2
		}
	}
	scriptX := baseBox.w + gap
	scriptW := max(supBox.w, subBox.w)
	var out mathBox
	out.w = scriptX + scriptW
	if err := out.addBox(baseBox, 0, 0, budget); err != nil {
		return mathBox{}, err
	}
	out.h, out.d = baseBox.h, baseBox.d
	if n.sup != nil {
		if err := out.addBox(supBox, scriptX, supY, budget); err != nil {
			return mathBox{}, err
		}
		top := supY - supBox.h
		if -top > out.h {
			out.h = -top
		}
		if bottom := supY + supBox.d; bottom > out.d {
			out.d = bottom
		}
	}
	if n.sub != nil {
		if err := out.addBox(subBox, scriptX, subY, budget); err != nil {
			return mathBox{}, err
		}
		top := subY - subBox.h
		if -top > out.h {
			out.h = -top
		}
		if bottom := subY + subBox.d; bottom > out.d {
			out.d = bottom
		}
	}
	if out.h < 0 {
		out.h = 0
	}
	if out.d < 0 {
		out.d = 0
	}
	return out, nil
}

func mathBaseUsesLimits(base *mathNode) bool {
	if base == nil {
		return false
	}
	if base.limitMode == 2 {
		return false
	}
	if base.limitMode == 1 {
		return true
	}
	return base.defaultLimits
}

func layoutMathLimits(baseBox mathBox, supNode, subNode *mathNode, style mathStyle, base float32, family string, budget *mathLayoutBudget) (mathBox, error) {
	scriptStyle := style.script()
	var supBox, subBox mathBox
	var err error
	if supNode != nil {
		supBox, err = layoutMathNode(supNode, scriptStyle, base, family, budget)
		if err != nil {
			return mathBox{}, err
		}
	}
	if subNode != nil {
		subBox, err = layoutMathNode(subNode, scriptStyle, base, family, budget)
		if err != nil {
			return mathBox{}, err
		}
	}
	size := style.size(base)
	gap := max(float32(1.5), size*0.13)
	width := max(baseBox.w, max(supBox.w, subBox.w))
	var out mathBox
	out.w = width
	out.h, out.d = baseBox.h, baseBox.d
	if err := out.addBox(baseBox, (width-baseBox.w)/2, 0, budget); err != nil {
		return mathBox{}, err
	}
	if supNode != nil {
		supY := -baseBox.h - gap - supBox.d
		if err := out.addBox(supBox, (width-supBox.w)/2, supY, budget); err != nil {
			return mathBox{}, err
		}
		top := supY - supBox.h
		if -top > out.h {
			out.h = -top
		}
		if bottom := supY + supBox.d; bottom > out.d {
			out.d = bottom
		}
	}
	if subNode != nil {
		subY := baseBox.d + gap + subBox.h
		if err := out.addBox(subBox, (width-subBox.w)/2, subY, budget); err != nil {
			return mathBox{}, err
		}
		top := subY - subBox.h
		if -top > out.h {
			out.h = -top
		}
		if bottom := subY + subBox.d; bottom > out.d {
			out.d = bottom
		}
	}
	if out.h < 0 {
		out.h = 0
	}
	if out.d < 0 {
		out.d = 0
	}
	return out, nil
}

func layoutMathSqrt(n *mathNode, style mathStyle, base float32, family string, budget *mathLayoutBudget) (mathBox, error) {
	body, err := layoutMathNode(n.body, style, base, family, budget)
	if err != nil {
		return mathBox{}, err
	}
	var indexBox mathBox
	if n.index != nil {
		indexBox, err = layoutMathNode(n.index, style.script(), base, family, budget)
		if err != nil {
			return mathBox{}, err
		}
	}
	size := style.size(base)
	thickness := max(float32(1), size*0.055)
	gap := size * 0.12
	overbarCenter := -body.h - gap - thickness/2
	radicalW := size * 0.52
	bodyX := radicalW + size*0.08
	barEnd := bodyX + body.w + size*0.06
	peakX := radicalW * 0.72
	bottomY := max(body.d+size*0.06, size*0.18)
	startY := -min(body.h, size*0.65)*0.35 - size*0.06
	if startY > -size*0.10 {
		startY = -size * 0.10
	}
	offsetX := float32(0)
	if n.index != nil && indexBox.w > 0 {
		offsetX = min(indexBox.w*0.55, radicalW*0.65)
	}

	var out mathBox
	out.w = offsetX + barEnd
	if err := out.addBox(body, offsetX+bodyX, 0, budget); err != nil {
		return mathBox{}, err
	}
	points := [][2]float32{
		{offsetX, startY},
		{offsetX + radicalW*0.30, bottomY},
		{offsetX + peakX, overbarCenter},
	}
	if err := budget.addOps(2); err != nil {
		return mathBox{}, err
	}
	if err := budget.addPoints(len(points)); err != nil {
		return mathBox{}, err
	}
	out.paths = append(out.paths, mathPathOp{pts: points, width: thickness})
	out.rules = append(out.rules, mathRuleOp{
		x: offsetX + peakX, y: overbarCenter - thickness/2,
		w: barEnd - peakX, h: thickness,
	})
	if n.index != nil && indexBox.w > 0 {
		// The root index sits above the leading tick, tucked toward the bar.
		idxX := max(float32(0), offsetX-indexBox.w*0.45)
		idxY := overbarCenter + min(float32(0), -indexBox.h*0.25)
		if err := out.addBox(indexBox, idxX, idxY, budget); err != nil {
			return mathBox{}, err
		}
		if top := idxY - indexBox.h; -top > out.h {
			out.h = -top
		}
	}
	out.h = max(out.h, -(overbarCenter - thickness/2))
	out.d = max(out.d, max(body.d, bottomY)+thickness/2)
	return out, nil
}

func layoutMathDelim(n *mathNode, style mathStyle, base float32, family string, budget *mathLayoutBudget) (mathBox, error) {
	body, err := layoutMathNode(n.body, style, base, family, budget)
	if err != nil {
		return mathBox{}, err
	}
	size := style.size(base)
	axis := size * 0.25
	sw := max(float32(1.1), size*0.07)
	normalHalf := size * 0.5
	pad := size * 0.10
	half := max(normalHalf, max(body.h-axis+pad, body.d+axis+pad))
	top := -axis - half
	bottom := -axis + half

	leftW := mathDelimWidth(n.left, size) + sw
	rightW := mathDelimWidth(n.right, size) + sw
	if n.left == "." || n.left == "" {
		leftW = 0
	}
	if n.right == "." || n.right == "" {
		rightW = 0
	}
	innerPad := size * 0.05
	bodyX := leftW
	if leftW > 0 {
		bodyX += innerPad
	}
	rightX := bodyX + body.w
	if rightW > 0 {
		rightX += innerPad
	}

	var out mathBox
	out.w = rightX + rightW
	if err := out.addBox(body, bodyX, 0, budget); err != nil {
		return mathBox{}, err
	}
	out.h = body.h
	out.d = body.d
	if n.left != "." && n.left != "" {
		if err := appendDelimiter(&out, n.left, 0, top, bottom, size, sw, budget); err != nil {
			return mathBox{}, err
		}
	}
	if n.right != "." && n.right != "" {
		if err := appendDelimiter(&out, n.right, rightX, top, bottom, size, sw, budget); err != nil {
			return mathBox{}, err
		}
	}
	if -top > out.h {
		out.h = -top
	}
	if bottom > out.d {
		out.d = bottom
	}
	return out, nil
}

func layoutMathHat(n *mathNode, style mathStyle, base float32, family string, budget *mathLayoutBudget) (mathBox, error) {
	body, err := layoutMathNode(n.body, style, base, family, budget)
	if err != nil {
		return mathBox{}, err
	}
	size := style.size(base)
	sw := max(float32(1), size*0.055)
	hatW := max(body.w+size*0.14, size*0.28)
	hatH := size * 0.15
	topY := -(body.h + size*0.07 + hatH)
	cx := hatW / 2
	pts := [][2]float32{
		{cx - hatW/2, topY + hatH},
		{cx, topY},
		{cx + hatW/2, topY + hatH},
	}
	var out mathBox
	out.w = max(body.w, hatW)
	if err := out.addBox(body, (out.w-body.w)/2, 0, budget); err != nil {
		return mathBox{}, err
	}
	if err := appendPath(&out, pts, sw, budget); err != nil {
		return mathBox{}, err
	}
	out.h = max(body.h, -topY)
	out.d = body.d
	return out, nil
}

func layoutMathSizedDelim(n *mathNode, style mathStyle, base float32, family string, budget *mathLayoutBudget) (mathBox, error) {
	if n.left == "" || n.left == "." {
		return mathBox{}, nil
	}
	size := style.size(base)
	delimSize := size * n.delimScale
	sw := max(float32(1.1), size*0.07)
	axis := size * 0.25
	half := delimSize * 0.5
	top := -axis - half
	bottom := -axis + half
	width := mathDelimWidth(n.left, delimSize) + sw
	var out mathBox
	out.w = width
	if err := appendDelimiter(&out, n.left, 0, top, bottom, delimSize, sw, budget); err != nil {
		return mathBox{}, err
	}
	out.h = max(float32(0), -top)
	out.d = max(float32(0), bottom)
	return out, nil
}

func layoutMathUnderbrace(n *mathNode, style mathStyle, base float32, family string, budget *mathLayoutBudget) (mathBox, error) {
	body, err := layoutMathNode(n.body, style, base, family, budget)
	if err != nil {
		return mathBox{}, err
	}
	size := style.size(base)
	var label mathBox
	if n.sub != nil {
		label, err = layoutMathNode(n.sub, style.script(), base, family, budget)
		if err != nil {
			return mathBox{}, err
		}
	}
	width := max(body.w, label.w)
	if width <= 0 {
		return mathBox{}, nil
	}
	bodyX := (width - body.w) / 2
	braceTop := body.d + size*0.10
	braceH := max(float32(2), size*0.20)
	braceMid := braceTop + braceH*0.45
	braceBottom := braceTop + braceH
	sw := max(float32(1), size*0.055)
	hook := min(body.w*0.22, size*0.22)
	cusp := min(body.w*0.14, size*0.20)
	if body.w > 0 {
		x0 := bodyX
		x1 := bodyX + body.w
		mid := (x0 + x1) / 2
		addQuad := func(pts *[][2]float32, p0, p1, p2 [2]float32, steps int) {
			for i := 1; i <= steps; i++ {
				t := float32(i) / float32(steps)
				u := 1 - t
				*pts = append(*pts, [2]float32{
					u*u*p0[0] + 2*u*t*p1[0] + t*t*p2[0],
					u*u*p0[1] + 2*u*t*p1[1] + t*t*p2[1],
				})
			}
		}
		var pts [][2]float32
		pts = append(pts, [2]float32{x0, braceTop})
		addQuad(&pts, [2]float32{x0, braceTop}, [2]float32{x0, braceMid}, [2]float32{x0 + hook, braceMid}, 6)
		pts = append(pts, [2]float32{mid - cusp, braceMid})
		addQuad(&pts, [2]float32{mid - cusp, braceMid}, [2]float32{mid - cusp*0.2, braceMid + (braceBottom-braceMid)*0.7}, [2]float32{mid, braceBottom}, 6)
		addQuad(&pts, [2]float32{mid, braceBottom}, [2]float32{mid + cusp*0.2, braceMid + (braceBottom-braceMid)*0.7}, [2]float32{mid + cusp, braceMid}, 6)
		pts = append(pts, [2]float32{x1 - hook, braceMid})
		addQuad(&pts, [2]float32{x1 - hook, braceMid}, [2]float32{x1, braceMid}, [2]float32{x1, braceTop}, 6)
		var out mathBox
		out.w = width
		out.h = body.h
		out.d = body.d
		if err := out.addBox(body, bodyX, 0, budget); err != nil {
			return mathBox{}, err
		}
		if err := appendPath(&out, pts, sw, budget); err != nil {
			return mathBox{}, err
		}
		if n.sub != nil {
			labelY := braceBottom + size*0.10 + label.h
			if err := out.addBox(label, (width-label.w)/2, labelY, budget); err != nil {
				return mathBox{}, err
			}
			if bottom := labelY + label.d; bottom > out.d {
				out.d = bottom
			}
		}
		if bottom := braceBottom + sw/2; bottom > out.d {
			out.d = bottom
		}
		return out, nil
	}
	var out mathBox
	out.w = width
	out.h = body.h
	out.d = max(body.d, braceBottom+sw/2)
	if n.sub != nil {
		labelY := braceBottom + size*0.10 + label.h
		if err := out.addBox(label, (width-label.w)/2, labelY, budget); err != nil {
			return mathBox{}, err
		}
		out.d = max(out.d, labelY+label.d)
	}
	return out, nil
}

func mathDelimWidth(tok string, size float32) float32 {
	switch tok {
	case "", ".":
		return 0
	case "(", ")", "⟨", "⟩":
		return size * 0.46
	case "[", "]", "{", "}", "⌈", "⌉", "⌊", "⌋":
		return size * 0.36
	case "|", "\\":
		return size * 0.16
	case "‖":
		return size * 0.34
	default:
		return size * 0.36
	}
}

func appendDelimiter(dst *mathBox, tok string, x, top, bottom, size, sw float32, budget *mathLayoutBudget) error {
	baseW := mathDelimWidth(tok, size)
	innerW := max(float32(0), baseW-sw)
	x0 := x + sw/2
	itop := top + sw/2
	ibottom := bottom - sw/2
	h := ibottom - itop
	if h <= 0 {
		return nil
	}
	mid := (itop + ibottom) / 2
	var pts [][2]float32
	addQuad := func(p0, p1, p2 [2]float32, n int) {
		for i := 1; i <= n; i++ {
			t := float32(i) / float32(n)
			u := 1 - t
			pts = append(pts, [2]float32{
				u*u*p0[0] + 2*u*t*p1[0] + t*t*p2[0],
				u*u*p0[1] + 2*u*t*p1[1] + t*t*p2[1],
			})
		}
	}
	switch tok {
	case "(":
		// Cubic from right-top to right-bottom, bulging left in the middle.
		p0 := [2]float32{x0 + innerW, itop}
		p1 := [2]float32{x0 - innerW/3, itop + h*0.18}
		p2 := [2]float32{x0 - innerW/3, ibottom - h*0.18}
		p3 := [2]float32{x0 + innerW, ibottom}
		pts = append(pts, p0)
		for i := 1; i <= 14; i++ {
			t := float32(i) / 14
			u := 1 - t
			pts = append(pts, [2]float32{
				u*u*u*p0[0] + 3*u*u*t*p1[0] + 3*u*t*t*p2[0] + t*t*t*p3[0],
				u*u*u*p0[1] + 3*u*u*t*p1[1] + 3*u*t*t*p2[1] + t*t*t*p3[1],
			})
		}
	case ")":
		p0 := [2]float32{x0, itop}
		p1 := [2]float32{x0 + innerW*4/3, itop + h*0.18}
		p2 := [2]float32{x0 + innerW*4/3, ibottom - h*0.18}
		p3 := [2]float32{x0, ibottom}
		pts = append(pts, p0)
		for i := 1; i <= 14; i++ {
			t := float32(i) / 14
			u := 1 - t
			pts = append(pts, [2]float32{
				u*u*u*p0[0] + 3*u*u*t*p1[0] + 3*u*t*t*p2[0] + t*t*t*p3[0],
				u*u*u*p0[1] + 3*u*u*t*p1[1] + 3*u*t*t*p2[1] + t*t*t*p3[1],
			})
		}
	case "[":
		pts = [][2]float32{
			{x0 + innerW, itop}, {x0, itop}, {x0, ibottom}, {x0 + innerW, ibottom},
		}
	case "]":
		pts = [][2]float32{
			{x0, itop}, {x0 + innerW, itop}, {x0 + innerW, ibottom}, {x0, ibottom},
		}
	case "|":
		pts = [][2]float32{{x0 + innerW/2, itop}, {x0 + innerW/2, ibottom}}
	case "‖":
		pts = [][2]float32{
			{x0 + innerW*0.25, itop}, {x0 + innerW*0.25, ibottom},
		}
		if err := appendPath(dst, pts, sw, budget); err != nil {
			return err
		}
		pts = [][2]float32{
			{x0 + innerW*0.75, itop}, {x0 + innerW*0.75, ibottom},
		}
	case "⟨":
		pts = [][2]float32{{x0 + innerW, itop}, {x0, mid}, {x0 + innerW, ibottom}}
	case "⟩":
		pts = [][2]float32{{x0, itop}, {x0 + innerW, mid}, {x0, ibottom}}
	case "⌈":
		pts = [][2]float32{{x0 + innerW, itop}, {x0, itop}, {x0, ibottom}}
	case "⌉":
		pts = [][2]float32{{x0, itop}, {x0 + innerW, itop}, {x0 + innerW, ibottom}}
	case "⌊":
		pts = [][2]float32{{x0, itop}, {x0, ibottom}, {x0 + innerW, ibottom}}
	case "⌋":
		pts = [][2]float32{{x0 + innerW, itop}, {x0 + innerW, ibottom}, {x0, ibottom}}
	case "{":
		stemX := x0 + innerW*0.62
		nibY := mid
		pts = append(pts, [2]float32{x0 + innerW, itop})
		addQuad([2]float32{x0 + innerW, itop}, [2]float32{stemX, itop}, [2]float32{stemX, itop + h*0.18}, 6)
		pts = append(pts, [2]float32{stemX, nibY - h*0.14})
		addQuad([2]float32{stemX, nibY - h*0.14}, [2]float32{stemX, nibY}, [2]float32{x0, nibY}, 6)
		addQuad([2]float32{x0, nibY}, [2]float32{stemX, nibY}, [2]float32{stemX, nibY + h*0.14}, 6)
		pts = append(pts, [2]float32{stemX, ibottom - h*0.18})
		addQuad([2]float32{stemX, ibottom - h*0.18}, [2]float32{stemX, ibottom}, [2]float32{x0 + innerW, ibottom}, 6)
	case "}":
		stemX := x0 + innerW*0.38
		nibY := mid
		pts = append(pts, [2]float32{x0, itop})
		addQuad([2]float32{x0, itop}, [2]float32{stemX, itop}, [2]float32{stemX, itop + h*0.18}, 6)
		pts = append(pts, [2]float32{stemX, nibY - h*0.14})
		addQuad([2]float32{stemX, nibY - h*0.14}, [2]float32{stemX, nibY}, [2]float32{x0 + innerW, nibY}, 6)
		addQuad([2]float32{x0 + innerW, nibY}, [2]float32{stemX, nibY}, [2]float32{stemX, nibY + h*0.14}, 6)
		pts = append(pts, [2]float32{stemX, ibottom - h*0.18})
		addQuad([2]float32{stemX, ibottom - h*0.18}, [2]float32{stemX, ibottom}, [2]float32{x0, ibottom}, 6)
	case "\\":
		pts = [][2]float32{{x0 + innerW, itop}, {x0, ibottom}}
	default:
		return nil
	}
	return appendPath(dst, pts, sw, budget)
}

func appendPath(dst *mathBox, pts [][2]float32, width float32, budget *mathLayoutBudget) error {
	if len(pts) < 2 {
		return nil
	}
	if err := budget.addOps(1); err != nil {
		return err
	}
	if err := budget.addPoints(len(pts)); err != nil {
		return err
	}
	cp := make([][2]float32, len(pts))
	copy(cp, pts)
	dst.paths = append(dst.paths, mathPathOp{pts: cp, width: width})
	return nil
}

// Symbols and commands are kept in one place so formulas use real Unicode
// operators and TeX's atom classes, while unknown commands stay readable as
// source instead of being guessed at.
type mathSymSpec struct {
	text  string
	class mathClass
}

type mathFunctionSpec struct {
	text   string
	limits bool
}

var mathBigOps = map[string]mathFunctionSpec{
	"sum":       {"∑", true},
	"prod":      {"∏", true},
	"coprod":    {"∐", true},
	"int":       {"∫", false},
	"iint":      {"∬", false},
	"iiint":     {"∭", false},
	"oint":      {"∮", false},
	"bigcup":    {"⋃", true},
	"bigcap":    {"⋂", true},
	"bigvee":    {"⋁", true},
	"bigwedge":  {"⋀", true},
	"bigoplus":  {"⨁", true},
	"bigotimes": {"⨂", true},
	"bigodot":   {"⨀", true},
	"bigsqcup":  {"⨆", true},
}

var mathSizedDelimCommands = map[string]float32{
	"big": 1.2, "bigl": 1.2, "bigr": 1.2, "bigm": 1.2,
	"Big": 1.8, "Bigl": 1.8, "Bigr": 1.8, "Bigm": 1.8,
	"bigg": 2.4, "biggl": 2.4, "biggr": 2.4, "biggm": 2.4,
	"Bigg": 3.0, "Biggl": 3.0, "Biggr": 3.0, "Biggm": 3.0,
}

var mathFunctions = map[string]mathFunctionSpec{
	"max":    {"max", true},
	"min":    {"min", true},
	"lim":    {"lim", true},
	"sup":    {"sup", true},
	"inf":    {"inf", true},
	"limsup": {"lim sup", true},
	"liminf": {"lim inf", true},
	"argmax": {"arg max", true},
	"argmin": {"arg min", true},
	"arg":    {"arg", false},
	"deg":    {"deg", false},
	"det":    {"det", false},
	"dim":    {"dim", false},
	"exp":    {"exp", false},
	"gcd":    {"gcd", false},
	"hom":    {"hom", false},
	"ker":    {"ker", false},
	"lg":     {"lg", false},
	"ln":     {"ln", false},
	"log":    {"log", false},
	"Pr":     {"Pr", true},
	"sin":    {"sin", false},
	"cos":    {"cos", false},
	"tan":    {"tan", false},
	"cot":    {"cot", false},
	"sec":    {"sec", false},
	"csc":    {"csc", false},
	"arcsin": {"arcsin", false},
	"arccos": {"arccos", false},
	"arctan": {"arctan", false},
	"sinh":   {"sinh", false},
	"cosh":   {"cosh", false},
	"tanh":   {"tanh", false},
	"coth":   {"coth", false},
	"mod":    {"mod", false},
}

var mathSpacingCommands = map[string]float32{
	"quad":      1.0,
	"qquad":     2.0,
	"enspace":   0.5,
	"thinspace": 3.0 / 18.0,
}

var mathGreek = map[string]string{
	"alpha": "α", "beta": "β", "gamma": "γ", "delta": "δ", "epsilon": "ε", "varepsilon": "ϵ",
	"zeta": "ζ", "eta": "η", "theta": "θ", "vartheta": "ϑ", "iota": "ι", "kappa": "κ",
	"varkappa": "ϰ", "lambda": "λ", "mu": "μ", "nu": "ν", "xi": "ξ", "omicron": "ο",
	"pi": "π", "varpi": "ϖ", "rho": "ρ", "varrho": "ϱ", "sigma": "σ", "varsigma": "ς",
	"tau": "τ", "upsilon": "υ", "phi": "φ", "varphi": "ϕ", "chi": "χ", "psi": "ψ", "omega": "ω",
	"Gamma": "Γ", "Delta": "Δ", "Theta": "Θ", "Lambda": "Λ", "Xi": "Ξ", "Pi": "Π",
	"Sigma": "Σ", "Upsilon": "Υ", "Phi": "Φ", "Psi": "Ψ", "Omega": "Ω",
	"Alpha": "Α", "Beta": "Β", "Epsilon": "Ε", "Zeta": "Ζ", "Eta": "Η", "Iota": "Ι",
	"Kappa": "Κ", "Mu": "Μ", "Nu": "Ν", "Omicron": "Ο", "Rho": "Ρ", "Tau": "Τ", "Chi": "Χ",
}

var mathSymbols = map[string]mathSymSpec{
	// binary operators
	"pm": {"±", classBin}, "mp": {"∓", classBin}, "times": {"×", classBin},
	"div": {"÷", classBin}, "cdot": {"⋅", classBin}, "ast": {"∗", classBin},
	"star": {"⋆", classBin}, "circ": {"∘", classBin}, "bullet": {"∙", classBin},
	"oplus": {"⊕", classBin}, "ominus": {"⊖", classBin}, "otimes": {"⊗", classBin},
	"oslash": {"⊘", classBin}, "odot": {"⊙", classBin}, "cup": {"∪", classBin},
	"cap": {"∩", classBin}, "sqcap": {"⊓", classBin}, "sqcup": {"⊔", classBin},
	"vee": {"∨", classBin}, "wedge": {"∧", classBin}, "lor": {"∨", classBin},
	"land": {"∧", classBin}, "uplus": {"⊎", classBin}, "amalg": {"⨿", classBin},
	"setminus": {"∖", classBin},

	// relations
	"le": {"≤", classRel}, "leq": {"≤", classRel}, "ge": {"≥", classRel}, "geq": {"≥", classRel},
	"ne": {"≠", classRel}, "neq": {"≠", classRel}, "equiv": {"≡", classRel},
	"approx": {"≈", classRel}, "sim": {"∼", classRel}, "simeq": {"≃", classRel},
	"cong": {"≅", classRel}, "propto": {"∝", classRel}, "ll": {"≪", classRel},
	"gg": {"≫", classRel}, "prec": {"≺", classRel}, "succ": {"≻", classRel},
	"preceq": {"⪯", classRel}, "succeq": {"⪰", classRel}, "subset": {"⊂", classRel},
	"supset": {"⊃", classRel}, "subseteq": {"⊆", classRel}, "supseteq": {"⊇", classRel},
	"subsetneq": {"⊊", classRel}, "supsetneq": {"⊋", classRel}, "in": {"∈", classRel},
	"notin": {"∉", classRel}, "ni": {"∋", classRel}, "mid": {"∣", classRel},
	"parallel": {"∥", classRel}, "perp": {"⊥", classRel}, "models": {"⊨", classRel},
	"vdash": {"⊢", classRel}, "dashv": {"⊣", classRel}, "to": {"→", classRel},
	"gets": {"←", classRel}, "leftarrow": {"←", classRel}, "rightarrow": {"→", classRel},
	"leftrightarrow": {"↔", classRel}, "Leftarrow": {"⇐", classRel},
	"Rightarrow": {"⇒", classRel}, "Leftrightarrow": {"⇔", classRel},
	"mapsto": {"↦", classRel}, "longmapsto": {"⟼", classRel},
	"longrightarrow": {"⟶", classRel}, "longleftarrow": {"⟵", classRel},
	"implies": {"⟹", classRel}, "iff": {"⟺", classRel}, "uparrow": {"↑", classRel},
	"downarrow": {"↓", classRel}, "updownarrow": {"↕", classRel},
	"nearrow": {"↗", classRel}, "searrow": {"↘", classRel},
	"asymp": {"≍", classRel}, "bowtie": {"⋈", classRel}, "smile": {"⌣", classRel},
	"frown": {"⌢", classRel},

	// punctuation and delimiters as symbols
	"colon":  {":", classPunct},
	"langle": {"⟨", classOpen}, "rangle": {"⟩", classClose},
	"lceil": {"⌈", classOpen}, "rceil": {"⌉", classClose},
	"lfloor": {"⌊", classOpen}, "rfloor": {"⌋", classClose},
	"vert": {"|", classOrd}, "Vert": {"‖", classOrd}, "backslash": {"\\", classOrd},

	// ordinary symbols
	"ldots": {"…", classOrd}, "dots": {"…", classOrd}, "cdots": {"⋯", classOrd},
	"vdots": {"⋮", classOrd}, "ddots": {"⋱", classOrd}, "infty": {"∞", classOrd},
	"partial": {"∂", classOrd}, "nabla": {"∇", classOrd}, "forall": {"∀", classOrd},
	"exists": {"∃", classOrd}, "nexists": {"∄", classOrd}, "emptyset": {"∅", classOrd},
	"varnothing": {"∅", classOrd}, "aleph": {"ℵ", classOrd}, "hbar": {"ℏ", classOrd},
	"ell": {"ℓ", classOrd}, "wp": {"℘", classOrd}, "Re": {"ℜ", classOrd},
	"Im": {"ℑ", classOrd}, "angle": {"∠", classOrd}, "triangle": {"△", classOrd},
	"square": {"□", classOrd}, "top": {"⊤", classOrd}, "bot": {"⊥", classOrd},
	"prime": {"′", classOrd}, "neg": {"¬", classOrd}, "lnot": {"¬", classOrd},
}

var mathBlackboard = map[rune]rune{
	'A': '𝔸', 'B': '𝔹', 'C': 'ℂ', 'D': '𝔻', 'E': '𝔼', 'F': '𝔽', 'G': '𝔾',
	'H': 'ℍ', 'I': '𝕀', 'J': '𝕁', 'K': '𝕂', 'L': '𝕃', 'M': '𝕄', 'N': 'ℕ',
	'O': '𝕆', 'P': 'ℙ', 'Q': 'ℚ', 'R': 'ℝ', 'S': '𝕊', 'T': '𝕋', 'U': '𝕌',
	'V': '𝕍', 'W': '𝕎', 'X': '𝕏', 'Y': '𝕐', 'Z': 'ℤ',
}

// mathSanitizedSource is a Markdown render source with a backslash before
// literal dollar signs that the upstream single-dollar parser would wrongly
// pair as math. orig and inserts map sanitized offsets back to the source.
type mathSanitizedSource struct {
	text    string
	orig    string
	inserts []int
}

func (s mathSanitizedSource) origOffset(pos int) int {
	if pos <= 0 {
		return 0
	}
	if pos > len(s.text) {
		pos = len(s.text)
	}
	return pos - sort.SearchInts(s.inserts, pos)
}

// mathPureNumericCloser returns the offset of the closing dollar sign of a
// complete single-dollar formula holding only a plain number (optional
// thousands separators and decimals), or -1.
func mathPureNumericCloser(src string, i, end int) int {
	if i+1 >= end || src[i] != '$' || src[i+1] == '$' {
		return -1
	}
	if src[i+1] < '0' || src[i+1] > '9' {
		return -1
	}
	j := i + 1
	first := j
	for j < end && src[j] >= '0' && src[j] <= '9' {
		j++
	}
	if j < end && src[j] == ',' {
		if j-first > 3 {
			return -1
		}
		for j < end && src[j] == ',' {
			j++
			start := j
			for j < end && src[j] >= '0' && src[j] <= '9' {
				j++
			}
			if j-start != 3 {
				return -1
			}
		}
	}
	if j < end && src[j] == '.' {
		j++
		start := j
		for j < end && src[j] >= '0' && src[j] <= '9' {
			j++
		}
		if j == start {
			return -1
		}
	}
	if j >= end || src[j] != '$' {
		return -1
	}
	if j+1 < end && src[j+1] >= '0' && src[j+1] <= '9' {
		return -1
	}
	return j
}

// mathInlineWidthConfig bounds inline typeset objects to the space each
// block really has. Zero width means no width enforcement.
type mathInlineWidthConfig struct {
	width        float32
	baseSize     float32
	family       string
	headingSizes [6]float32
	tableMaxCol  float32
	listIndent   float32
	quoteIndent  float32
}

func mathIsCJK(r rune) bool {
	return unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) ||
		unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r)
}

func mathTextCommand(name string) bool {
	switch name {
	case "text", "textrm", "textnormal", "textup", "mbox", "textbf", "textit":
		return true
	}
	return false
}

func mathSignalRune(r rune) bool {
	switch r {
	case '^', '_', '=', '<', '>', '{', '}', '(', ')', '[', ']', '*', '/', '+', '-':
		return true
	}
	if r > 127 && !mathIsCJK(r) {
		return unicode.Is(unicode.Greek, r) || unicode.IsSymbol(r) || unicode.Is(unicode.Sm, r)
	}
	return false
}

// mathInlineCandidateOK rejects prose that merely happens to sit between two
// dollar signs: raw quotes, raw CJK outside \text{...}, and (for a formula
// that starts with a digit) content with no clear mathematical evidence.
func mathInlineCandidateOK(inner string, digitStart bool) bool {
	if inner == "" || strings.ContainsAny(inner, "\r\n`") {
		return false
	}
	hasSignal := false
	for i := 0; i < len(inner); {
		r, w := utf8.DecodeRuneInString(inner[i:])
		if r == '\\' {
			j := i + 1
			if j < len(inner) && mathASCIILetter(rune(inner[j])) {
				k := j
				for k < len(inner) && mathASCIILetter(rune(inner[k])) {
					k++
				}
				name := inner[j:k]
				hasSignal = true
				if mathTextCommand(name) {
					p := k
					for p < len(inner) && (inner[p] == ' ' || inner[p] == '\t') {
						p++
					}
					if p < len(inner) && inner[p] == '{' {
						depth := 0
						q := p
						for q < len(inner) {
							if inner[q] == '\\' {
								q += 2
								continue
							}
							if inner[q] == '{' {
								depth++
							} else if inner[q] == '}' {
								depth--
								if depth == 0 {
									q++
									break
								}
							}
							q++
						}
						if q > len(inner) {
							q = len(inner)
						}
						i = q
						continue
					}
				}
				i = k
				continue
			}
			hasSignal = true
			if j < len(inner) {
				_, ww := utf8.DecodeRuneInString(inner[j:])
				i = j + ww
			} else {
				i = j
			}
			continue
		}
		if r == '"' || r == '`' || r == '$' {
			return false
		}
		if mathIsCJK(r) {
			return false
		}
		if digitStart && !unicode.IsSpace(r) && mathSignalRune(r) {
			hasSignal = true
		}
		i += w
	}
	if digitStart && !hasSignal {
		return false
	}
	return true
}

// mathLineCloserScan records the closing-dollar candidates on one line in a
// single forward pass, so openers on that line share the same skip ranges
// (backslash escapes and excluded Markdown spans) and never rescan the line
// tail. next[k] is the first eligible closer at or after offset k, or -1.
type mathLineCloserScan struct {
	start int
	next  []int32
}

func newMathLineCloserScan(src string, start, end int, excludedAt func(int) (int, bool)) mathLineCloserScan {
	if start < 0 {
		start = 0
	}
	if end > len(src) {
		end = len(src)
	}
	if start > end {
		start = end
	}
	n := end - start
	closeOK := make([]bool, n)
	for j := start; j < end; {
		if excludedAt != nil {
			if skip, ok := excludedAt(j); ok {
				if skip > j {
					j = min(skip, end)
					continue
				}
			}
		}
		if src[j] == '\\' {
			if j+1 < end {
				_, w := utf8.DecodeRuneInString(src[j+1 : end])
				if w <= 0 {
					w = 1
				}
				j += 1 + w
			} else {
				j++
			}
			continue
		}
		if src[j] == '$' {
			prev := byte('\n')
			if j > 0 {
				prev = src[j-1]
			}
			if prev != ' ' && prev != '\t' && prev != '\n' &&
				!(j+1 < end && src[j+1] >= '0' && src[j+1] <= '9') {
				closeOK[j-start] = true
			}
		}
		_, w := utf8.DecodeRuneInString(src[j:end])
		if w <= 0 {
			w = 1
		}
		j += w
	}
	next := make([]int32, n+1)
	next[n] = -1
	for k := n - 1; k >= 0; k-- {
		if closeOK[k] {
			next[k] = int32(k)
		} else {
			next[k] = next[k+1]
		}
	}
	return mathLineCloserScan{start: start, next: next}
}

func (s mathLineCloserScan) after(i int) int {
	off := i + 1 - s.start
	if off < 0 {
		off = 0
	}
	if off >= len(s.next) {
		return -1
	}
	rel := s.next[off]
	if rel < 0 {
		return -1
	}
	return s.start + int(rel)
}

func (s mathLineCloserScan) find(src string, i int, digitStart bool) (int, bool) {
	j := s.after(i)
	if j < 0 {
		return -1, false
	}
	if !mathInlineCandidateOK(src[i+1:j], digitStart) {
		return -1, true
	}
	return j, false
}

// mathFindSameLineCloser finds a closing dollar for the opener at i on the
// same line. A candidate that spans prose is reported as bad so the opener is
// escaped without eating a real formula later in the paragraph.
func mathFindSameLineCloser(src string, i, lineEnd int, digitStart bool) (int, bool) {
	scan := newMathLineCloserScan(src, i, lineEnd, nil)
	return scan.find(src, i, digitStart)
}

func mathEnvVarAt(src string, i, end int) bool {
	if i+1 >= end || src[i] != '$' {
		return false
	}
	at := i + 1
	if src[at] == '{' {
		z := strings.IndexByte(src[at+1:end], '}')
		if z <= 0 {
			return false
		}
		name := src[at+1 : at+1+z]
		if len(name) < 2 || name[0] < 'A' || name[0] > 'Z' {
			return false
		}
		for k := 0; k < len(name); k++ {
			c := name[k]
			if !(c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_') {
				return false
			}
		}
		return true
	}
	if src[at] < 'A' || src[at] > 'Z' {
		return false
	}
	j := at
	upperPrefix := 0
	for j < end && j-at < 32 {
		c := src[j]
		if c >= 'A' && c <= 'Z' {
			if j == at || upperPrefix == j-at {
				upperPrefix++
			}
			j++
			continue
		}
		if c >= '0' && c <= '9' || c == '_' {
			j++
			continue
		}
		break
	}
	if j-at < 2 || upperPrefix < 2 {
		return false
	}
	if j < end {
		c := src[j]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' {
			return false
		}
	}
	return true
}

func mathStreamingOpenerSafe(src string, i, lineEnd int) bool {
	content := src[i+1 : lineEnd]
	if content == "" || strings.ContainsAny(content, "\"`") {
		return false
	}
	for _, r := range content {
		if mathIsCJK(r) {
			return false
		}
	}
	return true
}

func mathBlockInlineLimit(doc *parser.Document, idx int, cfg mathInlineWidthConfig) (float32, float32) {
	base := cfg.baseSize
	if base <= 0 {
		base = 14
	}
	size := base
	b := doc.Block(idx)
	if b.Kind == parser.Heading && b.Level >= 1 && b.Level <= 6 {
		if cfg.headingSizes[b.Level-1] > 0 {
			size = cfg.headingSizes[b.Level-1]
		} else {
			scale := [6]float32{1.6, 1.35, 1.15, 1, 0.95, 0.9}
			size = base * scale[b.Level-1]
		}
	}
	if cfg.width <= 0 {
		return 0, size
	}
	tableMax := cfg.tableMaxCol
	if tableMax <= 0 {
		tableMax = 24 * base
	}
	if b.Kind == parser.TableCell {
		return max(tableMax, float32(24)), size
	}
	w := cfg.width
	listIndent := cfg.listIndent
	if listIndent <= 0 {
		listIndent = 1.6 * base
	}
	quoteIndent := cfg.quoteIndent
	if quoteIndent <= 0 {
		quoteIndent = 3 + 0.85*base
	}
	for p := b.Parent; p > 0; p = doc.Block(p).Parent {
		switch doc.Block(p).Kind {
		case parser.List:
			w -= listIndent
		case parser.Quote:
			w -= quoteIndent
		}
	}
	if w < 24 {
		w = 24
	}
	return w, size
}

func mathInlineConfigFor(options *markdown.Options, baseSize, width float32) mathInlineWidthConfig {
	cfg := mathInlineWidthConfig{width: width, baseSize: baseSize, family: markdownOptionFont(options)}
	var theme *markdown.Theme
	if options != nil {
		theme = options.Theme
	}
	base := baseSize
	if base <= 0 {
		base = 14
		if theme != nil && theme.FontSize > 0 {
			base = theme.FontSize
		}
	}
	cfg.baseSize = base
	em := [6]float32{1.6, 1.35, 1.15, 1, 0.95, 0.9}
	for i := range cfg.headingSizes {
		scale := em[i]
		if theme != nil && theme.Headings[i].Size > 0 {
			scale = theme.Headings[i].Size
		}
		cfg.headingSizes[i] = base * scale
	}
	listIndent := float32(1.6)
	tableMax := float32(24)
	quoteBar := float32(3)
	if theme != nil {
		if theme.ListIndent > 0 {
			listIndent = theme.ListIndent
		}
		if theme.TableMaxColumn > 0 {
			tableMax = theme.TableMaxColumn
		}
		if theme.QuoteBarWidth > 0 {
			quoteBar = theme.QuoteBarWidth
		}
	}
	cfg.listIndent = listIndent * base
	cfg.quoteIndent = quoteBar + 0.85*base
	cfg.tableMaxCol = tableMax * base
	return cfg
}

func mathInlineTooWide(inner string, size float32, family string, maxW float32) bool {
	if maxW <= 0 || len(inner) > maxMathSourceBytes {
		return false
	}
	box, ok := mathLayoutCached(inner, size, family, false)
	if !ok || box.w <= 0 {
		return false
	}
	return box.w > maxW
}

// mathSanitizeSource protects prose dollar signs without touching code,
// escapes, link destinations, money, or valid math. Unclosed openers are
// left for the Markdown parser's streaming healing.
func mathSanitizeSource(src string) mathSanitizedSource {
	return mathSanitizeSourceWithConfig(src, mathInlineWidthConfig{})
}

func mathSanitizeSourceWithConfig(src string, cfg mathInlineWidthConfig) mathSanitizedSource {
	doc := parser.New(parser.Default)
	doc.Set(src)
	type span struct {
		start, end int
		index      int
	}
	var blocks, excluded []span
	var nativeMathEscapes []int
	for i := 1; i < doc.Len(); i++ {
		b := doc.Block(i)
		switch b.Kind {
		case parser.Paragraph, parser.Heading, parser.TableCell:
			blocks = append(blocks, span{b.Start, b.End, i})
			in := doc.Inlines(i)
			for k := range in {
				n := in[k]
				switch n.Kind {
				case parser.Code, parser.HTML, parser.Math, parser.Image:
					excluded = append(excluded, span{n.Start, n.End, 0})
					if n.Kind == parser.Math && !n.Display && cfg.width > 0 &&
						n.Start >= 0 && n.End <= len(src) && n.End-n.Start >= 4 {
						raw := src[n.Start:n.End]
						if strings.HasPrefix(raw, `\(`) && strings.HasSuffix(raw, `\)`) {
							inlineW, inlineSize := mathBlockInlineLimit(doc, i, cfg)
							if mathInlineTooWide(n.Text, inlineSize, cfg.family, inlineW) {
								nativeMathEscapes = append(nativeMathEscapes, n.Start, n.End-2)
							}
						}
					}
				case parser.Link:
					if n.Auto {
						excluded = append(excluded, span{n.Start, n.End, 0})
						continue
					}
					cutoff := n.Start
					for c := k + 1; c < n.Next && c < len(in); c++ {
						if in[c].End > cutoff {
							cutoff = in[c].End
						}
					}
					if cutoff < n.End {
						excluded = append(excluded, span{cutoff, n.End, 0})
					}
				}
			}
		}
	}
	clamp := func(v int) int {
		if v < 0 {
			return 0
		}
		if v > len(src) {
			return len(src)
		}
		return v
	}
	sort.Slice(excluded, func(i, j int) bool {
		if excluded[i].start != excluded[j].start {
			return excluded[i].start < excluded[j].start
		}
		return excluded[i].end < excluded[j].end
	})
	merged := excluded[:0]
	for _, r := range excluded {
		r.start, r.end = clamp(r.start), clamp(r.end)
		if r.start >= r.end {
			continue
		}
		if n := len(merged); n > 0 && r.start <= merged[n-1].end {
			if r.end > merged[n-1].end {
				merged[n-1].end = r.end
			}
			continue
		}
		merged = append(merged, r)
	}
	excluded = merged
	excludedAt := func(pos int) (int, bool) {
		i := sort.Search(len(excluded), func(i int) bool { return excluded[i].end > pos })
		if i < len(excluded) && excluded[i].start <= pos {
			return excluded[i].end, true
		}
		return 0, false
	}
	var escapes []int
	escapes = append(escapes, nativeMathEscapes...)
	var rewrites map[int]byte
	nextRune := func(i, end int) int {
		if i >= end {
			return i
		}
		_, w := utf8.DecodeRuneInString(src[i:end])
		if w <= 0 {
			w = 1
		}
		return i + w
	}
	escapeAt := func(at int) { escapes = append(escapes, at) }
	for _, block := range blocks {
		start, end := clamp(block.start), clamp(block.end)
		if start >= end {
			continue
		}
		inlineW, inlineSize := mathBlockInlineLimit(doc, block.index, cfg)
		var nextDollar []int32
		hasLaterDollar := func(from int) bool {
			if from >= end {
				return false
			}
			if nextDollar == nil {
				n := end - start
				nextDollar = make([]int32, n+1)
				for k := range nextDollar {
					nextDollar[k] = -1
				}
				dollar := int32(-1)
				blank := int32(-1)
				for k := n - 1; k >= 0; k-- {
					pos := start + k
					if pos+1 < end && src[pos] == '\n' && src[pos+1] == '\n' {
						blank = int32(k)
					}
					if src[pos] == '$' {
						dollar = int32(k)
					}
					if dollar >= 0 && (blank < 0 || dollar < blank) {
						nextDollar[k] = dollar
					}
				}
			}
			idx := from - start
			if idx < 0 {
				idx = 0
			}
			if idx >= len(nextDollar) {
				return false
			}
			return nextDollar[idx] >= 0
		}
		// Openers before noCloserUntil were covered by a scan that found no
		// closer, so they need no second pass over the same range.
		noCloserUntil := start
		lineEnd := start
		var closerScan mathLineCloserScan
		for i := start; i < end; {
			if i >= lineEnd {
				lineEnd = end
				if k := strings.IndexByte(src[i:end], '\n'); k >= 0 {
					lineEnd = i + k
				}
				closerScan = newMathLineCloserScan(src, i, lineEnd, excludedAt)
			}
			if skip, ok := excludedAt(i); ok {
				if skip > i {
					i = min(skip, end)
				} else {
					i++
				}
				continue
			}
			c := src[i]
			if c == '\\' {
				i = nextRune(i+1, end)
				continue
			}
			if c != '$' {
				i = nextRune(i, end)
				continue
			}
			prev, _ := utf8.DecodeLastRuneInString(src[:i])
			prevWord := prev >= '0' && prev <= '9' || prev >= 'A' && prev <= 'Z' || prev >= 'a' && prev <= 'z'
			if i+1 < end && src[i+1] == '$' {
				for i < end && src[i] == '$' {
					i++
				}
				continue
			}
			if i+1 >= end || src[i+1] == ' ' || src[i+1] == '\t' || src[i+1] == '\n' || src[i+1] == '\r' {
				escapeAt(i)
				i++
				continue
			}
			if prevWord {
				escapeAt(i)
				i++
				continue
			}
			if src[i+1] >= '0' && src[i+1] <= '9' {
				if closer := mathPureNumericCloser(src, i, end); closer >= 0 {
					// A complete numeric formula like $500$ reads as money to the
					// single-dollar parser; render it with explicit math
					// delimiters unless it is wider than the container, where
					// readable wrapping source wins. Real $$ math spans are
					// excluded spans, so their dollars are not rewritten.
					if _, excluded := excludedAt(closer); !excluded {
						if mathInlineTooWide(src[i+1:closer], inlineSize, cfg.family, inlineW) {
							escapeAt(i)
							escapeAt(closer)
						} else {
							if rewrites == nil {
								rewrites = map[int]byte{}
							}
							rewrites[i] = '('
							rewrites[closer] = ')'
						}
						i = closer + 1
						continue
					}
				}
				closer, bad := closerScan.find(src, i, true)
				_ = bad
				if closer >= 0 {
					if mathInlineTooWide(src[i+1:closer], inlineSize, cfg.family, inlineW) {
						escapeAt(i)
						escapeAt(closer)
					} else {
						if rewrites == nil {
							rewrites = map[int]byte{}
						}
						rewrites[i] = '('
						rewrites[closer] = ')'
					}
					i = closer + 1
					continue
				}
				escapeAt(i)
				i++
				continue
			}
			if i < noCloserUntil {
				// An earlier scan already proved this opener has no closer.
				escapeAt(i)
				i++
				continue
			}
			closer, bad := closerScan.find(src, i, false)
			if bad {
				// The next dollar starts prose or a later real formula: escape
				// only this opener and keep scanning after it.
				escapeAt(i)
				i++
				continue
			}
			if closer >= 0 {
				if mathInlineTooWide(src[i+1:closer], inlineSize, cfg.family, inlineW) {
					escapeAt(i)
					escapeAt(closer)
				}
				i = closer + 1
				continue
			}
			// No closer on this line. Escape env-like names and openers that
			// could pair across a line break with a later dollar; other
			// unclosed openers stay for streaming healing.
			if mathEnvVarAt(src, i, end) || hasLaterDollar(lineEnd) || !mathStreamingOpenerSafe(src, i, lineEnd) {
				escapeAt(i)
				i++
				continue
			}
			if lineEnd > noCloserUntil {
				noCloserUntil = lineEnd
			}
			i++
		}
	}
	if len(escapes) == 0 && len(rewrites) == 0 {
		return mathSanitizedSource{text: src, orig: src}
	}
	sort.Ints(escapes)
	dedup := escapes[:0]
	for _, at := range escapes {
		if _, rewritten := rewrites[at]; rewritten {
			continue
		}
		if n := len(dedup); n == 0 || dedup[n-1] != at {
			dedup = append(dedup, at)
		}
	}
	escapes = dedup
	type mathEdit struct {
		at      int
		escaped bool
		delim   byte
	}
	edits := make([]mathEdit, 0, len(escapes)+len(rewrites))
	for _, at := range escapes {
		edits = append(edits, mathEdit{at: at, escaped: true})
	}
	for at, delim := range rewrites {
		edits = append(edits, mathEdit{at: at, delim: delim})
	}
	sort.Slice(edits, func(i, j int) bool { return edits[i].at < edits[j].at })
	var out strings.Builder
	out.Grow(len(src) + len(edits))
	inserts := make([]int, 0, len(edits))
	ei := 0
	for i := 0; i < len(src); i++ {
		if ei < len(edits) && edits[ei].at == i {
			inserts = append(inserts, out.Len())
			out.WriteByte('\\')
			if edits[ei].escaped {
				out.WriteByte(src[i])
			} else {
				out.WriteByte(edits[ei].delim)
			}
			ei++
			continue
		}
		out.WriteByte(src[i])
	}
	return mathSanitizedSource{text: out.String(), orig: src, inserts: inserts}
}

// mathSanitizeCache keeps sanitized standalone view sources by content so
// file, result and recap previews reuse the conversation preprocessing
// instead of rescanning the same document every frame.
var mathSanitizeCache struct {
	mu      sync.Mutex
	entries map[string]mathSanitizedSource
}

func mathSanitizeCached(src string) mathSanitizedSource {
	mathSanitizeCache.mu.Lock()
	if s, ok := mathSanitizeCache.entries[src]; ok {
		mathSanitizeCache.mu.Unlock()
		return s
	}
	mathSanitizeCache.mu.Unlock()
	s := mathSanitizeSource(src)
	if len(src) > 1<<20 {
		return s
	}
	mathSanitizeCache.mu.Lock()
	if mathSanitizeCache.entries == nil {
		mathSanitizeCache.entries = make(map[string]mathSanitizedSource)
	}
	if len(mathSanitizeCache.entries) >= 64 {
		clear(mathSanitizeCache.entries)
	}
	mathSanitizeCache.entries[src] = s
	mathSanitizeCache.mu.Unlock()
	return s
}

type mathSanitizeWidthKey struct {
	src string
	cfg mathInlineWidthConfig
}

var mathSanitizeWidthCache struct {
	mu      sync.Mutex
	entries map[mathSanitizeWidthKey]mathSanitizedSource
}

func mathSanitizeCachedWidth(src string, cfg mathInlineWidthConfig) mathSanitizedSource {
	if cfg.width <= 0 {
		cfg.width = 280
	}
	if cfg.baseSize <= 0 {
		cfg.baseSize = 14
	}
	key := mathSanitizeWidthKey{src: src, cfg: cfg}
	mathSanitizeWidthCache.mu.Lock()
	if s, ok := mathSanitizeWidthCache.entries[key]; ok {
		mathSanitizeWidthCache.mu.Unlock()
		return s
	}
	mathSanitizeWidthCache.mu.Unlock()
	s := mathSanitizeSourceWithConfig(src, cfg)
	if len(src) > 1<<20 {
		return s
	}
	mathSanitizeWidthCache.mu.Lock()
	if mathSanitizeWidthCache.entries == nil {
		mathSanitizeWidthCache.entries = make(map[mathSanitizeWidthKey]mathSanitizedSource)
	}
	if len(mathSanitizeWidthCache.entries) >= 64 {
		clear(mathSanitizeWidthCache.entries)
	}
	mathSanitizeWidthCache.entries[key] = s
	mathSanitizeWidthCache.mu.Unlock()
	return s
}

// mathDisplayToOriginal maps byte boundaries of a paper display source (the
// original with <mark> tags inserted) back to the original message source.
func mathDisplayToOriginal(display, original string) []int {
	if display == original {
		return nil
	}
	m := make([]int, len(display)+1)
	i, j := 0, 0
	for i < len(display) {
		m[i] = j
		if j < len(original) && display[i] == original[j] {
			i++
			j++
			continue
		}
		if strings.HasPrefix(display[i:], "<mark>") {
			for k := 0; k < len("<mark>") && i < len(display); k++ {
				i++
				m[i] = j
			}
			continue
		}
		if strings.HasPrefix(display[i:], "</mark>") {
			for k := 0; k < len("</mark>") && i < len(display); k++ {
				i++
				m[i] = j
			}
			continue
		}
		// Mismatched bytes (only possible for display-only contents) keep
		// the original offset stationary.
		i++
		m[i] = j
	}
	m[len(display)] = j
	return m
}

type mathCopyState struct {
	ready             bool
	original          string
	renderText        string
	sanitizedFor      string
	sanitized         mathSanitizedSource
	displayToOriginal []int
	streaming         bool
	ext               parser.Extensions
	family            string
	baseSize          float32
	headingSizes      [6]float32
	inlineCfg         mathInlineWidthConfig
	measureRequested  bool
	model             *mathCopyModel
	blockByID         map[uint64]int
}

func (s *mathCopyState) prepare(original, renderText string, streaming bool, options *markdown.Options, baseSize, width float32, displayMap []int) mathSanitizedSource {
	ext := parser.Default | parser.ExtDollarMath
	if options != nil && options.Extensions != 0 {
		ext = options.Extensions
	}
	family := markdownOptionFont(options)
	var headings [6]float32
	defaultHeading := [6]float32{1.6, 1.35, 1.15, 1, 0.95, 0.9}
	for i := range headings {
		em := defaultHeading[i]
		if options != nil && options.Theme != nil && options.Theme.Headings[i].Size > 0 {
			em = options.Theme.Headings[i].Size
		}
		headings[i] = baseSize * em
	}
	if baseSize <= 0 {
		baseSize = 14
		if options != nil && options.Theme != nil && options.Theme.FontSize > 0 {
			baseSize = options.Theme.FontSize
		}
		for i := range headings {
			headings[i] = baseSize * defaultHeading[i]
		}
	}
	cfg := mathInlineConfigFor(options, baseSize, width)
	if cfg.width <= 0 {
		cfg.width = 280
	}
	if s.ready && (s.original != original || s.streaming != streaming || s.ext != ext ||
		s.family != family || s.baseSize != baseSize || s.headingSizes != headings || s.inlineCfg != cfg) {
		s.model = nil
	}
	if !s.ready || s.sanitizedFor != renderText || s.inlineCfg != cfg {
		s.sanitized = mathSanitizeSourceWithConfig(renderText, cfg)
		s.sanitizedFor = renderText
		s.inlineCfg = cfg
		s.model = nil
	}
	s.ready = true
	s.original = original
	s.renderText = renderText
	s.displayToOriginal = displayMap
	s.streaming = streaming
	s.ext = ext
	s.family = family
	s.baseSize = baseSize
	s.headingSizes = headings
	if s.blockByID == nil {
		s.blockByID = map[uint64]int{}
	} else {
		clear(s.blockByID)
	}
	return s.sanitized
}

func (s *mathCopyState) wrapBlock(previous func(*ui.Context, *parser.Document, int) bool) func(*ui.Context, *parser.Document, int) bool {
	return func(c *ui.Context, doc *parser.Document, i int) bool {
		if previous != nil && previous(c, doc, i) {
			return true
		}
		s.probeBlock(c, doc, i)
		return false
	}
}

// probeBlock creates a zero-size child in the block's wrapper column so its
// deterministic element ID recovers the wrapper ID, from which the IDs of
// the paragraph elements built after it can be predicted and associated with
// their exact source block.
func (s *mathCopyState) probeBlock(c *ui.Context, doc *parser.Document, i int) {
	if i < 1 || i >= doc.Len() {
		return
	}
	b := doc.Block(i)
	if b.Kind == parser.Table {
		probe := ui.Box(c).Absolute().Size(0, 0).IgnoreInput(true)
		wrapperID := mathMixInv(probe.ID())
		if s.blockByID == nil {
			s.blockByID = map[uint64]int{}
		}
		const textKind uint64 = 1 << 56
		// The table is the wrapper's first child after the probe box: the
		// horizontal scroller, its grid column, then rows and cell boxes,
		// with each cell paragraph as the first text child of its box.
		scrollID := mathMix(wrapperID, 1)
		gridID := mathMix(scrollID, 0)
		rowIndex := uint64(0)
		for r := i + 1; r < b.Next; r = doc.Block(r).Next {
			row := doc.Block(r)
			if row.Kind != parser.TableRow {
				continue
			}
			rowID := mathMix(gridID, rowIndex)
			cellIndex := uint64(0)
			for cell := r + 1; cell < row.Next; cell = doc.Block(cell).Next {
				if doc.Block(cell).Kind != parser.TableCell {
					continue
				}
				cellBoxID := mathMix(rowID, cellIndex)
				s.blockByID[mathMix(cellBoxID, textKind)] = cell
				cellIndex++
			}
			rowIndex++
		}
		return
	}
	if b.Kind != parser.Paragraph && b.Kind != parser.Heading {
		return
	}
	if b.Kind == parser.Paragraph && mathImagesOnly(doc.Inlines(i)) {
		return
	}
	probe := ui.Box(c).Absolute().Size(0, 0).IgnoreInput(true)
	wrapperID := mathMixInv(probe.ID())
	if s.blockByID == nil {
		s.blockByID = map[uint64]int{}
	}
	const textKind uint64 = 1 << 56
	for child := uint64(0); child <= 12; child++ {
		id := mathMix(wrapperID, child+textKind)
		s.blockByID[id] = i
	}
}

func mathMix(a, b uint64) uint64 {
	h := a*0x9E3779B97F4A7C15 ^ (b + 0x632BE59BD9B4E019)
	h ^= h >> 30
	h *= 0xBF58476D1CE4E5B9
	h ^= h >> 27
	h *= 0x94D049BB133111EB
	h ^= h >> 31
	return h
}

func mathModInverse(a uint64) uint64 {
	x := uint64(1)
	for range 6 {
		x *= 2 - a*x
	}
	return x
}

func mathUndoXorShift(x uint64, shift uint) uint64 {
	for k := shift; k < 64; k *= 2 {
		x ^= x >> k
	}
	return x
}

func mathMixInv(h uint64) uint64 {
	h = mathUndoXorShift(h, 31)
	h *= mathModInverse(0x94D049BB133111EB)
	h = mathUndoXorShift(h, 27)
	h *= mathModInverse(0xBF58476D1CE4E5B9)
	h = mathUndoXorShift(h, 30)
	h ^= 0x632BE59BD9B4E019
	h *= mathModInverse(0x9E3779B97F4A7C15)
	return h
}

type mathCopyModel struct {
	blocks map[int]mathBlockModel
}

type mathBlockModel struct {
	display  []rune
	formulas []mathFormulaModel
}

type mathFormulaModel struct {
	start, end  int
	object      bool
	fullSource  string
	innerSource string
	innerRunes  []rune
}

func (f mathFormulaModel) selected(ovStart, ovEnd int, display []rune) string {
	if f.object {
		return f.fullSource
	}
	a, z := ovStart-f.start, ovEnd-f.start
	if a >= 0 && z <= len(f.innerRunes) && len(f.innerRunes) == f.end-f.start {
		return string(f.innerRunes[a:z])
	}
	if ovStart >= 0 && ovEnd <= len(display) && ovStart <= ovEnd {
		return string(display[ovStart:ovEnd])
	}
	return ""
}

func (s *mathCopyState) toOriginalByte(pos int) int {
	if pos < 0 {
		pos = 0
	}
	p := s.sanitized.origOffset(pos)
	if s.displayToOriginal != nil {
		if p < 0 {
			return 0
		}
		if p >= len(s.displayToOriginal) {
			return len(s.original)
		}
		return s.displayToOriginal[p]
	}
	if p > len(s.original) {
		return len(s.original)
	}
	return p
}

func (s *mathCopyState) originalSlice(start, end int) (string, bool) {
	if start < 0 || end < start || end > len(s.sanitized.text) {
		return "", false
	}
	a, z := s.toOriginalByte(start), s.toOriginalByte(end)
	if z < a || z > len(s.original) {
		return "", false
	}
	return s.original[a:z], true
}

func mathImagesOnly(in []parser.Inline) bool {
	n := 0
	for k := 0; k < len(in); k = in[k].Next {
		switch in[k].Kind {
		case parser.Image:
			n++
		case parser.SoftBreak, parser.LineBreak:
		case parser.Text:
			if strings.TrimSpace(in[k].Text) != "" {
				return false
			}
		default:
			return false
		}
	}
	return n > 0
}

func mathInlineHTML(tag string, stack *[]string) (string, bool) {
	t := strings.ToLower(strings.Trim(tag, "<>/ \t\n"))
	if i := strings.IndexAny(t, " \t\n"); i >= 0 {
		t = t[:i]
	}
	closing := strings.HasPrefix(tag, "</")
	switch t {
	case "br":
		return "\n", true
	case "b", "strong", "i", "em", "u", "ins", "s", "del", "strike", "code", "kbd", "samp", "mark", "sub", "sup", "small":
	default:
		return "", false
	}
	if closing {
		for i := len(*stack) - 1; i >= 0; i-- {
			if (*stack)[i] == t {
				*stack = append((*stack)[:i], (*stack)[i+1:]...)
				break
			}
		}
	} else if !strings.HasSuffix(tag, "/>") {
		*stack = append(*stack, t)
	}
	return "", true
}

func mathHTMLSub(stack []string) bool {
	for _, tag := range stack {
		if tag == "sub" || tag == "sup" || tag == "small" {
			return true
		}
	}
	return false
}

func mathInlineObjectOK(tex string, size float32, family string) bool {
	box, ok := mathLayoutCached(tex, size, family, false)
	return ok && box.w > 0 && box.h+box.d > 0
}

func mathDelimiterInner(raw string) (int, int) {
	z := len(raw)
	switch {
	case z >= 4 && strings.HasPrefix(raw, "$$") && strings.HasSuffix(raw, "$$"):
		return 2, z - 2
	case z >= 4 && strings.HasPrefix(raw, `\(`) && strings.HasSuffix(raw, `\)`):
		return 2, z - 2
	case z >= 4 && strings.HasPrefix(raw, `\[`) && strings.HasSuffix(raw, `\]`):
		return 2, z - 2
	case z >= 2 && raw[0] == '$' && raw[z-1] == '$':
		return 1, z - 1
	case z >= 1 && raw[0] == '$':
		return 1, z
	}
	return 0, z
}

func (s *mathCopyState) formulaSources(doc *parser.Document, n *parser.Inline) (string, string) {
	full := ""
	inner := ""
	if n.Start >= 0 && n.End >= n.Start && n.End <= len(s.sanitized.text) {
		raw := s.sanitized.text[n.Start:n.End]
		if text, ok := s.originalSlice(n.Start, n.End); ok {
			full = text
		} else {
			full = raw
		}
		a, z := mathDelimiterInner(raw)
		if text, ok := s.originalSlice(n.Start+a, n.Start+z); ok {
			inner = text
		} else {
			inner = raw[a:z]
		}
	} else {
		raw := n.Text
		full = raw
		a, z := mathDelimiterInner(raw)
		inner = raw[a:z]
	}
	return full, inner
}

func (s *mathCopyState) flattenMathBlock(doc *parser.Document, i int, notes map[string]int) mathBlockModel {
	in := doc.Inlines(i)
	b := doc.Block(i)
	baseSize := float32(0)
	if b.Kind == parser.Heading && b.Level >= 1 && b.Level <= 6 {
		baseSize = s.headingSizes[b.Level-1]
	}
	var out mathBlockModel
	var html []string
	appendText := func(text string) {
		if text != "" {
			out.display = append(out.display, []rune(text)...)
		}
	}
	var walk func(from, to int)
	walk = func(from, to int) {
		for k := from; k < to; {
			if k >= len(in) {
				break
			}
			n := &in[k]
			next := n.Next
			if next <= k {
				next = k + 1
			}
			if next > len(in) {
				next = len(in)
			}
			switch n.Kind {
			case parser.Text, parser.Mention, parser.Reference, parser.Code:
				appendText(n.Text)
			case parser.SoftBreak:
				appendText(" ")
			case parser.LineBreak:
				appendText("\n")
			case parser.Emphasis, parser.Strong, parser.Strikethrough, parser.Link:
				walk(k+1, next)
			case parser.Image:
				alt := ""
				if k+1 < next {
					alt = parser.PlainText(in[k+1 : next])
				}
				if alt == "" {
					alt = "image"
				}
				appendText("[" + alt + "]")
			case parser.HTML:
				if text, ok := mathInlineHTML(n.Text, &html); ok {
					appendText(text)
				} else {
					appendText(n.Text)
				}
			case parser.Math:
				size := s.baseSize
				if baseSize != 0 {
					size = baseSize
				}
				if mathHTMLSub(html) {
					size *= 0.75
				}
				full, inner := s.formulaSources(doc, n)
				start := len(out.display)
				object := mathInlineObjectOK(n.Text, size, s.family)
				if object {
					out.display = append(out.display, '￼')
					out.formulas = append(out.formulas, mathFormulaModel{
						start: start, end: start + 1, object: true,
						fullSource: full, innerSource: inner, innerRunes: []rune(inner),
					})
				} else {
					appendText(n.Text)
					end := len(out.display)
					out.formulas = append(out.formulas, mathFormulaModel{
						start: start, end: end, object: false,
						fullSource: full, innerSource: inner, innerRunes: []rune(inner),
					})
				}
			case parser.FootnoteRef:
				label := n.Text
				if num := notes[parser.NormalizeLabel(label)]; num > 0 {
					label = fmt.Sprintf("%d", num)
				}
				appendText("[" + label + "]")
			}
			k = next
		}
	}
	walk(0, len(in))
	return out
}

func (s *mathCopyState) ensureModel() *mathCopyModel {
	if s.model != nil {
		return s.model
	}
	model := &mathCopyModel{blocks: map[int]mathBlockModel{}}
	ext := s.ext
	if ext == 0 {
		ext = parser.Default | parser.ExtDollarMath
	}
	doc := parser.New(ext)
	doc.SetStreaming(s.streaming)
	doc.Set(s.sanitized.text)
	notes := map[string]int{}
	num := 0
	for i := 1; i < doc.Len(); i++ {
		if b := doc.Block(i); b.Kind == parser.FootnoteDefinition {
			key := parser.NormalizeLabel(b.Label())
			if _, ok := notes[key]; !ok {
				num++
				notes[key] = num
			}
		}
	}
	for i := 1; i < doc.Len(); i++ {
		switch doc.Block(i).Kind {
		case parser.Paragraph, parser.Heading:
			if mathImagesOnly(doc.Inlines(i)) {
				continue
			}
			model.blocks[i] = s.flattenMathBlock(doc, i, notes)
		case parser.TableCell:
			model.blocks[i] = s.flattenMathBlock(doc, i, notes)
		}
	}
	s.model = model
	return model
}

func normalizeMathCopyText(in []rune) ([]rune, []int) {
	boundary := make([]int, len(in)+1)
	out := make([]rune, 0, len(in))
	ri := 0
	for ri < len(in) {
		boundary[ri] = len(out)
		if in[ri] == '￼' && ri+1 < len(in) && in[ri+1] == '⁠' {
			ri += 2
			boundary[ri-1] = len(out)
			boundary[ri] = len(out)
			continue
		}
		out = append(out, in[ri])
		ri++
		boundary[ri] = len(out)
	}
	boundary[len(in)] = len(out)
	return out, boundary
}

func (s *mathCopyState) reconstructPart(model *mathCopyModel, p ui.SelectedText) (string, bool) {
	if s.blockByID == nil {
		return "", false
	}
	blockIndex, ok := s.blockByID[p.ID]
	if !ok {
		return "", false
	}
	block, ok := model.blocks[blockIndex]
	if !ok {
		return "", false
	}
	runes := []rune(p.Text)
	norm, boundary := normalizeMathCopyText(runes)
	if len(norm) != len(block.display) {
		return "", false
	}
	for i := range norm {
		if norm[i] != block.display[i] {
			return "", false
		}
	}
	start, end := p.Start, p.End
	if start < 0 {
		start = 0
	}
	if end > len(runes) {
		end = len(runes)
	}
	if start >= end {
		return "", true
	}
	ns, ne := boundary[start], boundary[end]
	if ns >= ne {
		return "", true
	}
	var out strings.Builder
	cursor := ns
	for _, f := range block.formulas {
		if f.end <= cursor {
			continue
		}
		if f.start >= ne {
			break
		}
		if f.start > cursor {
			plainEnd := min(f.start, ne)
			if cursor < plainEnd {
				out.WriteString(string(block.display[cursor:plainEnd]))
			}
			cursor = plainEnd
		}
		if cursor >= ne {
			break
		}
		ovStart, ovEnd := max(cursor, f.start), min(ne, f.end)
		if ovStart < ovEnd {
			if f.object {
				out.WriteString(f.fullSource)
			} else {
				out.WriteString(f.selected(ovStart, ovEnd, block.display))
			}
		}
		cursor = max(cursor, min(f.end, ne))
		if cursor >= ne {
			break
		}
	}
	if cursor < ne {
		out.WriteString(string(block.display[cursor:ne]))
	}
	return out.String(), true
}

func (s *mathCopyState) selectionText(parts []ui.SelectedText) string {
	needMath := false
	for _, p := range parts {
		if strings.ContainsRune(p.Text, '￼') {
			needMath = true
			break
		}
	}
	var model *mathCopyModel
	if needMath {
		model = s.ensureModel()
	}
	var b strings.Builder
	for _, p := range parts {
		text := ""
		if model != nil {
			if got, ok := s.reconstructPart(model, p); ok {
				text = got
			} else {
				text = selectionText([]ui.SelectedText{p})
			}
		} else {
			text = selectionText([]ui.SelectedText{p})
		}
		if text == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(text)
	}
	return b.String()
}
