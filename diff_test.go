// Copyright 2026 Proxi projekt d.o.o.
// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

// marked is the text of the runes marked as changed, runs joined by "|".
func marked(r []rune, m []bool) string {
	var runs []string
	cur := ""
	for i, c := range r {
		if m != nil && m[i] {
			cur += string(c)
		} else if cur != "" {
			runs, cur = append(runs, cur), ""
		}
	}
	if cur != "" {
		runs = append(runs, cur)
	}
	return strings.Join(runs, "|")
}

func TestChangedRunes(t *testing.T) {
	for _, tc := range []struct{ a, b, wantA, wantB string }{
		{`return p.client.Refund(ctx, o.ChargeID)`, `return p.client.Refund(ctx, o.CaptureID)`, "ChargeID", "CaptureID"},
		{`log.Printf("placing order %s", o.ID)`, `log.Printf("placing order %s in %d steps", o.ID, len(h.steps))`,
			"", " in %d steps|, len(h.steps)"},
		{`timeout: 30`, `timeout: 30`, "", ""},
		// too unlike to be one line edited: no marks
		{`if err := h.authorise(ctx, o); err != nil {`, `for _, s := range h.steps {`, "", ""},
	} {
		a, b := []rune(tc.a), []rune(tc.b)
		ma, mb := changedRunes(a, b)
		if got := marked(a, ma); got != tc.wantA {
			t.Errorf("%q: old marks %q, want %q", tc.a, got, tc.wantA)
		}
		if got := marked(b, mb); got != tc.wantB {
			t.Errorf("%q: new marks %q, want %q", tc.b, got, tc.wantB)
		}
	}
}

func TestCodeLines(t *testing.T) {
	v := newTView(viewOpts{width: 80, dark: true}, "/work")
	h := hunk{OldStart: 10, OldLines: 3, NewStart: 10, NewLines: 3, Lines: []string{
		" /* a comment",
		"-   over lines */ x := 1",
		"+   over lines */ x := 2",
		"\\ No newline at end of file",
	}}
	lines := v.codeLines("/work/a.go", h)
	if len(lines) != 3 {
		t.Fatalf("want 3 lines (the no-newline marker dropped), got %d", len(lines))
	}
	if lines[1].sign != '-' || lines[1].num != 11 || lines[2].sign != '+' || lines[2].num != 11 {
		t.Errorf("numbers: %+v %+v", lines[1], lines[2])
	}
	if got := marked(lines[2].text, lines[2].moved); got != "2" {
		t.Errorf("the added line should mark only the 2, got %q", got)
	}
	// read as a whole side, the comment's second line is still a comment
	if lines[1].fg == nil || lines[1].fg[3] == nil || lines[1].fg[3] != lines[0].fg[0] {
		t.Errorf("the comment should carry over to the next line: %v / %v", lines[0].fg, lines[1].fg)
	}
	if v.syntax("/work/notes.unknownext", []string{"x"}) != nil {
		t.Error("a file of no known language gets no colours")
	}

	// a long added line wraps, with its shade on every row
	long := codeLine{sign: '+', num: 7, text: []rune(strings.Repeat("word ", 30))}
	rows := v.drawCode(long, 2, 40, "+ ")
	if len(rows) < 4 {
		t.Fatalf("want the line wrapped, got %d rows", len(rows))
	}
	for i, r := range rows {
		if w := ansi.StringWidth(r); w != 2+1+40 {
			t.Errorf("row %d is %d wide, want 43: %q", i, w, ansi.Strip(r))
		}
		if !strings.Contains(r, "48;2;29;61;38") { // the shade of an added line
			t.Errorf("row %d lost the shade: %q", i, r)
		}
	}
	if !strings.HasPrefix(ansi.Strip(rows[0]), " 7 + word") || !strings.HasPrefix(ansi.Strip(rows[1]), "     word") {
		t.Errorf("the number and sign go on the first row only:\n%s\n%s", ansi.Strip(rows[0]), ansi.Strip(rows[1]))
	}
}
