// Copyright 2026 Proxi projekt d.o.o.
// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image/color"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"charm.land/glamour/v2"
	gansi "charm.land/glamour/v2/ansi"
	"charm.land/glamour/v2/styles"
	"charm.land/lipgloss/v2"
	"github.com/alecthomas/chroma/v2"
	"github.com/charmbracelet/x/ansi"
)

// The transcript view draws a session the way Claude Code shows it in the
// terminal: "> " before what you typed, "⏺" before what Claude said and did,
// each tool call with a one-line summary of its result under "⎿", and a diff
// for every edit. Claude's text is rendered as markdown.
//
// None of this is a documented format. It follows what Claude Code writes to
// the transcript (see the record types in consume and in collect below), and
// anything it does not know shows up in a plain, generic form.

type viewOpts struct {
	width     int
	dark      bool   // the terminal has a dark background
	verbose   bool   // tool output, thinking and the like in full, as ctrl+o shows them
	query     string // a search: report where the first message that mentions it is
	at        int    // or open at this message, numbered as allMessages does
	bare      bool   // no title and id at the top: for the preview pane
	from      int64  // start reading here, at the next whole line: the end of a long transcript
	tools     bool   // the query is looked for in tool calls and their output too
	sidechain bool   // draw sidechain records: the transcript is a subagent's own
}

// rendered is a transcript ready for the pager.
type rendered struct {
	text string
	// For opts.query: the match to open at is the hitNth line of the text
	// that contains the query (for less's +N/pattern). When no line holds the
	// whole query, because it wraps, hitNth is 0 and hitLine is the line where
	// that message starts, counted from 1. For opts.at, hitLine is where that
	// message starts.
	hitNth, hitLine int

	lines []string // the text, line by line
	of    []int    // for each line, the message it belongs to (as at counts them), or 0
	start int      // the line where the message for at or query starts, or -1
}

// Transcript renders the session for the pager.
func (s *Session) Transcript(o viewOpts) (rendered, error) {
	items, ords, hitAt, err := collect(s.Path, o)
	if err != nil {
		return rendered{}, err
	}
	v := newTView(o, s.Cwd)
	v.dir = strings.TrimSuffix(s.Path, ".jsonl")

	var out []string
	var of []int
	if !o.bare {
		out = []string{
			v.claude.Render("✻") + " " + boldStyle.Render(clean(s.Label())),
			"  " + dimStyle.Render(fmt.Sprintf("%s · %s · %s", s.ID, tildify(s.Cwd), fmtTime(s.Modified))),
		}
		of = []int{0, 0}
	}
	body, bodyOf, hitStart := v.drawItems(items, ords, hitAt, !o.bare)
	if hitStart >= 0 {
		hitStart += len(out)
	}
	out, of = append(out, body...), append(of, bodyOf...)
	if !o.bare {
		out, of = append(out, ""), append(of, 0)
	}

	r := rendered{text: strings.Join(out, "\n") + "\n", lines: out, of: of, start: hitStart}
	if hitStart >= 0 && o.at == 0 {
		q := strings.ToLower(o.query)
		n := 0
		for i, l := range out {
			if strings.Contains(strings.ToLower(ansi.Strip(l)), q) {
				n++
				if i >= hitStart {
					r.hitNth = n
					break
				}
			}
		}
		if r.hitNth == 0 {
			r.hitLine = hitStart + 1
		}
	} else if hitStart >= 0 {
		r.hitLine = hitStart + 1
	}
	return r, nil
}

// drawItems draws collected items, with a blank line before each that stands
// on its own (also the first, with lead), and for each line the message it
// belongs to. start is the first line of item hitAt, or of the first drawn
// after it, or -1.
func (v *tview) drawItems(items []any, ords []int, hitAt int, lead bool) (out []string, of []int, start int) {
	start = -1
	for i, it := range items {
		ls := v.render(it)
		if len(ls) == 0 {
			continue
		}
		if !attached(it) && (len(out) > 0 || lead) {
			out, of = append(out, ""), append(of, ords[i])
		}
		if hitAt >= 0 && i >= hitAt && start < 0 {
			start = len(out)
		}
		for range ls {
			of = append(of, ords[i])
		}
		out = append(out, ls...)
	}
	return out, of, start
}

// subagent draws what the subagent of an Agent call did, from the transcript
// Claude Code keeps beside the session's, behind a bar. Nothing when that
// transcript is gone, or two subagents deep.
func (v *tview) subagent(agentID string) []string {
	if agentID == "" || v.dir == "" || v.depth >= 2 || strings.ContainsAny(agentID, "/\\") {
		return nil
	}
	path := filepath.Join(v.dir, "subagents", "agent-"+agentID+".jsonl")
	o := viewOpts{width: v.w - 7, dark: v.o.dark, verbose: true, sidechain: true}
	items, ords, _, err := collect(path, o)
	if err != nil || len(items) == 0 {
		return nil
	}
	sub := newTView(o, v.cwd)
	sub.dir, sub.depth = v.dir, v.depth+1 // its own subagents sit in the same folder
	lines, _, _ := sub.drawItems(items, ords, -1, false)
	bar := dimStyle.Render("│")
	for i, l := range lines {
		lines[i] = bar + " " + l
	}
	return lines
}

// ---------------------------------------------------------------- reading

// What the transcript holds, in the order Claude Code shows it.
type (
	promptItem  struct{ text string } // something you typed
	bashItem    struct{ text string } // a ! command
	commandItem struct{ text string } // a slash command, with its arguments
	outputItem  struct {
		text   string
		failed bool
	}
	textItem      struct{ text string } // Claude's text, markdown
	thinkingItem  struct{ text string }
	toolItem      struct{ call *toolCall }
	interruptItem struct{}
	apiErrorItem  struct{ text string }
	taskItem      struct {
		text string
		ok   bool
	} // a background task finished
	noteItem struct {
		text string
		warn bool
	}
	compactItem struct{ summary string }
	hiddenItem  struct{ text string } // shown only in the verbose view
)

type toolCall struct {
	id, name string
	input    json.RawMessage
	res      *toolResult
	item     int // its place among the items
}

type toolResult struct {
	text    string // what the tool returned, as text
	isError bool
	meta    json.RawMessage // the record's toolUseResult: structured, per tool
}

// attached items go straight under the one before, without a blank line.
func attached(it any) bool {
	switch it.(type) {
	case outputItem, interruptItem, apiErrorItem:
		return true
	}
	return false
}

type trecord struct {
	Type             string          `json:"type"`
	Subtype          string          `json:"subtype"`
	Level            string          `json:"level"`
	IsMeta           bool            `json:"isMeta"`
	IsSidechain      bool            `json:"isSidechain"`
	IsCompactSummary bool            `json:"isCompactSummary"`
	IsAPIError       bool            `json:"isApiErrorMessage"`
	Content          json.RawMessage `json:"content"` // system records
	DurationMs       int64           `json:"durationMs"`
	Attachment       struct {
		Type        string `json:"type"`
		Prompt      string `json:"prompt"`
		CommandMode string `json:"commandMode"`
	} `json:"attachment"`
	Message struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	ToolUseResult json.RawMessage `json:"toolUseResult"`
}

type tpart struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
	ToolName  string          `json:"tool_name"`
}

// parts reads message content: a plain string is one text part.
func parts(c json.RawMessage) []tpart {
	if len(c) == 0 {
		return nil
	}
	if c[0] == '"' {
		var s string
		_ = json.Unmarshal(c, &s)
		return []tpart{{Type: "text", Text: s}}
	}
	var ps []tpart
	_ = json.Unmarshal(c, &ps)
	return ps
}

// resultText is a tool result's content as text.
func resultText(c json.RawMessage) string {
	var lines []string
	for _, p := range parts(c) {
		switch p.Type {
		case "text":
			lines = append(lines, p.Text)
		case "image":
			lines = append(lines, "[Image]")
		case "document":
			lines = append(lines, "[Document]")
		case "tool_reference":
			lines = append(lines, p.ToolName)
		}
	}
	return strings.Join(lines, "\n")
}

var skipPrefix = []byte(`{"type":"api-request`) // request blobs: megabytes, never shown

// collect reads the transcript into items, and for each the message it
// belongs to. hitAt is the first item of message o.at, or else of the first
// message that mentions o.query, or -1. Read from o.from, messages are
// counted from there.
func collect(path string, o viewOpts) (items []any, ords []int, hitAt int, err error) {
	hitAt = -1
	n := 0 // messages so far
	q := strings.ToLower(o.query)
	if o.at > 0 {
		q = "" // a message to open at wins over a search
	}
	calls := map[string]*toolCall{}
	tasks := map[string]bool{} // task notifications come twice: queued, then delivered
	lastCommand := ""

	add := func(it any) {
		switch it := it.(type) {
		case commandItem:
			if it.text == lastCommand { // a slash command is recorded twice
				return
			}
			lastCommand = it.text
		case promptItem, textItem, toolItem:
			lastCommand = ""
		}
		items, ords = append(items, it), append(ords, n)
	}
	// user is anything typed into the prompt: a message, a command, a ! line.
	user := func(text string) {
		t := strings.TrimSpace(text)
		switch {
		case t == "":
		case strings.HasPrefix(t, "[Request interrupted by user"):
			if n := len(items); n > 0 { // a refused tool call says so already
				if c, ok := items[n-1].(toolItem); ok && c.call.res != nil && c.call.res.isError &&
					strings.HasPrefix(c.call.res.text, rejected) {
					return
				}
			}
			add(interruptItem{})
		case strings.Contains(t, "<command-name>"):
			name := strings.TrimSpace(tagged(t, "command-name"))
			if !strings.HasPrefix(name, "/") {
				name = "/" + name
			}
			if args := strings.TrimSpace(tagged(t, "command-args")); args != "" {
				name += " " + args
			}
			add(commandItem{name})
		case strings.HasPrefix(t, "<local-command-stdout>"), strings.HasPrefix(t, "<local-command-stderr>"):
			out := strings.TrimSpace(tagged(t, "local-command-stdout"))
			errOut := strings.TrimSpace(tagged(t, "local-command-stderr"))
			if out != "" {
				add(outputItem{text: out})
			}
			if errOut != "" {
				add(outputItem{text: errOut, failed: true})
			}
		case strings.HasPrefix(t, "<bash-input>"):
			add(bashItem{strings.TrimSpace(tagged(t, "bash-input"))})
		case strings.HasPrefix(t, "<bash-stdout>"), strings.HasPrefix(t, "<bash-stderr>"):
			out := strings.TrimRight(tagged(t, "bash-stdout"), "\n")
			errOut := strings.TrimRight(tagged(t, "bash-stderr"), "\n")
			switch {
			case out == "" && errOut == "":
				add(outputItem{text: "(No content)"})
			case out != "":
				add(outputItem{text: out})
				if errOut != "" {
					add(outputItem{text: errOut, failed: true})
				}
			default:
				add(outputItem{text: errOut, failed: true})
			}
		case strings.HasPrefix(t, "<task-notification>"):
			id := tagged(t, "task-id")
			if id != "" && tasks[id] {
				return
			}
			tasks[id] = true
			summary := strings.TrimSpace(tagged(t, "summary"))
			if summary == "" {
				summary = "Background task " + tagged(t, "status")
			}
			add(taskItem{summary, tagged(t, "status") == "completed"})
		case strings.HasPrefix(t, "<"): // hook output, reminders: not something anyone typed
			if o.verbose {
				add(hiddenItem{t})
			}
		default:
			add(promptItem{text})
		}
	}

	err = eachLineFrom(path, o.from, func(line []byte) bool {
		if bytes.HasPrefix(line, skipPrefix) {
			return true
		}
		var r trecord
		if json.Unmarshal(line, &r) != nil {
			return true
		}
		var ps []tpart
		// Messages are counted and searched as messageOf selects them.
		message := ""
		switch a := r.Attachment; {
		case (r.Type == "user" || r.Type == "assistant") && !r.IsMeta:
			ps = parts(r.Message.Content)
			var texts []string
			for _, p := range ps {
				if p.Type == "text" && p.Text != "" {
					texts = append(texts, p.Text)
				}
			}
			message = strings.Join(texts, "\n")
		case r.Type == "attachment" && a.Type == "queued_command" && (a.CommandMode == "" || a.CommandMode == "prompt"):
			message = a.Prompt
		}
		if message != "" {
			n++
			if hitAt < 0 && (n == o.at || q != "" && strings.Contains(strings.ToLower(message), q)) {
				hitAt = len(items)
			}
		}
		if r.IsSidechain && !o.sidechain {
			return true
		}
		switch r.Type {
		case "user", "assistant":
			if r.IsMeta {
				return true
			}
			if r.Type == "user" {
				var texts []string
				for _, p := range ps {
					switch p.Type {
					case "tool_result":
						if c := calls[p.ToolUseID]; c != nil {
							c.res = &toolResult{resultText(p.Content), p.IsError, r.ToolUseResult}
							if hitAt < 0 && o.tools && q != "" && strings.Contains(strings.ToLower(c.res.text), q) {
								hitAt = c.item
							}
						}
					case "text":
						texts = append(texts, p.Text)
					}
				}
				text := strings.Join(texts, "\n")
				switch {
				case r.IsCompactSummary:
					if n := len(items); n > 0 {
						if c, ok := items[n-1].(compactItem); ok && c.summary == "" {
							items[n-1] = compactItem{text}
							return true
						}
					}
					add(compactItem{text})
				case text != "":
					user(text)
				}
				return true
			}
			if r.IsAPIError {
				var texts []string
				for _, p := range ps {
					texts = append(texts, p.Text)
				}
				add(apiErrorItem{strings.Join(texts, "\n")})
				return true
			}
			for _, p := range ps {
				switch p.Type {
				case "text":
					if t := strings.TrimSpace(p.Text); t != "" && t != "(no content)" {
						add(textItem{p.Text})
					}
				case "thinking": // often empty: only its signature is kept
					if o.verbose && strings.TrimSpace(p.Thinking) != "" {
						add(thinkingItem{p.Thinking})
					}
				case "tool_use":
					c := &toolCall{id: p.ID, name: p.Name, input: p.Input, item: len(items)}
					calls[p.ID] = c
					if hitAt < 0 && o.tools && q != "" && strings.Contains(strings.ToLower(inputText(p.Input)), q) {
						hitAt = len(items)
					}
					add(toolItem{c})
				}
			}

		case "attachment":
			// what you typed while Claude was working
			if a := r.Attachment; a.Type == "queued_command" && (a.CommandMode == "" || a.CommandMode == "prompt") {
				user(a.Prompt)
			}

		case "system":
			var content string
			_ = json.Unmarshal(r.Content, &content)
			switch r.Subtype {
			case "turn_duration":
				if r.DurationMs > 0 {
					add(noteItem{text: "✻ Worked for " + fmtDuration(time.Duration(r.DurationMs)*time.Millisecond)})
				}
			case "away_summary":
				if content != "" {
					add(noteItem{text: "※ recap: " + content})
				}
			case "compact_boundary":
				add(compactItem{})
			case "local_command":
				user(content)
			default:
				if content != "" {
					add(noteItem{text: content, warn: r.Level == "warning" || r.Level == "error"})
				}
			}
		}
		return true
	})
	return items, ords, hitAt, err
}

// inputText is the text of a tool call's input: every string in it, one per
// line, so a search finds a command or a path as it was written.
func inputText(raw json.RawMessage) string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return ""
	}
	var out []string
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case string:
			out = append(out, v)
		case []any:
			for _, x := range v {
				walk(x)
			}
		case map[string]any:
			for _, x := range v {
				walk(x)
			}
		}
	}
	walk(v)
	return strings.Join(out, "\n")
}

// tagged is the text between <name> and </name>, or "".
func tagged(s, name string) string {
	open, end := "<"+name+">", "</"+name+">"
	i := strings.Index(s, open)
	if i < 0 {
		return ""
	}
	s = s[i+len(open):]
	if j := strings.Index(s, end); j >= 0 {
		s = s[:j]
	}
	return s
}

// ---------------------------------------------------------------- drawing

// bullet marks what Claude said and did. Claude Code draws ⏺ on macOS and ● on
// other systems, where fonts often lack ⏺.
var bullet = map[bool]string{true: "⏺", false: "●"}[runtime.GOOS == "darwin"]

type tview struct {
	o      viewOpts
	dir    string // the session's folder beside its transcript, for subagents
	depth  int    // how many subagents deep this drawing is
	w      int
	cwd    string
	md     *glamour.TermRenderer
	prompt lipgloss.Style // your messages, on a shaded background
	bang   lipgloss.Style
	ok     lipgloss.Style
	fail   lipgloss.Style
	warn   lipgloss.Style
	claude lipgloss.Style
	think  lipgloss.Style
	strike lipgloss.Style

	// diffs: the shade of an added and a removed line, a stronger one for
	// the words that changed, and the colours for code
	addBg, addWord, delBg, delWord color.Color
	chroma                         *chroma.Style
}

func newTView(o viewOpts, cwd string) *tview {
	ld := lipgloss.LightDark(o.dark)
	v := &tview{
		o:      o,
		w:      max(o.width, 20),
		cwd:    cwd,
		prompt: lipgloss.NewStyle().Background(ld(lipgloss.Color("#ececec"), lipgloss.Color("#373737"))),
		bang:   lipgloss.NewStyle().Foreground(lipgloss.Color("5")).Bold(true),
		ok:     lipgloss.NewStyle().Foreground(lipgloss.Color("2")),
		fail:   lipgloss.NewStyle().Foreground(lipgloss.Color("1")),
		warn:   lipgloss.NewStyle().Foreground(lipgloss.Color("3")),
		claude: lipgloss.NewStyle().Foreground(lipgloss.Color("#d77757")),
		think:  lipgloss.NewStyle().Foreground(lipgloss.Color("8")).Italic(true),
		strike: lipgloss.NewStyle().Foreground(lipgloss.Color("8")).Strikethrough(true),

		addBg:   ld(lipgloss.Color("#dafbe1"), lipgloss.Color("#1d3d26")),
		addWord: ld(lipgloss.Color("#9be9a8"), lipgloss.Color("#2e7a40")),
		delBg:   ld(lipgloss.Color("#ffebe9"), lipgloss.Color("#4b1f26")),
		delWord: ld(lipgloss.Color("#ffaba8"), lipgloss.Color("#8f2d3b")),
		chroma:  chromaStyle(o.dark),
	}
	v.md, _ = glamour.NewTermRenderer(glamour.WithStyles(mdStyle(o.dark)), glamour.WithWordWrap(v.w-2))
	return v
}

// mdStyle is glamour's own style without its page margins and with headings
// as bold text, the way Claude Code prints them, instead of "## Heading".
func mdStyle(dark bool) gansi.StyleConfig {
	s := styles.LightStyleConfig
	if dark {
		s = styles.DarkStyleConfig
	}
	zero := uint(0)
	s.Document.Margin = &zero
	s.Document.BlockPrefix, s.Document.BlockSuffix = "", ""
	s.Document.Color = nil // the terminal's own text colour
	s.Heading.Color = nil
	code := "#5769f7" // inline code: coloured, not boxed
	if dark {
		code = "#b1b9f9"
	}
	s.Code.Prefix, s.Code.Suffix = "", ""
	s.Code.Color, s.Code.BackgroundColor = &code, nil
	for _, h := range []*gansi.StyleBlock{&s.H1, &s.H2, &s.H3, &s.H4, &s.H5, &s.H6} {
		h.Prefix, h.Suffix = "", ""
		h.Color, h.BackgroundColor = nil, nil
	}
	return s
}

func (v *tview) render(it any) []string {
	switch it := it.(type) {
	case promptItem:
		return v.promptLines(">", dimStyle, it.text)
	case bashItem:
		return v.promptLines("!", v.bang, it.text)
	case commandItem:
		return v.promptLines(">", dimStyle, it.text)
	case outputItem:
		st := plainStyle
		if it.failed {
			st = v.fail
		}
		return v.result(v.styled(v.fold(v.wrap(it.text, v.w-5), 3), st))
	case textItem:
		return v.dotted(plainStyle.Render(bullet), v.markdown(it.text, v.w-2))
	case thinkingItem:
		lines := []string{v.think.Render("✻ Thinking…")}
		for _, l := range v.wrap(it.text, v.w-2) {
			lines = append(lines, "  "+v.think.Render(l))
		}
		return lines
	case toolItem:
		return v.tool(it.call)
	case interruptItem:
		return v.result([]string{v.fail.Render("Interrupted · What should Claude do instead?")})
	case apiErrorItem:
		t := strings.TrimSpace(it.text)
		if !strings.HasPrefix(t, "API Error") {
			t = "API Error: " + t
		}
		return v.result(v.styled(v.fold(v.wrap(t, v.w-5), 3), v.fail))
	case taskItem:
		dot := v.ok
		if !it.ok {
			dot = v.fail
		}
		return v.dotted(dot.Render(bullet), v.wrap(it.text, v.w-2))
	case noteItem:
		st := dimStyle
		if it.warn {
			st = v.warn
		}
		return v.styled(v.wrap(it.text, v.w), st)
	case compactItem:
		lines := []string{dimStyle.Render("✻ Conversation compacted")}
		if v.o.verbose && it.summary != "" {
			for _, l := range v.wrap(it.summary, v.w-2) {
				lines = append(lines, "  "+dimStyle.Render(l))
			}
		}
		return lines
	case hiddenItem:
		return v.styled(v.wrap(it.text, v.w), dimStyle)
	}
	return nil
}

// promptLines draws what was typed on the shaded background Claude Code
// gives it. Pasted text inside it is dimmed.
func (v *tview) promptLines(mark string, markStyle lipgloss.Style, text string) []string {
	var lines []string
	pasted := false
	for _, src := range strings.Split(clean(text), "\n") {
		if m := pasteOpen.FindStringSubmatchIndex(src); m != nil {
			pasted, src = true, src[m[1]:]
			if strings.TrimSpace(src) == "" {
				continue
			}
		}
		if pasteClose.MatchString(src) {
			pasted = false
			continue
		}
		st := v.prompt
		if pasted {
			st = st.Foreground(lipgloss.Color("8"))
		}
		for _, l := range wrapLine(src, v.w-2) {
			lines = append(lines, st.Render(l+strings.Repeat(" ", max(v.w-2-ansi.StringWidth(l), 0))))
		}
	}
	for len(lines) > 0 && strings.TrimSpace(ansi.Strip(lines[len(lines)-1])) == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) == 0 {
		return nil
	}
	pad := v.prompt.Render("  ")
	for i := range lines {
		if i == 0 {
			lines[i] = markStyle.Inherit(v.prompt).Render(mark) + v.prompt.Render(" ") + lines[i]
		} else {
			lines[i] = pad + lines[i]
		}
	}
	return lines
}

var (
	pasteOpen  = regexp.MustCompile(`^<pasted_content id="[^"]*">`)
	pasteClose = regexp.MustCompile(`^</pasted_content( id="[^"]*")?>\s*$`)
)

// dotted puts the dot before the first line and indents the rest under it.
func (v *tview) dotted(dot string, body []string) []string {
	if len(body) == 0 {
		return nil
	}
	out := make([]string, len(body))
	for i, l := range body {
		if i == 0 {
			out[i] = dot + " " + l
		} else {
			out[i] = "  " + l
		}
	}
	return out
}

// result hangs lines under the item above it, after "⎿".
func (v *tview) result(lines []string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		if i == 0 {
			out[i] = "  " + dimStyle.Render("⎿") + "  " + l
		} else {
			out[i] = "     " + l
		}
	}
	return out
}

func (v *tview) styled(lines []string, st lipgloss.Style) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		if strings.HasPrefix(l, foldMark) {
			out[i] = dimStyle.Render(l)
		} else {
			out[i] = st.Render(l)
		}
	}
	return out
}

const foldMark = "… +"

// fold keeps the first n lines unless the view is verbose.
func (v *tview) fold(lines []string, n int) []string {
	if v.o.verbose || len(lines) <= n+1 {
		return lines
	}
	return append(lines[:n:n], fmt.Sprintf("%s%d lines", foldMark, len(lines)-n))
}

// wrap cleans text and breaks it into lines of at most w columns.
func (v *tview) wrap(text string, w int) []string {
	text = strings.Trim(clean(text), "\n")
	if text == "" {
		return nil
	}
	var out []string
	for _, l := range strings.Split(text, "\n") {
		out = append(out, wrapLine(l, w)...)
	}
	return out
}

func wrapLine(l string, w int) []string {
	l = strings.TrimRight(l, " ")
	if l == "" {
		return []string{""}
	}
	return strings.Split(ansi.Wrap(l, max(w, 10), ""), "\n")
}

// clean takes out what a transcript can hold but a terminal should not get:
// escape sequences and control characters. Tabs become spaces, and of a line
// redrawn with carriage returns only the last state is kept.
func clean(s string) string {
	s = ansi.Strip(strings.ReplaceAll(s, "\r\n", "\n"))
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		if j := strings.LastIndex(strings.TrimRight(l, "\r"), "\r"); j >= 0 {
			l = l[j+1:]
		}
		lines[i] = strings.Map(func(r rune) rune {
			if r != '\t' && (r < ' ' || r == 0x7f || (r >= 0x80 && r < 0xa0)) {
				return -1
			}
			return r
		}, l)
	}
	return strings.ReplaceAll(strings.Join(lines, "\n"), "\t", "    ")
}

func (v *tview) markdown(text string, w int) []string {
	text = strings.TrimSpace(clean(text))
	if v.md != nil {
		if out, err := v.md.Render(text); err == nil {
			lines := strings.Split(out, "\n")
			for i, l := range lines {
				lines[i] = strings.TrimRight(l, " ")
			}
			for len(lines) > 0 && ansi.Strip(lines[0]) == "" {
				lines = lines[1:]
			}
			for len(lines) > 0 && ansi.Strip(lines[len(lines)-1]) == "" {
				lines = lines[:len(lines)-1]
			}
			return lines
		}
	}
	return v.wrap(text, w)
}

// ---------------------------------------------------------------- tools

func (v *tview) tool(c *toolCall) []string {
	name, args := v.toolTitle(c)
	dot := dimStyle.Render(bullet) // no result: still running, or cut off
	if c.res != nil {
		dot = v.ok.Render(bullet)
		if c.res.isError {
			dot = v.fail.Render(bullet)
		}
	}
	head := boldStyle.Render(name)
	if args != "" {
		head += "(" + clean(args) + ")"
	}
	headLines := strings.Split(ansi.Wrap(head, v.w-2, ""), "\n")
	if !v.o.verbose && len(headLines) > 3 {
		headLines = append(headLines[:3:3], dimStyle.Render("…"))
	}
	return append(v.dotted(dot, headLines), v.toolBody(c)...)
}

// toolTitle is the name Claude Code shows for a call and what goes in its
// parentheses.
func (v *tview) toolTitle(c *toolCall) (string, string) {
	in := map[string]any{}
	_ = json.Unmarshal(c.input, &in)
	str := func(k string) string { s, _ := in[k].(string); return s }
	switch c.name {
	case "Bash":
		return "Bash", str("command")
	case "Read":
		return "Read", v.rel(str("file_path"))
	case "Edit", "MultiEdit":
		return "Update", v.rel(str("file_path"))
	case "Write":
		var r struct{ Type string }
		if c.res != nil && json.Unmarshal(c.res.meta, &r) == nil && r.Type == "update" {
			return "Update", v.rel(str("file_path"))
		}
		return "Write", v.rel(str("file_path"))
	case "NotebookEdit":
		return "Edit Notebook", v.rel(str("notebook_path"))
	case "Grep", "Glob":
		args := "pattern: " + quote(str("pattern"))
		if p := str("path"); p != "" {
			args += ", path: " + quote(v.rel(p))
		}
		return "Search", args
	case "WebFetch":
		return "Fetch", str("url")
	case "WebSearch":
		return "Web Search", quote(str("query"))
	case "Agent", "Task":
		name := str("subagent_type")
		if name == "" || name == "general-purpose" {
			name = c.name
		}
		return name, str("description")
	case "Skill":
		return "Skill", str("skill")
	case "TodoWrite":
		return "Update Todos", ""
	case "AskUserQuestion":
		if c.res != nil && !c.res.isError {
			return "User answered Claude's questions:", ""
		}
		return "AskUserQuestion", ""
	case "ExitPlanMode":
		switch {
		case c.res == nil:
			return "Claude's plan", ""
		case c.res.isError:
			return "User rejected Claude's plan:", ""
		}
		return "User approved Claude's plan:", ""
	}
	name := c.name
	if rest, ok := strings.CutPrefix(name, "mcp__"); ok {
		if server, tool, ok := strings.Cut(rest, "__"); ok {
			name = server + " - " + tool + " (MCP)"
		}
	}
	return name, argList(c.input)
}

// argList is a call's input as `key: value`, in the order it was written.
func argList(raw json.RawMessage) string {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return ""
	}
	var args []string
	for dec.More() {
		k, err := dec.Token()
		if err != nil {
			break
		}
		var val json.RawMessage
		if dec.Decode(&val) != nil {
			break
		}
		var buf bytes.Buffer
		if json.Compact(&buf, val) != nil {
			buf.Write(val)
		}
		args = append(args, fmt.Sprintf("%v: %s", k, buf.String()))
	}
	return strings.Join(args, ", ")
}

func quote(s string) string {
	b, err := compactJSON(s)
	if err != nil {
		return `"` + s + `"`
	}
	return string(b)
}

// rel is a path as Claude Code shows it: relative inside the project.
func (v *tview) rel(p string) string {
	if v.cwd != "" && strings.HasPrefix(p, v.cwd+"/") {
		return p[len(v.cwd)+1:]
	}
	return tildify(p)
}

func (v *tview) toolBody(c *toolCall) []string {
	in := map[string]any{}
	_ = json.Unmarshal(c.input, &in)

	switch c.name {
	case "TodoWrite": // the list itself, whatever came back
		return v.result(v.todos(in["todos"]))
	case "ExitPlanMode":
		plan, _ := in["plan"].(string)
		return v.result(v.markdown(plan, v.w-5))
	}
	r := c.res
	if r == nil {
		return nil
	}
	if r.isError {
		return v.result(v.toolError(r.text))
	}

	full := func() []string { // what the tool returned, folded unless verbose
		lines := v.fold(v.wrap(r.text, v.w-5), 3)
		if len(lines) == 0 {
			return []string{dimStyle.Render("(No content)")}
		}
		return v.styled(lines, plainStyle)
	}
	summary := func(s string) []string { // a summary line; verbose adds the output
		lines := []string{s}
		if v.o.verbose {
			lines = append(lines, v.wrap(r.text, v.w-5)...)
		}
		return v.result(lines)
	}

	switch c.name {
	case "Bash":
		var m struct {
			Stdout, Stderr   string
			Interrupted      bool
			BackgroundTaskID string `json:"backgroundTaskId"`
		}
		if json.Unmarshal(r.meta, &m) != nil {
			return v.result(full())
		}
		out := v.wrap(m.Stdout, v.w-5)
		errOut := v.wrap(m.Stderr, v.w-5)
		var lines []string
		lines = append(lines, v.styled(out, plainStyle)...)
		lines = append(lines, v.styled(errOut, v.fail)...)
		if !v.o.verbose && len(lines) > 4 {
			lines = append(lines[:3:3], dimStyle.Render(fmt.Sprintf("%s%d lines", foldMark, len(lines)-3)))
		}
		switch {
		case m.Interrupted:
			lines = append(lines, v.fail.Render("Interrupted"))
		case m.BackgroundTaskID != "" && len(lines) == 0:
			lines = append(lines, dimStyle.Render("Running in the background"))
		case len(lines) == 0:
			lines = append(lines, dimStyle.Render("(No content)"))
		}
		return v.result(lines)

	case "Read":
		var m struct {
			Type string
			File struct {
				NumLines     int
				OriginalSize int64
				Count        int
			}
		}
		if json.Unmarshal(r.meta, &m) != nil {
			return v.result(full())
		}
		switch m.Type {
		case "text":
			return summary(fmt.Sprintf("Read %s", plural(m.File.NumLines, "line")))
		case "image":
			return v.result([]string{"Read image (" + fmtBytes(m.File.OriginalSize) + ")"})
		case "pdf":
			return v.result([]string{"Read PDF (" + fmtBytes(m.File.OriginalSize) + ")"})
		case "parts":
			return v.result([]string{"Read " + plural(m.File.Count, "page")})
		case "notebook":
			return summary("Read notebook")
		}
		return v.result(full())

	case "Edit", "MultiEdit", "Write":
		return v.result(v.edit(c, r))

	case "Grep", "Glob":
		var m struct {
			Mode     string
			NumFiles int
			NumLines int
		}
		if json.Unmarshal(r.meta, &m) != nil {
			return v.result(full())
		}
		if m.Mode == "content" {
			return summary("Found " + plural(m.NumLines, "line"))
		}
		return summary("Found " + plural(m.NumFiles, "file"))

	case "WebFetch":
		var m struct {
			Bytes    int64
			Code     int
			CodeText string
		}
		if json.Unmarshal(r.meta, &m) != nil || m.Code == 0 {
			return v.result(full())
		}
		return summary(fmt.Sprintf("Received %s (%d %s)", fmtBytes(m.Bytes), m.Code, m.CodeText))

	case "WebSearch":
		var m struct {
			SearchCount     int
			DurationSeconds float64
		}
		if json.Unmarshal(r.meta, &m) != nil {
			return v.result(full())
		}
		return summary(fmt.Sprintf("Did %s in %s", plural(max(m.SearchCount, 1), "search"),
			fmtDuration(time.Duration(m.DurationSeconds*float64(time.Second)))))

	case "Agent", "Task":
		var m struct {
			Status            string
			AgentID           string `json:"agentId"`
			TotalToolUseCount int
			TotalTokens       int
			TotalDurationMs   int64
		}
		if json.Unmarshal(r.meta, &m) != nil {
			return v.result(full())
		}
		if m.Status == "async_launched" {
			return v.result([]string{dimStyle.Render("Running in the background")})
		}
		line := fmt.Sprintf("Done (%s · %s tokens · %s)", plural(m.TotalToolUseCount, "tool use"),
			fmtTokens(m.TotalTokens), fmtDuration(time.Duration(m.TotalDurationMs)*time.Millisecond))
		lines := []string{line}
		if v.o.verbose { // what it did, step by step, or else its report
			if sub := v.subagent(m.AgentID); len(sub) > 0 {
				lines = append(lines, sub...)
			} else {
				lines = append(lines, v.markdown(r.text, v.w-5)...)
			}
		}
		return v.result(lines)

	case "Skill": // a forked skill runs in a subagent of its own
		var m struct {
			AgentID string `json:"agentId"`
		}
		lines := full()
		if v.o.verbose && json.Unmarshal(r.meta, &m) == nil {
			if sub := v.subagent(m.AgentID); len(sub) > 0 {
				lines = append(v.styled(v.wrap(r.text, v.w-5), plainStyle), sub...)
			}
		}
		return v.result(lines)

	case "AskUserQuestion":
		var m struct {
			Questions []struct{ Question string }
			Answers   map[string]string
		}
		if json.Unmarshal(r.meta, &m) != nil || len(m.Answers) == 0 {
			return v.result(full())
		}
		var lines []string
		for _, q := range m.Questions {
			if a, ok := m.Answers[q.Question]; ok {
				lines = append(lines, v.wrap("· "+q.Question+" → "+a, v.w-5)...)
			}
		}
		return v.result(lines)
	}
	return v.result(full())
}

// rejected starts the result of a tool call you refused.
const rejected = "The user doesn't want to proceed with this tool use"

// toolError is a failed call: a refusal by you, or the tool's own error.
func (v *tview) toolError(text string) []string {
	if strings.HasPrefix(text, rejected) {
		lines := []string{v.fail.Render("Rejected by you")}
		if _, said, ok := strings.Cut(text, "the user said:"); ok {
			for _, l := range v.fold(v.wrap(said, v.w-5), 3) {
				lines = append(lines, dimStyle.Render(l))
			}
		}
		return lines
	}
	text = strings.TrimSpace(strings.NewReplacer("<tool_use_error>", "", "</tool_use_error>", "").Replace(text))
	if text == "" {
		text = "Error"
	}
	return v.styled(v.fold(v.wrap(text, v.w-5), 3), v.fail)
}

type hunk struct {
	OldStart, OldLines, NewStart, NewLines int
	Lines                                  []string
}

// edit is an Edit or Write result: the diff, or the start of a new file.
func (v *tview) edit(c *toolCall, r *toolResult) []string {
	var m struct {
		Type            string
		FilePath        string
		Content         string
		StructuredPatch []hunk
	}
	if json.Unmarshal(r.meta, &m) != nil {
		lines := v.fold(v.wrap(r.text, v.w-5), 3)
		return v.styled(lines, plainStyle)
	}
	path := v.rel(m.FilePath)
	if m.Type == "create" {
		body := strings.Split(strings.TrimSuffix(clean(m.Content), "\n"), "\n")
		lines := []string{fmt.Sprintf("Wrote %s to %s", plural(len(body), "line"), boldStyle.Render(path))}
		nw := len(fmt.Sprint(len(body)))
		shown := body
		if !v.o.verbose && len(body) > 10 {
			shown = body[:10]
		}
		fg := v.syntax(m.FilePath, shown)
		for i, l := range shown {
			cl := codeLine{sign: ' ', num: i + 1, text: []rune(l), fg: pick(fg, i)}
			lines = append(lines, v.drawCode(cl, nw, v.w-5-nw-1, " ")...)
		}
		if len(shown) < len(body) {
			lines = append(lines, dimStyle.Render(fmt.Sprintf("%s%d lines", foldMark, len(body)-len(shown))))
		}
		return lines
	}
	if len(m.StructuredPatch) == 0 {
		return v.styled(v.fold(v.wrap(r.text, v.w-5), 3), plainStyle)
	}

	adds, dels, top := 0, 0, 0
	for _, h := range m.StructuredPatch {
		top = max(top, h.OldStart+h.OldLines, h.NewStart+h.NewLines)
		for _, l := range h.Lines {
			switch {
			case strings.HasPrefix(l, "+"):
				adds++
			case strings.HasPrefix(l, "-"):
				dels++
			}
		}
	}
	var what []string
	if adds > 0 {
		what = append(what, plural(adds, "addition"))
	}
	if dels > 0 {
		what = append(what, plural(dels, "removal"))
	}
	head := "Updated " + boldStyle.Render(path)
	if len(what) > 0 {
		head += " with " + strings.Join(what, " and ")
	}
	lines := []string{head}

	nw := len(fmt.Sprint(top))
	var diff []string
	for hi, h := range m.StructuredPatch {
		if hi > 0 {
			diff = append(diff, dimStyle.Render(strings.Repeat(" ", nw)+"  ⋮"))
		}
		for _, l := range v.codeLines(m.FilePath, h) {
			diff = append(diff, v.drawCode(l, nw, v.w-5-nw-1, string(l.sign)+" ")...)
		}
	}
	if !v.o.verbose && len(diff) > 60 {
		diff = append(diff[:50:50], dimStyle.Render(fmt.Sprintf("%s%d lines", foldMark, len(diff)-50)))
	}
	return append(lines, diff...)
}

func (v *tview) todos(raw any) []string {
	list, _ := raw.([]any)
	var lines []string
	for _, t := range list {
		todo, _ := t.(map[string]any)
		content, _ := todo["content"].(string)
		status, _ := todo["status"].(string)
		for j, l := range wrapLine(clean(content), v.w-7) {
			box := "☐ "
			if status == "completed" {
				box = "☒ "
			}
			if j > 0 {
				box = "  "
			}
			switch status {
			case "completed":
				l = v.strike.Render(l)
			case "in_progress":
				l = boldStyle.Render(l)
			}
			lines = append(lines, box+l)
		}
	}
	return lines
}

func plural(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	if strings.HasSuffix(what, "ch") {
		return fmt.Sprintf("%d %ses", n, what)
	}
	return fmt.Sprintf("%d %ss", n, what)
}

func fmtDuration(d time.Duration) string {
	s := int(d.Round(time.Second) / time.Second)
	switch {
	case s < 60:
		return fmt.Sprintf("%ds", s)
	case s < 3600:
		return fmt.Sprintf("%dm %ds", s/60, s%60)
	}
	return fmt.Sprintf("%dh %dm", s/3600, s%3600/60)
}

// fmtBytes is a size the way Claude Code writes it: 140.3KB.
func fmtBytes(n int64) string {
	s := fmtSize(n)
	if !strings.HasSuffix(s, "B") {
		s += "B"
	}
	return s
}

func fmtTokens(n int) string {
	if n < 1000 {
		return fmt.Sprint(n)
	}
	return fmt.Sprintf("%.1fk", float64(n)/1000)
}
