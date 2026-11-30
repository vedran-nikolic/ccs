// Copyright 2026 Proxi projekt d.o.o.
// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

const idLong = "77777777-7777-7777-7777-777777777777"

// longSession adds a session of 30 messages to /work/app; message 12 says
// "needle".
func longSession(t *testing.T, root string) string {
	t.Helper()
	path := filepath.Join(root, "projects/-work-app", idLong+".jsonl")
	var b strings.Builder
	for i := 1; i <= 30; i++ {
		who, text := "user", fmt.Sprintf("message %d\\nsecond line of %d", i, i)
		if i%2 == 0 {
			who = "assistant"
		}
		if i == 12 {
			text = "message 12 has the needle in it"
		}
		if who == "user" {
			fmt.Fprintf(&b, `{"type":"user","cwd":"/work/app","message":{"content":"%s"}}`+"\n", text)
		} else {
			fmt.Fprintf(&b, `{"type":"assistant","message":{"content":[{"type":"text","text":"%s"}]}}`+"\n", text)
		}
	}
	b.WriteString(`{"type":"ai-title","aiTitle":"A long talk"}` + "\n")
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func readingModel(t *testing.T) (model, string) {
	root := fixture(t)
	path := longSession(t, root)
	projects, _ := scanAll(nil)
	m := newModel(projects, filepath.Join(root, "projects/-work-app"))
	m = send(t, m, tea.WindowSizeMsg{Width: 120, Height: 40})
	selectID(&m, idLong)
	m = send(t, m, tea.WindowSizeMsg{Width: 120, Height: 40}) // let the preview catch up
	return m, path
}

func TestReadingPreview(t *testing.T) {
	m, path := readingModel(t)
	if !strings.Contains(screenText(m), "preview · tab scrolls") {
		t.Fatalf("the preview heading should mention tab:\n%s", screenText(m))
	}
	idx := m.sessList.Index()

	m = send(t, m, press("tab"))
	s := screenText(m)
	if !m.reading || !strings.Contains(s, "── 100% · ↑↓ pgup pgdn scroll · enter opens here · tab back") {
		t.Fatalf("tab should give the preview the keys, at the end:\n%s", s)
	}
	if !strings.Contains(s, "second line of 29") || strings.Contains(s, "message 1\n") {
		t.Errorf("reading starts at the end of the conversation:\n%s", s)
	}

	m = send(t, m, press("g"))
	if s := screenText(m); !strings.Contains(s, "message 1") || strings.Contains(s, "100%") {
		t.Errorf("g goes to the first message:\n%s", s)
	}
	m = send(t, m, press("j"), press("j"))
	if m.sessList.Index() != idx {
		t.Error("keys for scrolling must not move the list")
	}
	if m.rd.top != 2 {
		t.Errorf("j scrolls a line: top %d, want 2", m.rd.top)
	}
	m = send(t, m, press("k"))
	if m.rd.top != 1 {
		t.Errorf("k scrolls back: top %d, want 1", m.rd.top)
	}
	m = send(t, m, press("G"))
	if !m.rd.end {
		t.Error("G goes to the end")
	}

	// a session that grows while it is read: at the end, the new message shows
	appendTo(t, path, `{"type":"user","message":{"content":"one more thing"}}`+"\n")
	m = send(t, m, m.scan(false)())
	if !strings.Contains(screenText(m), "one more thing") {
		t.Errorf("a new message should scroll in at the end:\n%s", screenText(m))
	}

	// keys for the session still work from here
	m = send(t, m, press("c"))
	if !strings.Contains(screenText(m), "cannot resume") {
		t.Errorf("c should still act on the session:\n%s", screenText(m))
	}

	m = send(t, m, press("tab"))
	if m.reading || !strings.Contains(screenText(m), "preview · tab scrolls") {
		t.Errorf("tab gives the keys back:\n%s", screenText(m))
	}
	m = send(t, m, press("tab"), press("esc"))
	if m.reading || m.screen != sessionsScreen {
		t.Error("esc gives the keys back and stays on the sessions")
	}
	m = send(t, m, press("tab"), press("p"))
	if m.reading {
		t.Error("hiding the preview ends reading")
	}
	m = send(t, m, press("tab"))
	if m.reading || !strings.Contains(screenText(m), "the preview is hidden") {
		t.Errorf("tab with the preview hidden should say so:\n%s", screenText(m))
	}
	m = send(t, m, press("p"), press("left"), press("tab"))
	if m.reading || !strings.Contains(screenText(m), "open a project first") {
		t.Errorf("tab on the project list should say what it is for:\n%s", screenText(m))
	}
}

// From a search result, reading starts at the first message that mentions it.
func TestReadingFromSearch(t *testing.T) {
	m, _ := readingModel(t)
	m = send(t, m, press("s"))
	for _, r := range "needle" {
		m = send(t, m, press(string(r)))
	}
	m = send(t, m, press("enter"))
	m = send(t, m, m.search("needle")())
	m = send(t, m, press("tab"))
	s := screenText(m)
	if !m.reading || m.rd.end {
		t.Fatalf("expected reading, not at the end:\n%s", s)
	}
	lines := strings.Split(s, "\n")
	found := false
	for _, l := range lines {
		if strings.Contains(l, "message 12 has the needle") {
			found = true
		}
	}
	if !found || m.rd.of[m.rd.top] != 12 {
		t.Errorf("reading should open at message 12, top is message %d:\n%s", m.rd.of[m.rd.top], s)
	}
}
