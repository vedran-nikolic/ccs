// Copyright 2026 Proxi projekt d.o.o.
// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"fmt"
	"image/color"
	"path/filepath"
	"strings"
	"sync"
	"unicode"

	"charm.land/lipgloss/v2"
	"github.com/alecthomas/chroma/v2"
	"github.com/alecthomas/chroma/v2/lexers"
	chromastyles "github.com/alecthomas/chroma/v2/styles"
	"github.com/charmbracelet/x/ansi"
)

// Diffs are drawn the way VS Code and Claude Code draw them: the code keeps
// its syntax colours, changed lines are shaded, and where a removed line and
// the added line that replaces it are alike, the words that changed get a
// stronger shade.

// codeLine is a line of code ready to draw: its text, a syntax colour for
// each rune (nil for the terminal's own), and which runes changed.
type codeLine struct {
	sign  byte // ' ', '+' or '-'
	num   int
	text  []rune
	fg    []color.Color
	moved []bool // changed against the line it replaces
}

// codeLines prepares a hunk: syntax colours from the old and the new side of
// it, each read as a whole so a comment or string over several lines comes
// out right, and the changed words of lines that replace each other.
func (v *tview) codeLines(path string, h hunk) []codeLine {
	var lines []codeLine
	oldN, newN := h.OldStart, h.NewStart
	for _, l := range h.Lines {
		sign, text := byte(' '), l
		if l != "" && strings.ContainsAny(l[:1], " +-\\") {
			sign, text = l[0], l[1:]
		}
		var num int
		switch sign {
		case '\\': // "\ No newline at end of file"
			continue
		case '+':
			num = newN
			newN++
		case '-':
			num = oldN
			oldN++
		default:
			num = newN
			oldN++
			newN++
		}
		lines = append(lines, codeLine{sign: sign, num: num, text: []rune(clean(text))})
	}

	// syntax: the old side is context and removed lines, the new side context
	// and added ones
	var oldText, newText []string
	for _, l := range lines {
		if l.sign != '+' {
			oldText = append(oldText, string(l.text))
		}
		if l.sign != '-' {
			newText = append(newText, string(l.text))
		}
	}
	oldFg, newFg := v.syntax(path, oldText), v.syntax(path, newText)
	oi, ni := 0, 0
	for i := range lines {
		switch lines[i].sign {
		case '-':
			lines[i].fg = pick(oldFg, oi)
			oi++
		case '+':
			lines[i].fg = pick(newFg, ni)
			ni++
		default:
			lines[i].fg = pick(newFg, ni)
			oi++
			ni++
		}
	}

	// changed words: removed lines followed by added ones are paired in order
	for i := 0; i < len(lines); {
		if lines[i].sign != '-' {
			i++
			continue
		}
		del := i
		for i < len(lines) && lines[i].sign == '-' {
			i++
		}
		add := i
		for i < len(lines) && lines[i].sign == '+' {
			i++
		}
		for k := 0; del+k < add && add+k < i; k++ {
			a, b := &lines[del+k], &lines[add+k]
			a.moved, b.moved = changedRunes(a.text, b.text)
		}
	}
	return lines
}

func pick(fg [][]color.Color, i int) []color.Color {
	if i < len(fg) {
		return fg[i]
	}
	return nil
}

// syntax colours each rune of the lines as code in the language of path, or
// returns nil when there is no lexer for it.
func (v *tview) syntax(path string, lines []string) [][]color.Color {
	text := strings.Join(lines, "\n")
	if len(text) > 256<<10 { // regular expressions on megabytes: not worth the wait
		return nil
	}
	lexer := lexerFor(path)
	if lexer == nil {
		return nil
	}
	it, err := lexer.Tokenise(nil, text)
	if err != nil {
		return nil
	}
	style := v.chroma
	plain := style.Get(chroma.Text).Colour
	out := make([][]color.Color, 1, len(lines))
	for t := it(); t != chroma.EOF; t = it() {
		var c color.Color
		if e := style.Get(t.Type); e.Colour.IsSet() && e.Colour != plain {
			c = lipgloss.Color(e.Colour.String())
		}
		for _, r := range t.Value {
			if r == '\n' {
				out = append(out, nil)
				continue
			}
			out[len(out)-1] = append(out[len(out)-1], c)
		}
	}
	return out
}

// lexers.Match tries every language's file patterns in turn, which takes
// longer than drawing the diff, so the answer is kept per extension (per name
// for files without one, such as Makefile).
var lexerCache sync.Map

func lexerFor(path string) chroma.Lexer {
	name := filepath.Base(path)
	key := name
	if ext := filepath.Ext(name); ext != "" && ext != name {
		key, name = ext, "x"+ext
	}
	if l, ok := lexerCache.Load(key); ok {
		lexer, _ := l.(chroma.Lexer)
		return lexer
	}
	lexer := lexers.Match(name)
	if lexer != nil {
		lexer = chroma.Coalesce(lexer)
	}
	lexerCache.Store(key, lexer)
	return lexer
}

func chromaStyle(dark bool) *chroma.Style {
	name := "github"
	if dark {
		name = "github-dark"
	}
	return chromastyles.Get(name)
}

// changedRunes compares two versions of a line word by word and marks in
// each the runes outside what they share. Lines too unlike to be one edited
// line get no marks: the shade of the whole line says enough.
func changedRunes(a, b []rune) (ma, mb []bool) {
	ta, tb := words(a), words(b)
	eq := func(i, j int) bool { return string(a[ta[i][0]:ta[i][1]]) == string(b[tb[j][0]:tb[j][1]]) }
	// The words both lines start and end with are kept apart first, as diff
	// tools do: otherwise a word repeated near the end, such as a closing
	// bracket, can be matched to the wrong copy.
	pre := 0
	for pre < len(ta) && pre < len(tb) && eq(pre, pre) {
		pre++
	}
	suf := 0
	for suf < len(ta)-pre && suf < len(tb)-pre && eq(len(ta)-1-suf, len(tb)-1-suf) {
		suf++
	}
	ma, mb = make([]bool, len(a)), make([]bool, len(b))
	same := 0
	for _, w := range append(ta[:pre:pre], ta[len(ta)-suf:]...) {
		if strings.TrimSpace(string(a[w[0]:w[1]])) != "" {
			same += w[1] - w[0]
		}
	}
	ta, tb = ta[pre:len(ta)-suf], tb[pre:len(tb)-suf]
	if len(ta)*len(tb) > 250_000 {
		return nil, nil
	}
	// longest common subsequence of words
	lcs := make([][]int32, len(ta)+1)
	for i := range lcs {
		lcs[i] = make([]int32, len(tb)+1)
	}
	for i := len(ta) - 1; i >= 0; i-- {
		for j := len(tb) - 1; j >= 0; j-- {
			if string(a[ta[i][0]:ta[i][1]]) == string(b[tb[j][0]:tb[j][1]]) {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	for _, w := range ta {
		markRange(ma, w, true)
	}
	for _, w := range tb {
		markRange(mb, w, true)
	}
	for i, j := 0, 0; i < len(ta) && j < len(tb); {
		switch {
		case string(a[ta[i][0]:ta[i][1]]) == string(b[tb[j][0]:tb[j][1]]):
			markRange(ma, ta[i], false)
			markRange(mb, tb[j], false)
			if strings.TrimSpace(string(a[ta[i][0]:ta[i][1]])) != "" {
				same += ta[i][1] - ta[i][0]
			}
			i++
			j++
		case lcs[i+1][j] >= lcs[i][j+1]:
			i++
		default:
			j++
		}
	}
	if longest := max(nonSpace(a), nonSpace(b)); longest == 0 || same*10 < longest*4 {
		return nil, nil // under 40% in common: a different line, not an edited one
	}
	return ma, mb
}

func markRange(m []bool, r [2]int, to bool) {
	for i := r[0]; i < r[1]; i++ {
		m[i] = to
	}
}

func nonSpace(r []rune) int {
	n := 0
	for _, c := range r {
		if !unicode.IsSpace(c) {
			n++
		}
	}
	return n
}

// words splits a line into words, runs of space, and single other characters,
// as rune ranges.
func words(r []rune) [][2]int {
	var out [][2]int
	word := func(c rune) bool { return c == '_' || unicode.IsLetter(c) || unicode.IsDigit(c) }
	for i := 0; i < len(r); {
		j := i + 1
		switch {
		case word(r[i]):
			for j < len(r) && word(r[j]) {
				j++
			}
		case unicode.IsSpace(r[i]):
			for j < len(r) && unicode.IsSpace(r[j]) {
				j++
			}
		}
		out = append(out, [2]int{i, j})
		i = j
	}
	return out
}

// drawCode draws a line of code after a number column nw wide and lead (its
// sign in a diff), wrapped at width w: the shade of its kind of line behind
// it, a stronger one behind changed words, the syntax colours in front.
func (v *tview) drawCode(l codeLine, nw, w int, lead string) []string {
	var bg, strong color.Color
	switch l.sign {
	case '+':
		bg, strong = v.addBg, v.addWord
	case '-':
		bg, strong = v.delBg, v.delWord
	}
	textW := max(w-ansi.StringWidth(lead), 10)

	var rows []string
	start := 0
	first := true
	for first || start < len(l.text) {
		// as many runes as fit in textW columns
		end, cells := start, 0
		for end < len(l.text) {
			cw := max(ansi.StringWidth(string(l.text[end])), 1)
			if cells+cw > textW {
				break
			}
			cells += cw
			end++
		}
		if end < len(l.text) { // break after a space in the second half of the row, if any
			for k := end - 1; k > start+(end-start)/2; k-- {
				if l.text[k] == ' ' {
					end = k + 1
					break
				}
			}
			cells = ansi.StringWidth(string(l.text[start:end]))
		}
		if end == start && end < len(l.text) {
			end++ // a character wider than the room: it goes on its own row
			cells = ansi.StringWidth(string(l.text[start:end]))
		}
		var b strings.Builder
		num, sign := strings.Repeat(" ", nw), strings.Repeat(" ", len(lead))
		if first {
			num, sign = fmt.Sprintf("%*d", nw, l.num), lead
		}
		b.WriteString(dimStyle.Render(num) + " ")
		base := lipgloss.NewStyle()
		if bg != nil {
			base = base.Background(bg)
		}
		b.WriteString(base.Render(sign))
		for i := start; i < end; {
			j := i + 1
			for j < end && sameLook(l, i, j) {
				j++
			}
			st := base
			if l.moved != nil && l.moved[i] && strong != nil {
				st = st.Background(strong)
			}
			if i < len(l.fg) && l.fg[i] != nil {
				st = st.Foreground(l.fg[i])
			}
			b.WriteString(st.Render(string(l.text[i:j])))
			i = j
		}
		if bg != nil { // the shade runs to the edge
			b.WriteString(base.Render(strings.Repeat(" ", max(textW-cells, 0))))
		}
		rows = append(rows, b.String())
		start, first = end, false
	}
	return rows
}

func sameLook(l codeLine, i, j int) bool {
	var fi, fj color.Color
	if i < len(l.fg) {
		fi = l.fg[i]
	}
	if j < len(l.fg) {
		fj = l.fg[j]
	}
	mi := l.moved != nil && l.moved[i]
	mj := l.moved != nil && l.moved[j]
	return fi == fj && mi == mj
}
