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

// inputEmpty reports whether the input line on screen holds no text. screen
// comes from rex.Client.Screen. The line is empty when the cursor sits right
// after the prompt glyph, the rest of that row is blank or a placeholder hint
// and the row below holds no typed text either. A screen with the cursor
// anywhere else counts as not empty. That covers a draft of several lines, a
// cursor moved back into the text, a shell-mode prompt and a dialog.
func inputEmpty(screen string) bool {
	m := cursorRE.FindStringSubmatch(screen)
	if m == nil {
		return false
	}
	rows := cells(screen[:len(screen)-len(m[0])])
	row, _ := strconv.Atoi(m[1])
	col, _ := strconv.Atoi(m[2])
	if row < 1 || row > len(rows) {
		return false
	}
	line := rows[row-1]
	glyph := slices.IndexFunc(line, func(c cell) bool { return !blank(c.r) })
	// The glyph is in column glyph+1 and a space follows it.
	if glyph < 0 || !strings.ContainsRune(promptGlyphs, line[glyph].r) || col != glyph+3 || hasTyped(line[glyph+1:]) {
		return false
	}
	return row == len(rows) || !hasTyped(rows[row])
}

func hasTyped(line []cell) bool {
	return slices.ContainsFunc(line, func(c cell) bool { return c.typed && !blank(c.r) })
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
