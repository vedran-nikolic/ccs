// Copyright 2026 Proxi projekt d.o.o.
// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

const (
	idEmpty = "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
	idEvil  = "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb"
	idWork  = "cccccccc-cccc-cccc-cccc-cccccccccccc"
)

// moreSessions adds to the fixture: one session with nothing said in it, one
// whose title and prompt carry escape sequences, and one with tool calls,
// token usage, a queued prompt and a subagent.
func moreSessions(t *testing.T, root string) {
	t.Helper()
	app := filepath.Join(root, "projects/-work-app")
	write := func(name, body string) {
		t.Helper()
		p := filepath.Join(app, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(idEmpty+".jsonl",
		`{"type":"user","cwd":"/work/app","message":{"content":"<command-name>/mcp</command-name>"}}`+"\n"+
			`{"type":"user","message":{"content":"<local-command-stdout>ok</local-command-stdout>"}}`+"\n")
	write(idEvil+".jsonl",
		`{"type":"user","cwd":"/work/app","message":{"content":"evil \u001b]0;pwned\u0007 prompt"}}`+"\n"+
			`{"type":"ai-title","aiTitle":"title \u001b]0;pwned2\u0007 here"}`+"\n")
	write(idWork+".jsonl", strings.Join([]string{
		`{"type":"user","cwd":"/work/app","message":{"content":"run the migration"}}`,
		`{"type":"assistant","message":{"id":"m1","model":"claude-opus-5-5","content":[{"type":"text","text":"Running it."}],"usage":{"input_tokens":100,"cache_read_input_tokens":900,"output_tokens":10}}}`,
		`{"type":"assistant","message":{"id":"m1","model":"claude-opus-5-5","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"make migrate-db"}}],"usage":{"input_tokens":100,"cache_read_input_tokens":900,"output_tokens":40}}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"applied 0042_add_refunds"}]},"toolUseResult":{"stdout":"applied 0042_add_refunds","stderr":""}}`,
		`{"type":"attachment","attachment":{"type":"queued_command","prompt":"also check the rollback","commandMode":"prompt"}}`,
		`{"type":"assistant","message":{"id":"m2","model":"claude-opus-5-5","content":[{"type":"tool_use","id":"t2","name":"Agent","input":{"description":"Check rollback","subagent_type":"Explore"}}],"usage":{"input_tokens":2000,"output_tokens":250}}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t2","content":"Rollback is safe."}]},"toolUseResult":{"status":"completed","agentId":"sub1","totalToolUseCount":1,"totalTokens":1500,"totalDurationMs":4000}}`,
		`{"type":"system","subtype":"turn_duration","durationMs":75000}`,
	}, "\n")+"\n")
	write(idWork+"/subagents/agent-sub1.jsonl", strings.Join([]string{
		`{"type":"user","isSidechain":true,"message":{"content":"Look at the down migration."}}`,
		`{"type":"assistant","isSidechain":true,"message":{"content":[{"type":"tool_use","id":"s1","name":"Read","input":{"file_path":"/work/app/db/0042_down.sql"}}]}}`,
		`{"type":"user","isSidechain":true,"message":{"content":[{"type":"tool_result","tool_use_id":"s1","content":"x"}]},"toolUseResult":{"type":"text","file":{"numLines":12}}}`,
		`{"type":"assistant","isSidechain":true,"message":{"content":[{"type":"text","text":"Rollback is safe."}]}}`,
	}, "\n")+"\n")
}

func featureModel(t *testing.T) (model, string) {
	root := fixture(t)
	moreSessions(t, root)
	projects, _ := scanAll(nil)
	m := newModel(projects, filepath.Join(root, "projects/-work-app"))
	return send(t, m, tea.WindowSizeMsg{Width: 120, Height: 40}), root
}

func find(m model, id string) *Session {
	for _, p := range m.projects {
		for _, s := range p.Sessions {
			if s.ID == id {
				return s
			}
		}
	}
	return nil
}

// A transcript can hold escape sequences; none may reach the terminal from a
// title or a first prompt in the list.
func TestNoEscapesInTheList(t *testing.T) {
	m, _ := featureModel(t)
	if v := m.View().Content; strings.Contains(v, "\x1b]") || strings.Contains(v, "\a") {
		t.Error("an escape sequence from a transcript reached the screen")
	}
	if s := find(m, idEvil); s.Title != "title here" || s.FirstPrompt != "evil prompt" {
		t.Errorf("title %q, first prompt %q", s.Title, s.FirstPrompt)
	}
}

func TestStats(t *testing.T) {
	m, _ := featureModel(t)
	s := find(m, idWork)
	// m1 is recorded twice, with its usage so far: it counts once, as last seen
	if in, out := s.Tokens(); in != 1000+2000 || out != 40+250 {
		t.Errorf("tokens in %d, out %d; want 3000, 290", in, out)
	}
	if got, want := s.Stats(), "Opus 5.5 · 3.0k in · 290 out · worked 1m 15s"; got != want {
		t.Errorf("stats %q, want %q", got, want)
	}
	selectID(&m, idWork)
	m = send(t, m, tea.WindowSizeMsg{Width: 120, Height: 40})
	if !strings.Contains(screenText(m), "── preview · Opus 5.5 · 3.0k in · 290 out · worked 1m 15s · m text") {
		t.Errorf("the preview's top line should give the numbers:\n%s", screenText(m))
	}
	for id, want := range map[string]string{
		"claude-opus-5-5": "Opus 5.5", "claude-sonnet-4-5-20250929": "Sonnet 4.5",
		"claude-fable-5-2": "Fable 5.2", "claude-haiku-5": "Haiku 5", "gpt-x": "gpt-x",
	} {
		if got := modelName(id); got != want {
			t.Errorf("modelName(%q) = %q, want %q", id, got, want)
		}
	}
}

func TestEmptySessions(t *testing.T) {
	m, _ := featureModel(t)
	if !find(m, idEmpty).Empty() || find(m, idWork).Empty() || find(m, idAI).Empty() {
		t.Error("only the session with nothing said in it is empty")
	}
	s := screenText(m)
	if !strings.Contains(s, idEmpty+"  ") || !strings.Contains(s, "∅ empty") {
		t.Errorf("the empty session should be marked in the list:\n%s", s)
	}
	m = send(t, m, press("/"))
	for _, r := range "(empty)" {
		m = send(t, m, press(string(r)))
	}
	m = send(t, m, press("enter"))
	if n := len(m.sessList.VisibleItems()); n != 1 || m.selectedSession().ID != idEmpty {
		t.Errorf("/(empty) should list the empty session only, got %d", n)
	}
}

// Prompts typed while Claude worked are part of the conversation everywhere.
func TestQueuedPrompts(t *testing.T) {
	m, _ := featureModel(t)
	s := find(m, idWork)
	md, _ := s.Markdown()
	if !strings.Contains(md, "## 🧑 You\n\nalso check the rollback") {
		t.Errorf("markdown misses the queued prompt:\n%s", md)
	}
	if h := searchSession(s.Path, "rollback", false); h.Count != 1 || h.Who != "user" {
		t.Errorf("search should find the queued prompt: %+v", h)
	}
	// numbered alike in the preview and the full view
	for _, msg := range allMessages(s.Path) {
		if msg.Text == "also check the rollback" {
			r, _ := s.Transcript(viewOpts{width: 100, at: msg.N})
			if l := ansi.Strip(r.lines[r.hitLine-1]); !strings.HasPrefix(l, "> also check the rollback") {
				t.Errorf("opening at the queued prompt lands on %q", l)
			}
			return
		}
	}
	t.Error("allMessages misses the queued prompt")
}

// While the preview has the keys, the hints under the list are its keys.
func TestReadingHints(t *testing.T) {
	m, _ := featureModel(t)
	selectID(&m, idWork)
	m = send(t, m, press("tab"))
	s := screenText(m)
	if !strings.Contains(s, "tab back to the list") || strings.Contains(s, "↑/k up") {
		t.Errorf("the hints should be the preview's:\n%s", s)
	}
	if n := strings.Count(s, "\n") + 1; n != 40 {
		t.Errorf("the screen should still fill the window: %d lines", n)
	}
	m = send(t, m, press("tab"))
	if s := screenText(m); !strings.Contains(s, "↑/k up") || strings.Contains(s, "back to the list") {
		t.Errorf("back on the list, its hints come back:\n%s", s)
	}
}

func TestSearchOptions(t *testing.T) {
	m, _ := featureModel(t)
	search := func(q string, keys ...string) model {
		t.Helper()
		m := send(t, m, press("s"))
		for _, k := range keys {
			m = send(t, m, press(k))
		}
		for _, r := range q {
			m = send(t, m, press(string(r)))
		}
		prompt := screenText(m)
		m = send(t, m, press("enter"))
		m = send(t, m, m.search(q)())
		m.footer = prompt // keep the prompt for the checks
		return m
	}

	// the command is in a tool call, not in the conversation
	r := search("migrate-db")
	if r.screen == resultsScreen {
		t.Error("without ctrl+t, tool calls are not searched")
	}
	r = search("migrate-db", "ctrl+t")
	if !strings.Contains(r.footer, "Search all sessions and tool output: migrate-db") {
		t.Errorf("the prompt should say what it searches:\n%s", r.footer)
	}
	if r.screen != resultsScreen || len(r.hitList.Items()) != 1 || r.hitList.Title != "Search: migrate-db · with tool output" {
		t.Fatalf("ctrl+t should find the call: %q, %d results", r.hitList.Title, len(r.hitList.Items()))
	}
	if h := r.hitList.Items()[0].(hitItem); h.hit.Who != "tool" || !h.tools || !strings.Contains(h.hit.Context, "make migrate-db") {
		t.Errorf("the hit should be the tool call: %+v", h.hit)
	}
	// the full view opens on the call
	rd, _ := find(m, idWork).Transcript(viewOpts{width: 100, query: "migrate-db", tools: true, verbose: true})
	n := 0
	for _, l := range strings.Split(plain(rd), "\n") {
		if strings.Contains(strings.ToLower(l), "migrate-db") {
			if n++; n == rd.hitNth && !strings.HasPrefix(l, "⏺ Bash(make migrate-db)") {
				t.Errorf("the view should open on the call, at %q", l)
			}
		}
	}

	// ctrl+p: this project only. "hello" is said in /work/lib alone.
	r = search("hello", "ctrl+p")
	if !strings.Contains(r.footer, "Search /work/app: hello") || r.screen == resultsScreen {
		t.Errorf("ctrl+p should search /work/app only:\n%s", r.footer)
	}
	if r = search("hello"); r.screen != resultsScreen {
		t.Error("without ctrl+p, every project is searched")
	}
}

// v shows what a subagent did, under the Agent call that ran it.
func TestSubagent(t *testing.T) {
	m, _ := featureModel(t)
	s := find(m, idWork)
	r, _ := s.Transcript(viewOpts{width: 100, verbose: true})
	out := plain(r)
	for _, want := range []string{
		"⏺ Explore(Check rollback)\n  ⎿  Done (1 tool use · 1.5k tokens · 4s)\n     │ > Look at the down migration.",
		"     │ ⏺ Read(db/0042_down.sql)\n     │   ⎿  Read 12 lines",
		"     │ ⏺ Rollback is safe.",
	} {
		if !strings.Contains(stripRight(out), want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	short, _ := s.Transcript(viewOpts{width: 100})
	if strings.Contains(plain(short), "│ ") {
		t.Error("without v, the subagent stays folded into its Done line")
	}
}

func stripRight(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " ")
	}
	return strings.Join(lines, "\n")
}
