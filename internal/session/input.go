package session

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// promptGlyphs are the marks in front of the input line. Claude draws ❯ and
// Codex draws ›.
const promptGlyphs = "❯›"

var (
	cursorRE = regexp.MustCompile(`\x1b\[(\d+);(\d+)H\n?$`)
	csiRE    = regexp.MustCompile(`^\x1b\[([0-9;?]*)([@-~])`)
)

// cell is one character on the screen. typed is true when it has the default
// color and is not faint. Both CLIs draw their placeholder hint faint or in a
// color of its own, and the text the user types in the default color.
type cell struct {
	r     rune
	typed bool
}

// pastedRE matches what Codex shows in place of a long paste, once the
// spaces are removed.
var pastedRE = regexp.MustCompile(`\[PastedContent\d+chars\]$`)

// inputBox is the input box of a CLI as the screen shows it.
type inputBox struct {
	// rows holds the cells after the prompt glyph on its row, then every
	// row of the box below it.
	rows [][]cell
	// cursorAtStart is true when the cursor sits right after the glyph and
	// the space that follows it.
	cursorAtStart bool
}

// findInputBox finds the input box that holds the cursor. screen comes from
// rex.Client.Screen. The box starts at the nearest row at or above the cursor
// that starts with a prompt glyph. It ends above the first row that starts
// with colored or faint text, which is the rule line under the box or the
// footer of the CLI. Blank rows in between belong to the box. It reports
// false when the screen has no such box.
func findInputBox(screen string) (inputBox, bool) {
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
		line := rows[top]
		glyph = firstDrawn(line)
		if glyph >= 0 && strings.ContainsRune(promptGlyphs, line[glyph].r) {
			break
		}
		if glyph >= 0 && !line[glyph].typed {
			return inputBox{}, false
		}
	}
	if top < 0 {
		return inputBox{}, false
	}
	// The glyph is in column glyph+1 and a space follows it.
	b := inputBox{rows: [][]cell{rows[top][glyph+1:]}, cursorAtStart: top == row-1 && col == glyph+3}
	for _, line := range rows[top+1:] {
		if first := firstDrawn(line); first >= 0 && !line[first].typed {
			return b, true
		}
		b.rows = append(b.rows, line)
	}
	return inputBox{}, false
}

// inputEmpty reports whether the input box on screen holds no text. That is
// so when the cursor sits right after the prompt glyph and the box holds
// nothing but a placeholder hint. Everything else counts as not empty, like
// a draft, a shell-mode prompt, a dialog or a screen with no box.
func inputEmpty(screen string) bool {
	b, ok := findInputBox(screen)
	return ok && b.cursorAtStart && !slices.ContainsFunc(b.rows, func(line []cell) bool {
		return slices.ContainsFunc(line, func(c cell) bool { return c.typed && !blank(c.r) })
	})
}

// inputHolds reports whether the input box on screen shows typed and nothing
// else. typed is the text as Send wrote it, with the markers of a bracketed
// paste. Spaces and line breaks are left out of the comparison, because the
// CLI wraps long lines. A long paste may show as the note Codex puts in its
// place.
func inputHolds(screen, typed string) bool {
	b, ok := findInputBox(screen)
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
	if got == withoutSpace(strings.NewReplacer(pasteStart, "", pasteEnd, "").Replace(typed)) {
		return true
	}
	before, _, pasted := strings.Cut(typed, pasteStart)
	return pasted && pastedRE.MatchString(got) && strings.TrimSuffix(got, pastedRE.FindString(got)) == withoutSpace(before)
}

func withoutSpace(s string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(s, "\u00a0", " ")), "")
}

// firstDrawn returns the index of the first cell of line that draws
// something, or -1 for a blank line.
func firstDrawn(line []cell) int {
	return slices.IndexFunc(line, func(c cell) bool { return !blank(c.r) })
}

// blank reports whether r draws nothing. Claude puts a no-break space after
// its glyph.
func blank(r rune) bool {
	return r == ' ' || r == '\u00a0'
}

// cells turns escape sequences into the rows of characters they draw. It
// follows the SGR codes for faint and the foreground color and turns a cursor
// move to the right into spaces. It counts every character as one column.
func cells(screen string) [][]cell {
	rows := [][]cell{nil}
	faint, colored := false, false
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
				faint, colored = sgr(m[1], faint, colored)
			case "C":
				n, err := strconv.Atoi(m[1])
				if err != nil {
					n = 1
				}
				for range n {
					rows[len(rows)-1] = append(rows[len(rows)-1], cell{r: ' '})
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
			rows[len(rows)-1] = append(rows[len(rows)-1], cell{r: r, typed: !faint && !colored})
		}
	}
	return rows
}

// sgr applies the parameters of one SGR sequence to the faint and colored
// flags and returns them.
func sgr(params string, faint, colored bool) (bool, bool) {
	codes := strings.Split(params, ";")
	for i := 0; i < len(codes); i++ {
		n, _ := strconv.Atoi(codes[i])
		switch {
		case n == 0:
			faint, colored = false, false
		case n == 2:
			faint = true
		case n == 22:
			faint = false
		case n == 39:
			colored = false
		case n >= 30 && n <= 37, n >= 90 && n <= 97:
			colored = true
		}
		// 38, 48 and 58 carry their color as more parameters, 5;N or 2;R;G;B.
		if n == 38 || n == 48 || n == 58 {
			colored = colored || n == 38
			if i+1 < len(codes) && codes[i+1] == "5" {
				i += 2
			} else if i+1 < len(codes) && codes[i+1] == "2" {
				i += 4
			}
		}
	}
	return faint, colored
}
