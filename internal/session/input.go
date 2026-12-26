package session

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// promptGlyphs are the marks in front of the input line. Claude draws ❯ and
// Codex draws ›.
const promptGlyphs = "❯›"

var (
	cursorRE = regexp.MustCompile(`\x1b\[(\d+);(\d+)H\n?$`)
	csiRE    = regexp.MustCompile(`^\x1b\[([0-9;?]*)([@-~])`)
)

// cell is one character on the screen with its style. fg and bg are the SGR
// parameters of the colors, empty for the default color.
type cell struct {
	r      rune
	fg, bg string
	faint  bool
}

// inputBox is the input box of a CLI as the screen shows it.
type inputBox struct {
	// rows holds the cells after the prompt glyph on its row, then every
	// row of the box below it.
	rows [][]cell
	// glyph is the cell of the prompt glyph.
	glyph cell
	// cursorAtStart is true when the cursor sits right after the glyph and
	// the space that follows it.
	cursorAtStart bool
}

// findInputBox finds the input box that holds the cursor. screen comes from
// rex.Client.Screen. The box starts at the nearest row at or above the cursor
// that starts with a prompt glyph. It ends above the rule line under it. A
// Codex box without a rule ends where its background ends, or else above the
// footer, the first row that starts with colored or faint text. Blank rows in
// between belong to the box. It reports false when the screen has no box
// that holds the cursor.
func findInputBox(screen string, provider Provider) (inputBox, bool) {
	m := cursorRE.FindStringSubmatch(screen)
	if m == nil {
		return inputBox{}, false
	}
	rows := cells(screen[:len(screen)-len(m[0])])
	row, _ := strconv.Atoi(m[1])
	col, _ := strconv.Atoi(m[2])
	if row < 1 || row > len(rows) {
		return inputBox{}, false
	}
	top, glyph := row-1, -1
	for ; top >= 0; top-- {
		glyph = firstDrawn(rows[top])
		if glyph >= 0 && strings.ContainsRune(promptGlyphs, rows[top][glyph].r) {
			break
		}
	}
	if top < 0 {
		return inputBox{}, false
	}
	// The glyph is in column glyph+1 and a space follows it.
	b := inputBox{rows: [][]cell{rows[top][glyph+1:]}, glyph: rows[top][glyph], cursorAtStart: top == row-1 && col == glyph+3}
	for i, line := range rows[top+1:] {
		if b.endsAt(line, provider) {
			return b, top+1+i >= row
		}
		b.rows = append(b.rows, line)
	}
	return inputBox{}, false
}

// endsAt reports whether line is the first row below the box.
func (b inputBox) endsAt(line []cell, provider Provider) bool {
	first := firstDrawn(line)
	switch {
	case first >= 0 && line[first].r == '─':
		return true
	case provider == Claude:
		// Claude always draws a rule under its box.
		return false
	case b.glyph.bg != "":
		return len(line) == 0 || line[0].bg != b.glyph.bg
	}
	return first >= 0 && (line[first].fg != "" || line[first].faint)
}

// hint reports whether c belongs to the placeholder hint of an empty box.
// Codex draws its hint faint. One Codex theme draws typed text in a color,
// so color says nothing there. Claude draws its hint grey. It draws typed
// text in the default color, and some words like ultrathink in bright colors.
func hint(c cell, provider Provider) bool {
	return c.faint || provider == Claude && grey(c.fg)
}

// grey reports whether the SGR color fg is a grey with no hue.
func grey(fg string) bool {
	p := strings.Split(fg, ";")
	switch {
	case len(p) == 5 && p[1] == "2":
		return p[2] == p[3] && p[3] == p[4]
	case len(p) == 3 && p[1] == "5":
		n, _ := strconv.Atoi(p[2])
		return n == 8 || n >= 232
	}
	return fg == "90"
}

// inputEmpty reports whether the input box on screen holds no text. That is
// so when the cursor sits right after the prompt glyph and the box holds
// nothing but the placeholder hint of provider. Everything else counts as not
// empty, like a draft, a shell-mode prompt, a dialog or a screen with no box.
func inputEmpty(screen string, provider Provider) bool {
	b, ok := findInputBox(screen, provider)
	return ok && b.cursorAtStart && !slices.ContainsFunc(b.rows, func(line []cell) bool {
		return slices.ContainsFunc(line, func(c cell) bool { return !blank(c.r) && !hint(c, provider) })
	})
}

// inputHolds reports whether the input box on screen shows typed and nothing
// else. typed is the text as Send wrote it, with the markers of a bracketed
// paste. Spaces and line breaks are left out of the comparison, because the
// CLI wraps long lines. A long paste may show as the note Codex puts in its
// place, which has to give the right length.
func inputHolds(screen string, provider Provider, typed string) bool {
	b, ok := findInputBox(screen, provider)
	if !ok {
		return false
	}
	var shown strings.Builder
	for _, line := range b.rows {
		for _, c := range line {
			if !blank(c.r) {
				shown.WriteRune(c.r)
			}
		}
	}
	got := shown.String()
	want := withoutSpace(strings.NewReplacer(pasteStart, "", pasteEnd, "").Replace(typed))
	// Codex scrolls a text taller than its box and puts ↑ at the end of
	// the top row. The box then shows the end of the text.
	if lastDrawn(b.rows[0]) == '↑' {
		got = strings.Replace(got, "↑", "", 1)
		return got != "" && strings.HasSuffix(want, got)
	}
	if got == want {
		return true
	}
	// Codex shows a long paste as a note with its length. Typed text that
	// comes in fast enough counts as a paste too, the tag included.
	before, body, pasted := strings.Cut(typed, pasteStart)
	if !pasted {
		before, body = "", typed
	}
	body = strings.TrimSuffix(body, pasteEnd)
	return got == withoutSpace(before)+fmt.Sprintf("[PastedContent%dchars]", utf8.RuneCountInString(body))
}

func withoutSpace(s string) string {
	return strings.Join(strings.Fields(s), "")
}

// firstDrawn returns the index of the first cell of line that draws
// something, or -1 for a blank line.
func firstDrawn(line []cell) int {
	return slices.IndexFunc(line, func(c cell) bool { return !blank(c.r) })
}

// lastDrawn returns the last character of line that draws something, or 0
// for a blank line.
func lastDrawn(line []cell) rune {
	for i := len(line) - 1; i >= 0; i-- {
		if !blank(line[i].r) {
			return line[i].r
		}
	}
	return 0
}

// blank reports whether r draws nothing. Claude puts a no-break space after
// its glyph.
func blank(r rune) bool {
	return unicode.IsSpace(r)
}

// cells turns escape sequences into the rows of characters they draw. It
// follows the SGR codes for faint and the colors and turns a cursor move to
// the right into spaces. It counts every character as one column.
func cells(screen string) [][]cell {
	rows := [][]cell{nil}
	var style cell
	add := func(r rune) {
		c := style
		c.r = r
		rows[len(rows)-1] = append(rows[len(rows)-1], c)
	}
	for screen != "" {
		if screen[0] == '\x1b' {
			m := csiRE.FindStringSubmatch(screen)
			if m == nil {
				// Not a CSI sequence. Skip the escape and the byte after it.
				screen = screen[min(2, len(screen)):]
				continue
			}
			screen = screen[len(m[0]):]
			switch m[2] {
			case "m":
				style = sgr(m[1], style)
			case "C":
				n, err := strconv.Atoi(m[1])
				if err != nil {
					n = 1
				}
				for range n {
					add(' ')
				}
			}
			continue
		}
		r, size := utf8.DecodeRuneInString(screen)
		screen = screen[size:]
		switch r {
		case '\r':
		case '\n':
			rows = append(rows, nil)
		default:
			add(r)
		}
	}
	return rows
}

// sgr applies the parameters of one SGR sequence to style and returns it.
func sgr(params string, style cell) cell {
	codes := strings.Split(params, ";")
	for i := 0; i < len(codes); i++ {
		n, _ := strconv.Atoi(codes[i])
		switch {
		case n == 0:
			style = cell{}
		case n == 2:
			style.faint = true
		case n == 22:
			style.faint = false
		case n == 39:
			style.fg = ""
		case n == 49:
			style.bg = ""
		case n >= 30 && n <= 37, n >= 90 && n <= 97:
			style.fg = codes[i]
		case n >= 40 && n <= 47, n >= 100 && n <= 107:
			style.bg = codes[i]
		case n == 38 || n == 48 || n == 58:
			// These carry their color as more parameters, 5;N or 2;R;G;B.
			end := i + 1
			if i+1 < len(codes) && codes[i+1] == "5" {
				end = i + 3
			} else if i+1 < len(codes) && codes[i+1] == "2" {
				end = i + 5
			}
			color := strings.Join(codes[i:min(end, len(codes))], ";")
			if n == 38 {
				style.fg = color
			} else if n == 48 {
				style.bg = color
			}
			i = end - 1
		}
	}
	return style
}
