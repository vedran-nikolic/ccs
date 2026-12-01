// Copyright 2026 Proxi projekt d.o.o.
// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/list"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"
)

var (
	dimStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	liveStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	busyStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("3"))
	waitStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("5"))
	idStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("6"))
	renamedStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("3"))
	cursorStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("5")).Bold(true)
	boldStyle    = lipgloss.NewStyle().Bold(true)
	plainStyle   = lipgloss.NewStyle()
	warnStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("1")).Bold(true)
	noteStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("3"))
	matchStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("0")).Background(lipgloss.Color("3"))
	youStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("5")).Bold(true)
	claudeStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("4")).Bold(true)

	// The key hints at the bottom. bubbles defaults to fixed dark greys that
	// almost vanish on a dark background; the terminal's own palette stays
	// readable on any theme: keys in the normal text colour, the rest in the
	// grey used for dates.
	helpStyles = help.Styles{
		ShortKey:       plainStyle,
		ShortDesc:      dimStyle,
		ShortSeparator: dimStyle,
		Ellipsis:       dimStyle,
		FullKey:        plainStyle,
		FullDesc:       dimStyle,
		FullSeparator:  dimStyle,
	}
)

// ---------------------------------------------------------------- list rows

type projectItem struct{ p *Project }
type sessionItem struct{ s *Session }

// hitItem is a search result: a session and where it mentions the query.
type hitItem struct {
	s     *Session
	p     *Project
	hit   Hit
	query string
	tools bool // tool output was searched too
}

func (i projectItem) FilterValue() string { return i.p.Name() }
func (i sessionItem) FilterValue() string {
	v := i.s.Title + " " + i.s.FirstPrompt + " " + i.s.ID
	if i.s.Empty() {
		v += " (empty)" // so /(empty) lists them
	}
	return v
}
func (i hitItem) FilterValue() string {
	return i.s.Label() + " " + i.p.Name() + " " + i.s.ID
}

// liveDot marks a session open in a running Claude Code: green when it is
// idle (your turn), yellow while it works, magenta when it waits on a prompt.
func liveDot(live bool, status string) string {
	switch {
	case !live:
		return " "
	case status == "busy":
		return busyStyle.Render("●")
	case status == "waiting":
		return waitStyle.Render("●")
	}
	return liveStyle.Render("●")
}

func sessionTitle(s *Session, sel bool) string {
	if s.Empty() { // nothing said: one to clear out
		t := "empty"
		if s.Title != "" {
			t = s.Title + " · empty"
		}
		return dimStyle.Italic(true).Render("∅ " + t)
	}
	switch s.Kind {
	case Renamed:
		return renamedStyle.Bold(sel).Render("✎ " + s.Title)
	case AITitle:
		return plainStyle.Bold(sel).Render("  " + s.Title)
	}
	return dimStyle.Render("  " + s.Label())
}

type rowDelegate struct {
	height int
	dim    bool // the preview has the keys: the cursor bar is greyed
}

func (d rowDelegate) Height() int                       { return d.height }
func (rowDelegate) Spacing() int                        { return 0 }
func (rowDelegate) Update(tea.Msg, *list.Model) tea.Cmd { return nil }

func (d rowDelegate) Render(w io.Writer, m list.Model, index int, item list.Item) {
	sel := index == m.Index()
	prefix := "  "
	switch {
	case sel && d.dim:
		prefix = dimStyle.Render("▌") + " "
	case sel:
		prefix = cursorStyle.Render("▌") + " "
	}
	width := max(m.Width()-2, 0)

	var line string
	switch it := item.(type) {
	case projectItem:
		p := it.p
		live, status := p.Live()
		line = fmt.Sprintf("%s %s  %s  %s", liveDot(live, status),
			idStyle.Render(fmt.Sprintf("%3d", len(p.Sessions))),
			dimStyle.Render(fmtTime(p.Modified())), plainStyle.Bold(sel).Render(p.Name()))
	case sessionItem:
		s := it.s
		line = fmt.Sprintf("%s %s  %s  %s  %s", liveDot(s.LivePID != 0, s.LiveStatus), idStyle.Render(s.ID),
			dimStyle.Render(fmtTime(s.Modified)), dimStyle.Render(fmt.Sprintf("%6s", fmtSize(s.Size))),
			sessionTitle(s, sel))
	case hitItem: // two lines: the session, then where it mentions the query
		s := it.s
		line = fmt.Sprintf("%s %s  %s  %s  %s", liveDot(s.LivePID != 0, s.LiveStatus),
			dimStyle.Render(fmtTime(s.Modified)), idStyle.Render(fmt.Sprintf("%3d×", it.hit.Count)),
			sessionTitle(s, sel), dimStyle.Render("· "+it.p.Name()))
		fmt.Fprintln(w, prefix+ansi.Truncate(line, width, "…"))
		prefix, line = "  ", "    "+snippet(it.hit.Context, it.query, max(width-4, 0))
	}
	fmt.Fprint(w, prefix+ansi.Truncate(line, width, "…"))
}

// snippet is one line of the text around a match, with the match marked.
func snippet(context, query string, width int) string {
	text := []rune(strings.Join(strings.Fields(context), " "))
	q := []rune(strings.Join(strings.Fields(query), " "))
	at := max(indexFold(text, q), 0)
	if lead := width / 3; at > lead { // keep the match in the first third
		text = append([]rune("…"), text[at-lead:]...)
	}
	return highlight(ansi.Truncate(string(text), width, "…"), string(q), dimStyle)
}

// indexFold is strings.Index ignoring case, counted in runes.
func indexFold(text, q []rune) int {
	if len(q) == 0 {
		return -1
	}
	for i := 0; i+len(q) <= len(text); i++ {
		if strings.EqualFold(string(text[i:i+len(q)]), string(q)) {
			return i
		}
	}
	return -1
}

// highlightStyled marks every mention of query in a line that is already
// styled, keeping the styles around each mention.
func highlightStyled(line, query string) string {
	re, err := regexp.Compile("(?i)" + regexp.QuoteMeta(query))
	plain := ansi.Strip(line)
	if query == "" || err != nil {
		return line
	}
	locs := re.FindAllStringIndex(plain, -1)
	if len(locs) == 0 {
		return line
	}
	var b strings.Builder
	at := 0 // in cells
	for _, loc := range locs {
		from, to := ansi.StringWidth(plain[:loc[0]]), ansi.StringWidth(plain[:loc[1]])
		b.WriteString(ansi.Cut(line, at, from))
		b.WriteString(matchStyle.Render(plain[loc[0]:loc[1]]))
		at = to
	}
	b.WriteString(ansi.TruncateLeft(line, at, ""))
	return b.String()
}

// highlight renders text in base with every mention of query marked.
func highlight(text, query string, base lipgloss.Style) string {
	re, err := regexp.Compile("(?i)" + regexp.QuoteMeta(query))
	if query == "" || err != nil {
		return base.Render(text)
	}
	var b strings.Builder
	last := 0
	for _, loc := range re.FindAllStringIndex(text, -1) {
		b.WriteString(base.Render(text[last:loc[0]]))
		b.WriteString(matchStyle.Render(text[loc[0]:loc[1]]))
		last = loc[1]
	}
	b.WriteString(base.Render(text[last:]))
	return b.String()
}

func newList(title string, rows int, short, full []key.Binding) list.Model {
	l := list.New(nil, rowDelegate{height: rows}, 0, 0)
	l.Title = title
	l.DisableQuitKeybindings() // q, Esc and ←/→ are handled in Update
	l.Help.Styles = helpStyles
	l.KeyMap.PrevPage = key.NewBinding(key.WithKeys("pgup", "b"), key.WithHelp("pgup", "prev page"))
	l.KeyMap.NextPage = key.NewBinding(key.WithKeys("pgdown", "f"), key.WithHelp("pgdn", "next page"))
	l.AdditionalShortHelpKeys = func() []key.Binding { return short }
	l.AdditionalFullHelpKeys = func() []key.Binding { return full }
	return l
}

var (
	keyOpen    = key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "open"))
	keyView    = key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "view"))
	keyAll     = key.NewBinding(key.WithKeys("v"), key.WithHelp("v", "view in full"))
	keyRead    = key.NewBinding(key.WithKeys("tab"), key.WithHelp("tab", "scroll the preview"))
	keyStyle   = key.NewBinding(key.WithKeys("m"), key.WithHelp("m", "preview as text or Claude Code"))
	keyResume  = key.NewBinding(key.WithKeys("c"), key.WithHelp("c", "resume"))
	keySearch  = key.NewBinding(key.WithKeys("s"), key.WithHelp("s", "search all"))
	keyPreview = key.NewBinding(key.WithKeys("p"), key.WithHelp("p", "preview"))
	keySide    = key.NewBinding(key.WithKeys("P"), key.WithHelp("P", "move preview"))
	keyCode    = key.NewBinding(key.WithKeys("o"), key.WithHelp("o", "VS Code"))
	keyDelete  = key.NewBinding(key.WithKeys("D"), key.WithHelp("D", "delete"))
	keyTag     = key.NewBinding(key.WithKeys("t"), key.WithHelp("t", "tag "+OpenTag))
	keyName    = key.NewBinding(key.WithKeys("n"), key.WithHelp("n", "rename"))
	keyBack    = key.NewBinding(key.WithKeys("left"), key.WithHelp("←", "back"))
	keyRescan  = key.NewBinding(key.WithKeys("r"), key.WithHelp("r", "rescan"))
	keyQuit    = key.NewBinding(key.WithKeys("q"), key.WithHelp("q", "quit"))
)

// ---------------------------------------------------------------- model

type screen int

const (
	projectsScreen screen = iota
	sessionsScreen
	resultsScreen // sessions that mention the search text
)

// placement is where the preview pane goes.
type placement int

const (
	placeAuto   placement = iota // right in a wide window, otherwise below
	placeRight                   // beside the list
	placeBottom                  // under the list
	placeNone                    // not shown
)

// parsePlacement reads the value of -preview.
func parsePlacement(s string) (place placement, show, ok bool) {
	switch s {
	case "auto":
		return placeAuto, true, true
	case "right":
		return placeRight, true, true
	case "bottom":
		return placeBottom, true, true
	case "off":
		return placeAuto, false, true
	}
	return placeAuto, true, false
}

type model struct {
	projects []*Project
	cur      *Project // project whose sessions are shown
	screen   screen
	projList list.Model
	sessList list.Model
	hitList  list.Model
	confirm  *Session // pending delete, waiting for y/N
	naming   *Session // being renamed: its new title is typed into input
	footer   string
	gen      int // bumped by every delete, so a scan started before it is dropped

	asking      bool   // typing a search in the bottom line
	input       string // what has been typed
	searching   bool
	searchHere  bool     // the next search looks in one project only
	searchTools bool     // and in tool calls and output too
	query       string   // the search the results are for
	queryIn     *Project // the project those results are limited to, or nil
	queryTools  bool     // they include tool calls and output
	from        screen   // where the search was started, for going back

	width, height int
	dark          bool                // the terminal's background, for the colours of the viewer
	preview       bool                // the preview pane is wanted
	place         placement           // where: placeAuto until P or -preview picks a side
	pvKey         string              // what pvLines was built for
	pvLines       []string            // its content
	reading       bool                // Tab gave the preview the keys
	rd            reader              // what it reads then
	claudeView    bool                // the preview draws sessions as Claude Code does, not as text
	drawings      map[string]rendered // sessions drawn for the preview, by drawKey
}

// reader is the preview while it has the keys: the whole conversation of the
// selected session, scrolled with the arrow keys, and so with the mouse wheel,
// which terminals turn into arrow keys.
type reader struct {
	id         string // the session
	size       int64  // its transcript's size when read; it grows while Claude Code works
	msgs       []message
	query      string // from a search: marked, and the first message with it shown
	tools      bool   // that search took in tool output
	seek       bool   // still to scroll to that message
	w          int    // the width lines were wrapped for
	claudeView bool   // and the style they were drawn in
	lines      []string
	of         []int // the message (its N) each line belongs to
	top        int   // the first line shown
	end        bool  // kept at the end, so new messages scroll in
}

// The lists follow what other terminals do: every refreshEvery the session
// folders are checked again. That is a stat per transcript plus a read of
// whatever was appended (see scanSession), so it stays cheap with thousands
// of sessions. Polling, not file watching: on macOS a watcher holds a file
// descriptor per transcript, and it would fire constantly for a session that
// is being written.
const refreshEvery = 2 * time.Second

type tickMsg struct{}

func tick() tea.Cmd {
	return tea.Tick(refreshEvery, func(time.Time) tea.Msg { return tickMsg{} })
}

type execDoneMsg struct {
	what string
	err  error
}

type rescannedMsg struct {
	projects []*Project
	err      error
	gen      int
	manual   bool // asked for with r, not the periodic refresh
}

type searchDoneMsg struct {
	query string
	hits  []Hit
	total int // sessions looked at
	took  time.Duration
	in    *Project // the project it was limited to, or nil
	tools bool     // tool calls and output were searched too
}

// scan reads the sessions in the background. The periodic one reuses what is
// already known; r reads every transcript from the start.
func (m *model) scan(manual bool) tea.Cmd {
	var known map[string]Session
	if !manual {
		known = knownSessions(m.projects)
	}
	gen := m.gen
	return func() tea.Msg {
		p, err := scanAll(known)
		return rescannedMsg{p, err, gen, manual}
	}
}

func (m *model) search(query string) tea.Cmd {
	in, tools := m.searchScope(), m.searchTools
	paths := map[string]string{}
	for _, p := range m.projects {
		if in != nil && p != in {
			continue
		}
		for _, s := range p.Sessions {
			paths[s.ID] = s.Path
		}
	}
	return func() tea.Msg {
		start := time.Now()
		hits := searchAll(paths, query, tools)
		return searchDoneMsg{query, hits, len(paths), time.Since(start), in, tools}
	}
}

// searchScope is the project a search looks in, when it is limited to one:
// the one open, or under the cursor, or the one the results are from.
func (m *model) searchScope() *Project {
	if !m.searchHere {
		return nil
	}
	switch m.screen {
	case projectsScreen:
		if it, ok := m.projList.SelectedItem().(projectItem); ok {
			return it.p
		}
	case resultsScreen:
		if m.queryIn != nil {
			return m.queryIn
		}
	}
	return m.cur
}

// searchWhat says what a search looks through.
func searchWhat(in *Project, tools bool) string {
	what := "all sessions"
	if in != nil {
		what = in.Name()
	}
	if tools {
		what += " and tool output"
	}
	return what
}

func newModel(projects []*Project, startIn string) model {
	keys := func(k ...key.Binding) []key.Binding { return k }
	m := model{
		projList: newList("Claude Code sessions", 1,
			keys(keyOpen, keySearch, keyQuit),
			keys(keyOpen, keySearch, keyPreview, keySide, keyRescan, keyQuit)),
		sessList: newList("", 1,
			keys(keyView, keyResume, keySearch, keyTag, keyDelete, keyBack),
			keys(keyView, keyAll, keyRead, keyStyle, keyResume, keyCode, keyTag, keyName, keyDelete, keySearch, keyPreview, keySide, keyBack, keyRescan, keyQuit)),
		hitList: newList("", 2,
			keys(keyView, keyResume, keySearch, keyBack),
			keys(keyView, keyAll, keyRead, keyStyle, keyResume, keyCode, keyTag, keyName, keyDelete, keySearch, keyPreview, keySide, keyBack, keyQuit)),
		preview:    true,
		dark:       true, // until the terminal says otherwise
		claudeView: true,
		drawings:   map[string]rendered{},
	}
	m.projList.SetStatusBarItemName("project", "projects")
	m.sessList.SetStatusBarItemName("session", "sessions")
	m.hitList.SetStatusBarItemName("session", "sessions")
	m.setProjects(projects)
	for _, p := range projects {
		if p.Dir == startIn {
			m.openProject(p)
		}
	}
	return m
}

func (m *model) setProjects(projects []*Project) tea.Cmd {
	m.projects = projects
	items := make([]list.Item, len(projects))
	for i, p := range projects {
		items[i] = projectItem{p}
	}
	return m.projList.SetItems(items)
}

func (m *model) openProject(p *Project) tea.Cmd {
	m.cur, m.screen = p, sessionsScreen
	m.sessList.Title = p.Name()
	m.sessList.ResetFilter()
	cmd := m.setSessions()
	m.sessList.Select(0)
	return cmd
}

func (m *model) setSessions() tea.Cmd {
	items := make([]list.Item, len(m.cur.Sessions))
	for i, s := range m.cur.Sessions {
		items[i] = sessionItem{s}
	}
	return m.sessList.SetItems(items)
}

// setHits shows search results, newest session first.
func (m *model) setHits(hits []Hit) tea.Cmd {
	byID := map[string]Hit{}
	for _, h := range hits {
		byID[h.ID] = h
	}
	var items []list.Item
	for _, p := range m.projects {
		for _, s := range p.Sessions {
			if h, ok := byID[s.ID]; ok {
				items = append(items, hitItem{s, p, h, m.query, m.queryTools})
			}
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		return items[i].(hitItem).s.Modified.After(items[j].(hitItem).s.Modified)
	})
	return m.hitList.SetItems(items)
}

// back leaves the current screen: results to where the search began, a
// project to the project list.
func (m *model) back() {
	switch m.screen {
	case resultsScreen:
		m.screen = m.from
		if m.screen == sessionsScreen && m.cur == nil {
			m.screen = projectsScreen
		}
	case sessionsScreen:
		m.screen = projectsScreen
		for i, p := range m.projects { // keep the cursor on the project we came from
			if p == m.cur && !m.projList.IsFiltered() {
				m.projList.Select(i)
			}
		}
	}
}

func (m *model) active() *list.Model {
	switch m.screen {
	case sessionsScreen:
		return &m.sessList
	case resultsScreen:
		return &m.hitList
	}
	return &m.projList
}

// selectedSession is the session under the cursor, on either screen that
// lists sessions.
func (m *model) selectedSession() *Session {
	switch it := m.active().SelectedItem().(type) {
	case sessionItem:
		return it.s
	case hitItem:
		return it.s
	}
	return nil
}

// refresh shows the result of a scan without disturbing what the user is
// doing: the cursor stays on the same project and session, and a filter or a
// pending delete prompt stays up.
func (m *model) refresh(projects []*Project) tea.Cmd {
	if sameShape(m.projects, projects) {
		// Nothing was added, removed or reordered: update the rows in place.
		// The lists keep their items, so nothing flickers.
		for i, p := range projects {
			for j, s := range p.Sessions {
				*m.projects[i].Sessions[j] = *s
			}
		}
		return nil
	}

	var selProj, selSess, selHit, curDir, confirmID, namingID string
	if it, ok := m.projList.SelectedItem().(projectItem); ok {
		selProj = it.p.Dir
	}
	if it, ok := m.sessList.SelectedItem().(sessionItem); ok {
		selSess = it.s.ID
	}
	if it, ok := m.hitList.SelectedItem().(hitItem); ok {
		selHit = it.s.ID
	}
	if m.cur != nil {
		curDir = m.cur.Dir
	}
	if m.confirm != nil {
		confirmID = m.confirm.ID
	}
	if m.naming != nil {
		namingID = m.naming.ID
	}

	// search results keep their hits and point at the new sessions
	var hits []Hit
	for _, it := range m.hitList.Items() {
		hits = append(hits, it.(hitItem).hit)
	}

	cmd := m.setProjects(projects)
	m.cur, m.confirm = nil, nil
	naming := m.naming != nil
	m.naming = nil
	for i, p := range projects {
		if p.Dir == selProj && !m.projList.IsFiltered() {
			m.projList.Select(i)
		}
		if p.Dir == curDir {
			m.cur = p
		}
		for _, s := range p.Sessions {
			if s.ID == confirmID {
				m.confirm = s
			}
			if s.ID == namingID {
				m.naming = s
			}
		}
	}
	if naming && m.naming == nil {
		m.footer = "not renamed: the session is gone"
	}
	clampCursor(&m.projList)

	cmd = tea.Batch(cmd, m.setHits(hits))
	for i, it := range m.hitList.Items() {
		if it.(hitItem).s.ID == selHit && !m.hitList.IsFiltered() {
			m.hitList.Select(i)
		}
	}
	clampCursor(&m.hitList)
	if m.screen == resultsScreen && len(m.hitList.Items()) == 0 {
		m.back()
	}

	if m.cur == nil { // the open project lost its last session
		if m.screen == sessionsScreen {
			m.screen = projectsScreen
		}
		return cmd
	}
	cmd = tea.Batch(cmd, m.setSessions())
	for i, s := range m.cur.Sessions {
		if s.ID == selSess && !m.sessList.IsFiltered() {
			m.sessList.Select(i)
		}
	}
	clampCursor(&m.sessList)
	return cmd
}

// sameShape reports whether two scans list the same sessions in the same order.
func sameShape(a, b []*Project) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Dir != b[i].Dir || len(a[i].Sessions) != len(b[i].Sessions) {
			return false
		}
		for j := range a[i].Sessions {
			if a[i].Sessions[j].ID != b[i].Sessions[j].ID {
				return false
			}
		}
	}
	return true
}

func clampCursor(l *list.Model) {
	if n := len(l.VisibleItems()); n > 0 && l.Index() >= n {
		l.Select(n - 1)
	}
}

// livePID checks right now whether a Claude Code process has the session
// open, not as of the last scan.
func livePID(s *Session) int {
	if l := liveSessions()[s.ID]; l.PID != 0 {
		return l.PID
	}
	return s.LivePID
}

func (m model) Init() tea.Cmd { return tea.Batch(tick(), tea.RequestBackgroundColor) }

// Update is update followed by a look at whether the preview is still right.
func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	m, cmd := m.update(msg)
	m.layout()
	m.syncPreview()
	return m, cmd
}

func (m model) update(msg tea.Msg) (model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		return m, nil

	case tea.BackgroundColorMsg:
		m.dark = msg.IsDark()
		return m, nil

	case execDoneMsg:
		if msg.err != nil {
			m.footer = fmt.Sprintf("%s: %v", msg.what, msg.err)
		}
		return m, nil

	case tickMsg:
		return m, m.scan(false)

	case rescannedMsg:
		var next tea.Cmd
		if !msg.manual {
			next = tick() // the next check starts only once this one is done
		}
		switch {
		case msg.err != nil:
			if msg.manual {
				m.footer = "rescan: " + msg.err.Error()
			}
		case msg.gen != m.gen:
			// a session was deleted while this scan ran; it may still list it
		default:
			next = tea.Batch(next, m.refresh(msg.projects))
			if msg.manual {
				m.footer = "rescanned"
			}
		}
		return m, next

	case searchDoneMsg:
		m.searching = false
		if len(msg.hits) == 0 {
			m.footer = fmt.Sprintf("no session mentions “%s”", msg.query)
			if msg.in != nil {
				m.footer += " in " + msg.in.Name()
			}
			if msg.tools {
				m.footer += ", tool output included"
			}
			return m, nil
		}
		if m.screen != resultsScreen {
			m.from = m.screen
		}
		m.query, m.screen = msg.query, resultsScreen
		m.queryIn, m.queryTools = msg.in, msg.tools
		m.hitList.Title = "Search: " + msg.query
		if msg.in != nil {
			m.hitList.Title += " · in " + msg.in.Name()
		}
		if msg.tools {
			m.hitList.Title += " · with tool output"
		}
		m.hitList.ResetFilter()
		cmd := m.setHits(msg.hits)
		m.hitList.Select(0)
		m.footer = fmt.Sprintf("searched %d sessions in %d ms", msg.total, msg.took.Milliseconds())
		return m, cmd

	case tea.PasteMsg:
		if m.asking || m.naming != nil {
			m.input += strings.Join(strings.Fields(msg.Content), " ")
			return m, nil
		}

	case tea.KeyPressMsg:
		if m.confirm != nil {
			s := m.confirm
			m.confirm = nil
			if msg.String() == "y" || msg.String() == "Y" {
				return m, m.deleteSession(s)
			}
			m.footer = "kept"
			return m, nil
		}
		if msg.String() == "ctrl+c" {
			return m, tea.Quit
		}
		if m.asking {
			return m.typeSearch(msg)
		}
		if m.naming != nil {
			return m.typeName(msg)
		}
		l := m.active()
		if l.SettingFilter() { // typing a filter: every key belongs to the list
			break
		}
		m.footer = ""
		if m.reading {
			if cmd, done := m.readKey(msg.String()); done {
				return m, cmd
			}
		} else if msg.String() == "tab" {
			m.startReading()
			return m, nil
		}
		switch msg.String() {
		case "q":
			return m, tea.Quit
		case "r":
			return m, m.scan(true)
		case "s":
			if !m.searching {
				m.asking, m.input = true, ""
			}
			return m, nil
		case "m":
			m.claudeView = !m.claudeView
			m.footer = "preview: as Claude Code shows it"
			if !m.claudeView {
				m.footer = "preview: the conversation as text"
			}
			return m, nil
		case "p":
			m.preview = !m.preview
			if m.preview && m.paneAt() == placeNone {
				m.footer = m.noRoom()
			}
			return m, nil
		case "P": // the other side, and it stays there
			was := m.fit(m.place)
			m.preview, m.place = true, placeRight
			if was == placeRight {
				m.place = placeBottom
			}
			if m.paneAt() == placeNone {
				m.footer = m.noRoom()
			}
			return m, nil
		case "enter", "right", "l":
			if m.screen == projectsScreen {
				if it, ok := m.projList.SelectedItem().(projectItem); ok {
					return m, m.openProject(it.p)
				}
				return m, nil
			}
			if s := m.selectedSession(); s != nil {
				return m, m.view(s, false, 0)
			}
			return m, nil
		case "v":
			if s := m.selectedSession(); s != nil {
				return m, m.view(s, true, 0)
			}
			return m, nil
		case "left", "h", "backspace":
			m.back()
			return m, nil
		case "esc":
			if l.IsFiltered() {
				break // let the list clear its filter
			}
			m.back()
			return m, nil
		case "D", "d", "delete":
			if s := m.selectedSession(); s != nil {
				if pid := livePID(s); pid != 0 {
					m.footer = fmt.Sprintf("%s is open in a running Claude Code (pid %d); exit it first", s.ID[:8], pid)
				} else {
					m.confirm = s
				}
			}
			return m, nil
		case "c":
			if s := m.selectedSession(); s != nil {
				return m, m.resume(s)
			}
			return m, nil
		case "o":
			if s := m.selectedSession(); s != nil {
				m.openInCode(s)
			}
			return m, nil
		case "t":
			if s := m.selectedSession(); s != nil && m.canRename(s) {
				m.rename(s, s.ToggledOpen())
			}
			return m, nil
		case "n":
			if s := m.selectedSession(); s != nil && m.canRename(s) {
				m.naming, m.input = s, s.Title
			}
			return m, nil
		}
	}

	var cmd tea.Cmd
	l := m.active()
	*l, cmd = l.Update(msg)
	return m, cmd
}

// typeSearch handles a key while the search text is being typed.
func (m model) typeSearch(msg tea.KeyPressMsg) (model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.asking = false
	case "enter":
		m.asking = false
		if q := strings.TrimSpace(m.input); q != "" {
			m.searching = true
			return m, m.search(q)
		}
	case "ctrl+p": // this project only, or all of them
		m.searchHere = !m.searchHere
	case "ctrl+t": // tool calls and their output too, or only the conversation
		m.searchTools = !m.searchTools
	default:
		m.input = editLine(m.input, msg)
	}
	return m, nil
}

// typeName handles a key while a new title is being typed.
func (m model) typeName(msg tea.KeyPressMsg) (model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.naming = nil
		m.footer = "not renamed"
	case "enter":
		s := m.naming
		m.naming = nil
		switch title := strings.Join(strings.Fields(m.input), " "); {
		case title == "":
			m.footer = "not renamed: the title is empty"
		case title == s.Title:
			m.footer = "not renamed: the title is the same"
		default:
			m.rename(s, title)
		}
	default:
		m.input = editLine(m.input, msg)
	}
	return m, nil
}

// editLine applies a key to the text typed on the bottom line.
func editLine(input string, msg tea.KeyPressMsg) string {
	switch msg.String() {
	case "backspace":
		if r := []rune(input); len(r) > 0 {
			return string(r[:len(r)-1])
		}
		return input
	case "ctrl+u":
		return ""
	case "ctrl+w": // the last word
		t := strings.TrimRight(input, " ")
		return t[:strings.LastIndex(t, " ")+1]
	}
	return input + msg.Text
}

// ---------------------------------------------------------------- layout

// A window this wide gets the preview beside the list unless told otherwise:
// the list keeps 90 columns, enough for a session row with its title, and the
// pane still has 59.
const autoSideWidth = 150

// fit is where the preview goes in this window when want is asked for:
// placeNone when the window is too small for it.
func (m *model) fit(want placement) placement {
	right := m.width >= 80 && m.height >= 8
	switch {
	case want == placeRight && right, want == placeAuto && right && m.width >= autoSideWidth:
		return placeRight
	case want != placeRight && m.height >= 20:
		return placeBottom
	}
	return placeNone
}

// paneAt is where the preview is right now.
func (m *model) paneAt() placement {
	if !m.preview {
		return placeNone
	}
	return m.fit(m.place)
}

// noRoom says why the preview is wanted but not shown.
func (m *model) noRoom() string {
	if m.place == placeRight {
		return "the window is too narrow for the preview on the right"
	}
	return "the window is too short for the preview"
}

// listWidth is what the list keeps with the preview beside it: three fifths
// of the window up to 100 columns, and whatever a 120 column pane leaves over.
func (m *model) listWidth() int {
	return max(min(100, m.width*3/5), m.width-121)
}

// bottomHeight is how many lines the preview under the list gets, rule
// included: two fifths of the window.
func (m *model) bottomHeight() int {
	return max(m.height*2/5, 7)
}

// paneSize is the room for preview text: columns and lines.
func (m *model) paneSize() (w, h int) {
	switch m.paneAt() {
	case placeRight: // a column for the divider, one of padding on each side
		return m.width - m.listWidth() - 3, m.height - 2
	case placeBottom:
		return max(m.width-4, 10), m.bottomHeight() - 1
	}
	return 0, 0
}

func (m *model) layout() {
	w, h := m.width, m.height-1 // one line for the footer
	switch m.paneAt() {
	case placeRight:
		w = m.listWidth()
	case placeBottom:
		h -= m.bottomHeight()
	}
	if m.reading { // the list's own hints give way to the preview's, drawn under it
		h--
	}
	for _, l := range []*list.Model{&m.projList, &m.sessList, &m.hitList} {
		l.SetShowHelp(!m.reading)
		if l.Width() != w || l.Height() != h {
			l.SetSize(w, h)
		}
	}
}

// The keys while the preview has them, for the hints under the list.
var readKeys = []key.Binding{
	key.NewBinding(key.WithKeys("up"), key.WithHelp("↑↓/jk", "scroll")),
	key.NewBinding(key.WithKeys("tab"), key.WithHelp("tab", "back to the list")), // the way out, before the hints get cut
	key.NewBinding(key.WithKeys("pgup"), key.WithHelp("pgup/pgdn", "page")),
	key.NewBinding(key.WithKeys("g"), key.WithHelp("g/G", "start/end")),
	key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "open here")),
	key.NewBinding(key.WithKeys("v"), key.WithHelp("v", "in full")),
	key.NewBinding(key.WithKeys("m"), key.WithHelp("m", "style")),
	key.NewBinding(key.WithKeys("c"), key.WithHelp("c", "resume")),
}

func readHelp(w int) string {
	h := help.New()
	h.Styles = helpStyles
	h.SetWidth(max(w-2, 0))
	return "  " + h.ShortHelpView(readKeys)
}

// syncPreview rebuilds the preview when the row under the cursor, its
// transcript or the window changed.
func (m *model) syncPreview() {
	w, h := m.paneSize()
	if m.reading {
		if s := m.selectedSession(); s != nil && s.ID == m.rd.id && h > 0 {
			m.readPreview(s, w, h)
			return
		}
		m.stopReading() // the session or the pane went away
	}
	if h <= 0 {
		m.pvKey, m.pvLines = "", nil
		return
	}
	item := m.active().SelectedItem()
	key := fmt.Sprint(m.screen, m.paneAt(), w, h, m.claudeView, m.dark)
	switch it := item.(type) {
	case projectItem:
		key += fmt.Sprint(it.p.Dir, len(it.p.Sessions), it.p.Modified().UnixNano())
		for _, s := range it.p.Sessions[:min(h, len(it.p.Sessions))] {
			key += fmt.Sprint(s.ID, s.Title, s.LivePID, s.LiveStatus)
		}
	case sessionItem:
		key += fmt.Sprint(it.s.ID, it.s.Size)
	case hitItem:
		key += fmt.Sprint(it.s.ID, it.s.Size, it.query)
	}
	if key == m.pvKey {
		return
	}
	m.pvKey = key

	var lines []string
	switch it := item.(type) {
	case projectItem: // its latest sessions
		for _, s := range it.p.Sessions[:min(h, len(it.p.Sessions))] {
			lines = append(lines, fmt.Sprintf("%s %s  %s", liveDot(s.LivePID != 0, s.LiveStatus),
				dimStyle.Render(fmtTime(s.Modified)), sessionTitle(s, false)))
		}
	case sessionItem: // how the conversation ended
		if m.claudeView {
			lines = lastLines(m.drawing(it.s, w, "", false, false).lines, h)
		} else {
			lines = previewTail(tail(it.s.Path, max(12, h)), w, h)
		}
	case hitItem: // the message that mentions the search text
		if m.claudeView {
			r := m.drawing(it.s, w, it.query, true, it.tools)
			if top := hitTop(r, it.query, h); top >= 0 {
				lines = r.lines[top:min(top+h, len(r.lines))]
			} else {
				lines = lastLines(r.lines, h)
			}
		} else {
			lines = previewMessage(message{Who: it.hit.Who, Text: it.hit.Context}, it.query, w, h)
		}
	}
	for i, l := range lines {
		lines[i] = ansi.Truncate(l, w, "…")
	}
	m.pvLines = lines
}

// ---------------------------------------------------------------- reading in the preview

// startReading gives the preview the keys, on the session under the cursor.
func (m *model) startReading() {
	switch {
	case m.screen == projectsScreen:
		m.footer = "tab scrolls the preview of a session: open a project first"
		return
	case !m.preview:
		m.footer = "the preview is hidden: p shows it"
		return
	case m.paneAt() == placeNone:
		m.footer = m.noRoom()
		return
	}
	s := m.selectedSession()
	if s == nil {
		return
	}
	m.reading, m.rd = true, reader{id: s.ID, size: -1, end: true}
	if it, ok := m.active().SelectedItem().(hitItem); ok {
		m.rd.query, m.rd.seek, m.rd.tools = it.query, true, it.tools
	}
	m.dimCursor(true)
}

// stopReading gives the keys back to the list.
func (m *model) stopReading() {
	m.reading, m.rd = false, reader{}
	m.pvKey = "" // back to how the conversation ended
	m.dimCursor(false)
}

func (m *model) dimCursor(dim bool) {
	m.sessList.SetDelegate(rowDelegate{height: 1, dim: dim})
	m.hitList.SetDelegate(rowDelegate{height: 2, dim: dim})
}

// readKey handles a key while the preview has them. done is false for the
// keys that act on the session as they do from the list.
func (m *model) readKey(k string) (cmd tea.Cmd, done bool) {
	_, h := m.paneSize()
	page := max(h-1, 1)
	switch k {
	case "tab", "esc", "left", "h", "backspace":
		m.stopReading()
	case "up", "k":
		m.scroll(-1)
	case "down", "j":
		m.scroll(1)
	case "pgup", "b":
		m.scroll(-page)
	case "pgdown", "f", "space", " ":
		m.scroll(page)
	case "home", "g":
		m.scroll(-len(m.rd.lines))
	case "end", "G":
		m.scroll(len(m.rd.lines))
	case "enter", "right", "l", "v": // the full view, at the message on top
		if s := m.selectedSession(); s != nil {
			at := 0
			if m.rd.top < len(m.rd.of) {
				at = m.rd.of[m.rd.top]
			}
			return m.view(s, k == "v", at), true
		}
	case "c", "o", "t", "n", "D", "d", "delete", "s", "m", "p", "P", "r", "q":
		return nil, false
	}
	return nil, true
}

func (m *model) scroll(by int) {
	_, h := m.paneSize()
	last := max(len(m.rd.lines)-h, 0)
	m.rd.top = max(min(m.rd.top+by, last), 0)
	m.rd.end = m.rd.top == last
	m.rd.seek = false
}

// readPreview fills the pane from the whole conversation: read again when
// the transcript grew, wrapped again when the pane changed width.
func (m *model) readPreview(s *Session, w, h int) {
	rd := &m.rd
	if s.Size != rd.size || w != rd.w || m.claudeView != rd.claudeView {
		keep := 0 // the message on top stays on top, also in the other style
		if !rd.end && rd.top < len(rd.of) {
			keep = rd.of[rd.top]
		}
		seekTo := -1 // from a search: the first message that mentions it
		if m.claudeView {
			r := m.drawing(s, w, rd.query, true, rd.tools)
			rd.lines, rd.of, rd.msgs = r.lines, r.of, nil
			if rd.seek {
				seekTo = hitTop(r, rd.query, h)
			}
		} else {
			if rd.msgs == nil || s.Size != rd.size {
				rd.msgs = allMessages(s.Path)
			}
			rd.lines, rd.of = readingLines(rd.msgs, w, rd.query)
			if rd.seek {
				q := strings.ToLower(rd.query)
				for _, msg := range rd.msgs {
					if !hidden(msg) && strings.Contains(strings.ToLower(msg.Text), q) {
						keep = msg.N
						break
					}
				}
			}
		}
		rd.size, rd.w, rd.claudeView, rd.seek = s.Size, w, m.claudeView, false
		switch {
		case seekTo >= 0:
			rd.top, rd.end = seekTo, false
		case keep > 0:
			rd.end = false
			for i, n := range rd.of {
				if n >= keep {
					rd.top = i
					break
				}
			}
		}
	}
	last := max(len(rd.lines)-h, 0)
	if rd.end {
		rd.top = last
	}
	rd.top = max(min(rd.top, last), 0)
	rd.end = rd.top == last
	m.pvKey = ""
	m.pvLines = rd.lines[rd.top:min(rd.top+h, len(rd.lines))]
}

// drawing is a session drawn as Claude Code shows it, for the pane: whole, or
// only its end, which reads just the end of the transcript. With a query its
// mentions are marked. Drawings are kept until the transcript, the pane width
// or the terminal's background change, so moving the cursor back is free.
func (m *model) drawing(s *Session, w int, query string, whole, tools bool) rendered {
	key := fmt.Sprint(s.Path, s.Size, w, m.dark, query, whole, tools)
	if r, ok := m.drawings[key]; ok {
		return r
	}
	o := viewOpts{width: w, dark: m.dark, bare: true, query: query, tools: tools, verbose: tools}
	var r rendered
	for _, span := range []int64{256 << 10, 4 << 20, 0} { // tool output can fill the end
		if o.from = 0; !whole && span > 0 {
			o.from = max(s.Size-span, 0)
		}
		r, _ = s.Transcript(o)
		if o.from == 0 || len(r.lines) >= 80 {
			break
		}
	}
	if query != "" {
		for i, l := range r.lines {
			r.lines[i] = highlightStyled(l, query)
		}
	}
	if len(m.drawings) >= 64 {
		clear(m.drawings)
	}
	m.drawings[key] = r
	return r
}

// hitTop is where a pane h lines high shows the match in a drawing with a
// query: from the start of that message when the match still fits in the
// pane below it, otherwise from a line above the match. -1 when there is no
// match.
func hitTop(r rendered, query string, h int) int {
	if r.start < 0 {
		return -1
	}
	q := strings.ToLower(query)
	for i := r.start; i < len(r.lines); i++ {
		if strings.Contains(strings.ToLower(ansi.Strip(r.lines[i])), q) {
			if i-r.start <= h-2 {
				return r.start
			}
			return i - 1
		}
	}
	return r.start
}

// lastLines is the last h lines that are not blank at the end.
func lastLines(lines []string, h int) []string {
	n := len(lines)
	for n > 0 && strings.TrimSpace(ansi.Strip(lines[n-1])) == "" {
		n--
	}
	if n == 0 {
		return []string{dimStyle.Render("(no conversation)")}
	}
	return lines[max(n-h, 0):n]
}

// readingLines is every message in full, the way the preview shows them, and
// for each line the message it belongs to.
func readingLines(msgs []message, w int, query string) (lines []string, of []int) {
	for _, msg := range msgs {
		if hidden(msg) {
			continue
		}
		lines, of = append(lines, speaker(msg.Who)), append(of, msg.N)
		for _, l := range wrapText(msg.Text, w-2) {
			if query != "" {
				l = highlight(l, query, plainStyle)
			}
			lines, of = append(lines, "  "+l), append(of, msg.N)
		}
	}
	if len(lines) == 0 {
		return []string{dimStyle.Render("(no conversation text)")}, []int{0}
	}
	return lines, of
}

// hidden is a message the preview leaves out: command output and the like,
// not something anyone wrote.
func hidden(msg message) bool {
	return strings.HasPrefix(strings.TrimSpace(msg.Text), "<")
}

func speaker(who string) string {
	switch who {
	case "assistant":
		return claudeStyle.Render("Claude")
	case "tool":
		return dimStyle.Bold(true).Render("Tool")
	}
	return youStyle.Render("You")
}

// wrapText turns a message into display lines: no control characters, no
// blank lines, wrapped to w.
func wrapText(text string, w int) []string {
	var out []string
	for _, l := range strings.Split(ansi.Strip(text), "\n") {
		l = strings.TrimRight(strings.Map(func(r rune) rune {
			if r == '\t' {
				return ' '
			}
			if r < ' ' || r == 0x7f {
				return -1
			}
			return r
		}, l), " ")
		if strings.TrimSpace(l) == "" {
			continue
		}
		out = append(out, strings.Split(ansi.Wrap(l, w, ""), "\n")...)
	}
	return out
}

// previewTail fits the end of a conversation into h lines: the latest
// messages, each cut to a share of the pane so more than one is visible.
func previewTail(msgs []message, w, h int) []string {
	perMessage := max(5, h/3)
	var blocks [][]string
	used := 0
	for i := len(msgs) - 1; i >= 0 && used < h; i-- {
		if hidden(msgs[i]) {
			continue
		}
		body := wrapText(msgs[i].Text, w-2)
		if len(body) > perMessage {
			body = append(body[:perMessage-1], "…")
		}
		block := []string{speaker(msgs[i].Who)}
		for _, l := range body {
			block = append(block, "  "+l)
		}
		if room := h - used; len(block) > room { // the oldest one shown gets what is left
			if room < 3 {
				break
			}
			block = append(block[:room-1], "  …")
		}
		used += len(block)
		blocks = append(blocks, block)
	}
	if len(blocks) == 0 {
		return []string{dimStyle.Render("(no conversation text)")}
	}
	var lines []string
	for i := len(blocks) - 1; i >= 0; i-- {
		lines = append(lines, blocks[i]...)
	}
	return lines
}

// previewMessage shows the text around a search match, the match marked.
func previewMessage(msg message, query string, w, h int) []string {
	lines := []string{speaker(msg.Who)}
	body := wrapText(msg.Text, w-2)
	// start a little above the first line that has the match
	first := 0
	for i, l := range body {
		if strings.Contains(strings.ToLower(l), strings.ToLower(query)) {
			first = max(i-1, 0)
			break
		}
	}
	first = max(min(first, len(body)-(h-1)), 0)
	for _, l := range body[first:min(first+h-1, len(body))] {
		lines = append(lines, "  "+highlight(l, query, plainStyle))
	}
	return lines
}

// pvRule is the line that heads the preview: what it is, or what the running
// session under the cursor is doing, then a rule out to w columns.
func (m model) pvRule(w int) string {
	if m.reading { // in the colour of the cursor, which has moved here
		_, h := m.paneSize()
		where := "all"
		if n := len(m.rd.lines); n > h {
			where = fmt.Sprintf("%d%%", min(m.rd.top+h, n)*100/n)
		}
		label := "── " + where + " " // the keys are in the hints under the list
		if s := m.selectedSession(); s != nil && s.Stats() != "" {
			label = "── " + where + " · " + s.Stats() + " "
		}
		rule := label + strings.Repeat("─", max(w-ansi.StringWidth(label), 0))
		return waitStyle.Render(ansi.Truncate(rule, max(w, 0), ""))
	}
	parts := []string{"preview"}
	s := m.selectedSession()
	switch {
	case s != nil && s.LivePID != 0:
		state := s.LiveStatus
		if s.LiveStatus == "waiting" && s.LiveWaiting != "" {
			state = "waiting for " + oneLine(s.LiveWaiting)
		}
		if state == "" {
			state = "open"
		}
		parts[0] = fmt.Sprintf("running: %s (pid %d)", state, s.LivePID)
	case s != nil && !m.claudeView:
		parts[0] = "preview as text"
	}
	if s != nil { // the session's numbers come before the keys, which are cut first
		if st := s.Stats(); st != "" {
			parts = append(parts, st)
		}
		if m.claudeView {
			parts = append(parts, "m text")
		} else {
			parts = append(parts, "m Claude Code")
		}
		parts = append(parts, "tab scrolls")
	}
	parts = append(parts, "p hides", "P moves")
	label := "── " + strings.Join(parts, " · ") + " "
	rule := label + strings.Repeat("─", max(w-ansi.StringWidth(label), 0))
	return dimStyle.Render(ansi.Truncate(rule, max(w, 0), ""))
}

func (m model) View() tea.View {
	body := m.active().View()
	if m.reading {
		body += "\n" + readHelp(m.active().Width())
	}
	switch m.paneAt() {
	case placeBottom:
		body += "\n  " + m.pvRule(m.width-2)
		for i := 0; i < m.bottomHeight()-1; i++ {
			body += "\n"
			if i < len(m.pvLines) {
				body += "  " + m.pvLines[i]
			}
		}
	case placeRight: // the list, a divider, the preview
		left := strings.Split(body, "\n")
		lw := m.listWidth()
		rows := make([]string, m.height-1)
		for i := range rows {
			l := ""
			if i < len(left) {
				l = ansi.Truncate(left[i], lw, "")
			}
			rows[i] = l + strings.Repeat(" ", max(lw-ansi.StringWidth(l), 0))
			switch {
			case i == 0:
				rows[i] += dimStyle.Render("├") + m.pvRule(m.width-lw-1)
			case i-1 < len(m.pvLines):
				rows[i] += dimStyle.Render("│") + " " + m.pvLines[i-1]
			default:
				rows[i] += dimStyle.Render("│")
			}
		}
		body = strings.Join(rows, "\n")
	}

	foot := noteStyle.Render(m.footer)
	switch {
	case m.confirm != nil:
		foot = warnStyle.Render(fmt.Sprintf("Delete %s “%s”? This cannot be undone. [y/N] ",
			m.confirm.ID[:8], ansi.Truncate(m.confirm.Label(), 50, "…")))
	case m.asking:
		here, tools := "this project", "tool output too"
		if m.searchHere {
			here = "all projects"
		}
		if m.searchTools {
			tools = "conversation only"
		}
		foot = boldStyle.Render("Search "+searchWhat(m.searchScope(), m.searchTools)+": ") + m.input +
			cursorStyle.Render("▌") + dimStyle.Render("  ctrl+p "+here+" · ctrl+t "+tools+" · enter searches · esc cancels")
	case m.naming != nil:
		foot = boldStyle.Render("Rename "+m.naming.ID[:8]+": ") + m.input + cursorStyle.Render("▌") +
			dimStyle.Render("  enter renames · esc cancels · ctrl+u clears")
	case m.searching:
		foot = noteStyle.Render("searching…")
	}
	v := tea.NewView(body + "\n " + foot)
	v.AltScreen = true
	return v
}

// ---------------------------------------------------------------- actions

// view opens the conversation in less, drawn the way Claude Code shows it
// (see Transcript); verbose shows tool output and thinking in full. It opens
// at message at when that is not 0, from the search results at the first
// message that mentions the search text, and otherwise at the start.
func (m *model) view(s *Session, verbose bool, at int) tea.Cmd {
	less, err := exec.LookPath("less")
	if err != nil {
		m.footer = "cannot view: less is not on PATH"
		return nil
	}
	o := viewOpts{width: m.width - 1, dark: m.dark, verbose: verbose, at: at}
	if m.screen == resultsScreen {
		o.query, o.tools = m.query, m.queryTools
		o.verbose = o.verbose || m.queryTools // a match in tool output must not be cut
	}
	r, err := s.Transcript(o)
	if err != nil {
		m.footer = "read: " + err.Error()
		return nil
	}
	f, err := os.CreateTemp("", "ccs-*.txt")
	if err != nil {
		m.footer = err.Error()
		return nil
	}
	// colours as this terminal can show them: fewer, or none for NO_COLOR
	w := &colorprofile.Writer{Forward: f, Profile: colorprofile.Detect(os.Stdout, os.Environ())}
	w.WriteString(r.text)
	f.Close()

	// -R passes the colours through and lets a search see past them.
	args := []string{"-R"}
	switch {
	case r.hitNth > 0: // the hitNth line with the query is in that message
		args = append(args, "-I", fmt.Sprintf("+%d/%s", r.hitNth, regexp.QuoteMeta(o.query)))
	case r.hitLine > 0:
		args = append(args, fmt.Sprintf("+%d", r.hitLine))
	}
	c := exec.Command(less, append(args, f.Name())...)
	return tea.ExecProcess(c, func(err error) tea.Msg {
		os.Remove(f.Name())
		return execDoneMsg{"viewer", err}
	})
}

// resume hands the terminal to `claude --resume` in the session's own
// directory; ccs comes back when Claude Code exits.
func (m *model) resume(s *Session) tea.Cmd {
	if pid := livePID(s); pid != 0 {
		m.footer = fmt.Sprintf("%s is already open in a running Claude Code (pid %d)", s.ID[:8], pid)
		return nil
	}
	if _, err := os.Stat(s.Cwd); s.Cwd == "" || err != nil {
		m.footer = "cannot resume: its directory " + tildify(s.Cwd) + " is gone"
		return nil
	}
	bin, err := exec.LookPath("claude")
	if err != nil {
		m.footer = "cannot resume: claude is not on PATH"
		return nil
	}
	c := exec.Command(bin, "--resume", s.ID)
	c.Dir = s.Cwd
	return tea.ExecProcess(c, func(err error) tea.Msg { return execDoneMsg{"claude", err} })
}

// openInCode writes the markdown to the temp dir and opens it in VS Code.
func (m *model) openInCode(s *Session) {
	md, err := s.Markdown()
	if err != nil {
		m.footer = "read: " + err.Error()
		return
	}
	out := filepath.Join(os.TempDir(), s.ID+".md")
	if err := os.WriteFile(out, []byte(md), 0o600); err != nil {
		m.footer = err.Error()
		return
	}
	if err := exec.Command("code", out).Start(); err != nil {
		m.footer = "wrote " + tildify(out) + " (could not start VS Code: " + err.Error() + ")"
		return
	}
	m.footer = "opened " + tildify(out) + " in VS Code"
}

// canRename refuses a session open in a running Claude Code: that process
// writes its own idea of the title back into the transcript on every turn.
func (m *model) canRename(s *Session) bool {
	if pid := livePID(s); pid != 0 {
		m.footer = fmt.Sprintf("%s is open in a running Claude Code (pid %d); use /rename there", s.ID[:8], pid)
		return false
	}
	return true
}

// rename writes the new title and shows it at once, without waiting for the
// next scan.
func (m *model) rename(s *Session, title string) {
	if !m.canRename(s) { // checked again: it may have been resumed meanwhile
		return
	}
	wasOpen := IsOpen(s.Title)
	if err := s.Rename(title); err != nil {
		m.footer = "rename: " + err.Error()
		return
	}
	if fresh, err := scanSession(s.Path, s); err == nil {
		*s = *fresh
	}
	switch {
	case IsOpen(s.Title) && !wasOpen:
		m.footer = fmt.Sprintf("%s marked open: “%s”", s.ID[:8], s.Title)
	case wasOpen && !IsOpen(s.Title):
		m.footer = fmt.Sprintf("%s no longer open: “%s”", s.ID[:8], s.Title)
	default:
		m.footer = fmt.Sprintf("%s renamed “%s”", s.ID[:8], s.Title)
	}
}

func (m *model) deleteSession(s *Session) tea.Cmd {
	// Checked again here: Claude Code may have opened it while the prompt was up.
	if pid := livePID(s); pid != 0 {
		m.footer = fmt.Sprintf("%s is open in a running Claude Code (pid %d); not deleted", s.ID[:8], pid)
		return nil
	}
	m.gen++
	gone, err := s.Delete()
	if err != nil {
		m.footer = fmt.Sprintf("delete failed after %d paths: %v", len(gone), err)
		return nil
	}
	m.footer = fmt.Sprintf("deleted %s (%d paths)", s.ID[:8], len(gone))

	// Take it out of its project, and the project out of the list when that
	// was its last session. The folder stays: memory/ lives there.
	var kept []*Project
	for _, p := range m.projects {
		for i, x := range p.Sessions {
			if x == s {
				p.Sessions = append(p.Sessions[:i], p.Sessions[i+1:]...)
				break
			}
		}
		if len(p.Sessions) > 0 {
			kept = append(kept, p)
		} else if p == m.cur {
			m.cur = nil
		}
	}
	var cmds []tea.Cmd
	if len(kept) != len(m.projects) {
		cmds = append(cmds, m.setProjects(kept))
		clampCursor(&m.projList)
	}

	// the search results lose it too
	var hits []list.Item
	for _, it := range m.hitList.Items() {
		if it.(hitItem).s != s {
			hits = append(hits, it)
		}
	}
	if len(hits) != len(m.hitList.Items()) {
		idx := m.hitList.Index()
		cmds = append(cmds, m.hitList.SetItems(hits))
		m.hitList.Select(max(min(idx, len(m.hitList.VisibleItems())-1), 0))
	}
	if m.cur != nil {
		idx := m.sessList.Index()
		cmds = append(cmds, m.setSessions())
		m.sessList.Select(max(min(idx, len(m.sessList.VisibleItems())-1), 0))
	}

	if m.screen == resultsScreen && len(hits) == 0 {
		m.back()
	}
	if m.screen == sessionsScreen && m.cur == nil {
		m.screen = projectsScreen
	}
	return tea.Batch(cmds...)
}
