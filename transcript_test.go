// Copyright 2026 Proxi projekt d.o.o.
// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

// A transcript with one of each kind of record the viewer draws.
const transcriptFixture = `{"type":"user","isMeta":true,"message":{"content":"<local-command-caveat>caveat</local-command-caveat>"}}
{"type":"user","cwd":"/work/app","message":{"role":"user","content":"fix the **login** bug \u001b]0;pwned\u0007now"}}
{"type":"assistant","message":{"content":[{"type":"thinking","thinking":"pondering the auth flow","signature":"x"}]}}
{"type":"assistant","message":{"content":[{"type":"text","text":"I'll look at **auth.go**."}]}}
{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"go test ./...","description":"run tests"}}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"l1\nl2\nl3\nl4\nl5\nl6"}]},"toolUseResult":{"stdout":"l1\nl2\nl3\nl4\nl5\nl6","stderr":"","interrupted":false}}
{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t2","name":"Edit","input":{"file_path":"/work/app/auth.go","old_string":"old","new_string":"new"}}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t2","content":"updated"}]},"toolUseResult":{"filePath":"/work/app/auth.go","structuredPatch":[{"oldStart":10,"oldLines":2,"newStart":10,"newLines":2,"lines":[" ctx","-old","+new"]}]}}
{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t3","name":"Write","input":{"file_path":"/work/app/new.go","content":"a\nb\n"}}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t3","content":"created"}]},"toolUseResult":{"type":"create","filePath":"/work/app/new.go","content":"a\nb\n","structuredPatch":[]}}
{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t4","name":"mcp__naga__list_invoices","input":{"year":2026,"customer":"ACME"}}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t4","is_error":true,"content":"The user doesn't want to proceed with this tool use. The tool use was rejected."}]}}
{"type":"user","message":{"content":[{"type":"text","text":"[Request interrupted by user for tool use]"}]}}
{"type":"system","subtype":"turn_duration","durationMs":75000}
{"type":"user","message":{"content":"<command-name>/model</command-name>\n<command-message>model</command-message>\n<command-args>opus</command-args>"}}
{"type":"system","subtype":"local_command","content":"<command-name>/model</command-name>\n<command-message>model</command-message>\n<command-args>opus</command-args>"}
{"type":"user","message":{"content":"<local-command-stdout>Set model to Opus</local-command-stdout>"}}
{"type":"user","message":{"content":"<bash-input> ls</bash-input>"}}
{"type":"user","message":{"content":"<bash-stdout>a.txt</bash-stdout><bash-stderr></bash-stderr>"}}
{"type":"attachment","attachment":{"type":"queued_command","prompt":"and the logout too","commandMode":"prompt"}}
{"type":"attachment","attachment":{"type":"queued_command","prompt":"<task-notification>\n<task-id>b1</task-id>\n<status>completed</status>\n<summary>Background command \"build\" completed (exit code 0)</summary>\n</task-notification>","commandMode":"prompt"}}
{"type":"user","message":{"content":"<task-notification>\n<task-id>b1</task-id>\n<status>completed</status>\n<summary>Background command \"build\" completed (exit code 0)</summary>\n</task-notification>"}}
{"type":"assistant","isSidechain":true,"message":{"content":[{"type":"text","text":"sidechain talk"}]}}
{"type":"api-request-blob","message":{"content":[{"type":"text","text":"blob talk"}]}}
{"type":"assistant","message":{"content":[{"type":"text","text":"Fixed the login, see above."}]}}
`

// plain is the rendered text without colours, with ⏺ for the dot whichever
// one this system draws.
func plain(r rendered) string {
	return strings.ReplaceAll(ansi.Strip(r.text), bullet, "⏺")
}

func transcriptSession(t *testing.T) *Session {
	t.Helper()
	p := filepath.Join(t.TempDir(), "55555555-5555-5555-5555-555555555555.jsonl")
	if err := os.WriteFile(p, []byte(transcriptFixture), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := scanSession(p, nil)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestTranscript(t *testing.T) {
	s := transcriptSession(t)
	r, err := s.Transcript(viewOpts{width: 100, dark: true})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(r.text, "\x1b]0;") || strings.Contains(r.text, "\a") {
		t.Errorf("an escape sequence from the transcript reached the output")
	}
	out := plain(r)
	lines := strings.Split(out, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " ")
	}
	out = strings.Join(lines, "\n")

	for _, want := range []string{
		"> fix the **login** bug now", // typed text is not markdown
		"⏺ I'll look at auth.go.",     // Claude's is
		"⏺ Bash(go test ./...)\n  ⎿  l1\n     l2\n     l3\n     … +3 lines",
		"⏺ Update(auth.go)\n  ⎿  Updated auth.go with 1 addition and 1 removal\n     10   ctx\n     11 - old\n     11 + new",
		"⏺ Write(new.go)\n  ⎿  Wrote 2 lines to new.go\n     1  a\n     2  b",
		`⏺ naga - list_invoices (MCP)(year: 2026, customer: "ACME")` + "\n  ⎿  Rejected by you",
		"✻ Worked for 1m 15s",
		"> /model opus\n  ⎿  Set model to Opus",
		"! ls\n  ⎿  a.txt",
		"> and the logout too",
		`⏺ Background command "build" completed (exit code 0)`,
		"⏺ Fixed the login, see above.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	for _, gone := range []string{"caveat", "pondering", "Interrupted", "sidechain", "blob talk"} {
		if strings.Contains(out, gone) {
			t.Errorf("%q should not be shown:\n%s", gone, out)
		}
	}
	if n := strings.Count(out, "> /model"); n != 1 {
		t.Errorf("the slash command is recorded twice but should show once, got %d", n)
	}
	if n := strings.Count(out, `"build" completed`); n != 1 {
		t.Errorf("the task notification should show once, got %d", n)
	}
}

func TestTranscriptVerbose(t *testing.T) {
	s := transcriptSession(t)
	r, err := s.Transcript(viewOpts{width: 100, verbose: true})
	if err != nil {
		t.Fatal(err)
	}
	out := plain(r)
	for _, want := range []string{"✻ Thinking…\n  pondering the auth flow", "l6"} {
		if !strings.Contains(out, want) {
			t.Errorf("verbose view missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "… +") {
		t.Errorf("verbose view should not fold:\n%s", out)
	}
}

// From a search, the viewer opens at the first message that mentions the
// query: less is told to go to the hitNth line that contains it.
func TestTranscriptHit(t *testing.T) {
	s := transcriptSession(t)
	for _, tc := range []struct {
		query string
		want  string // the line it should land on
	}{
		{"login", "> fix the **login** bug"}, // the title mentions it first
		{"LOGIN", "> fix the **login** bug"},
		{"see above", "⏺ Fixed the login, see above."},
	} {
		r, err := s.Transcript(viewOpts{width: 100, query: tc.query})
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		landed := ""
		for _, l := range strings.Split(plain(r), "\n") {
			if strings.Contains(strings.ToLower(l), strings.ToLower(tc.query)) {
				if n++; n == r.hitNth {
					landed = l
				}
			}
		}
		if !strings.HasPrefix(landed, tc.want) {
			t.Errorf("%q: line %d with the query is %q, want %q", tc.query, r.hitNth, landed, tc.want)
		}
	}

	// A query that wraps over two lines: go to where the message starts.
	long := strings.Repeat("word ", 30)
	p := filepath.Join(t.TempDir(), "66666666-6666-6666-6666-666666666666.jsonl")
	os.WriteFile(p, []byte(`{"type":"user","message":{"content":"hi"}}`+"\n"+
		`{"type":"assistant","message":{"content":[{"type":"text","text":"`+long+`"}]}}`+"\n"), 0o644)
	ws, _ := scanSession(p, nil)
	r, _ := ws.Transcript(viewOpts{width: 60, query: strings.TrimSpace(long)})
	lines := strings.Split(plain(r), "\n")
	if r.hitNth != 0 || r.hitLine < 1 || !strings.HasPrefix(lines[r.hitLine-1], "⏺ word") {
		t.Errorf("wrapped query: hitNth %d, hitLine %d", r.hitNth, r.hitLine)
	}
}

// Enter from the reading preview opens the full view at the message on top
// of the pane: both must count messages alike.
func TestTranscriptAt(t *testing.T) {
	s := transcriptSession(t)
	msgs := allMessages(s.Path)
	want := map[string]string{
		"fix the **login** bug": "> fix the **login** bug",
		"I'll look at":          "⏺ I'll look at auth.go.",
		"<bash-input>":          "! ls",
		"Fixed the login":       "⏺ Fixed the login, see above.",
	}
	for _, msg := range msgs {
		for prefix, line := range want {
			if !strings.HasPrefix(msg.Text, prefix) {
				continue
			}
			r, err := s.Transcript(viewOpts{width: 100, at: msg.N, query: "login"})
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(plain(r), "\n")
			if r.hitNth != 0 || r.hitLine < 1 || !strings.HasPrefix(lines[r.hitLine-1], line) {
				t.Errorf("message %d (%q): opens at line %d, %q", msg.N, prefix, r.hitLine, lines[max(r.hitLine-1, 0)])
			}
			delete(want, prefix)
		}
	}
	if len(want) > 0 {
		t.Errorf("allMessages missed %v", want)
	}
}

// The preview draws only the end of a long transcript: from the middle of a
// line on, the end comes out the same as from the start.
func TestTranscriptFrom(t *testing.T) {
	var b strings.Builder
	for i := 1; i <= 400; i++ {
		fmt.Fprintf(&b, `{"type":"user","message":{"content":"question %d"}}`+"\n", i)
		fmt.Fprintf(&b, `{"type":"assistant","message":{"content":[{"type":"text","text":"answer %d"}]}}`+"\n", i)
	}
	p := filepath.Join(t.TempDir(), "88888888-8888-8888-8888-888888888888.jsonl")
	if err := os.WriteFile(p, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	s, _ := scanSession(p, nil)
	whole, _ := s.Transcript(viewOpts{width: 80, bare: true})
	end, _ := s.Transcript(viewOpts{width: 80, bare: true, from: s.Size/2 + 7})
	if len(end.lines) >= len(whole.lines) || len(end.lines) < 20 {
		t.Fatalf("from the middle: %d lines of %d", len(end.lines), len(whole.lines))
	}
	got, want := end.lines[len(end.lines)-20:], whole.lines[len(whole.lines)-20:]
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("the end differs:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if first := ansi.Strip(end.lines[0]); !strings.HasPrefix(first, "> question") && !strings.HasPrefix(first, bullet+" answer") {
		t.Errorf("drawing from the middle should start at a whole message, got %q", first)
	}
	if strings.TrimSpace(ansi.Strip(whole.lines[0])) == "" {
		t.Error("a bare drawing starts with the first message, not a blank line")
	}
}
