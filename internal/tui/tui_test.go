package tui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/app"
	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/config"
	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/fixture"
	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/i18n"
)

// Dates on screen are local time; pin the zone so expectations hold anywhere.
func TestMain(m *testing.M) {
	time.Local = time.UTC
	os.Exit(m.Run())
}

// harness plays the Bubble Tea runtime: it feeds messages to Update on one
// goroutine and runs the returned Cmds concurrently, like the real program,
// until nothing is in flight.
type harness struct {
	t    *testing.T
	m    *Model
	info *fixture.Info
	quit bool
}

func (h *harness) run(cmd tea.Cmd) {
	h.t.Helper()
	msgs := make(chan tea.Msg)
	pending := 0
	spawn := func(c tea.Cmd) {
		if c != nil {
			pending++
			go func() { msgs <- c() }()
		}
	}
	spawn(cmd)
	deadline := time.After(30 * time.Second)
	for pending > 0 {
		select {
		case msg := <-msgs:
			pending--
			switch v := msg.(type) {
			case nil:
			case tea.BatchMsg:
				for _, c := range v {
					spawn(c)
				}
			case tea.QuitMsg:
				h.quit = true
			default:
				_, c := h.m.Update(v)
				spawn(c)
			}
		case <-deadline:
			h.t.Fatal("commands did not settle")
		}
	}
}

func (h *harness) send(msg tea.Msg) {
	h.t.Helper()
	_, cmd := h.m.Update(msg)
	h.run(cmd)
}

func (h *harness) key(k tea.KeyType) { h.t.Helper(); h.send(tea.KeyMsg{Type: k}) }

// typ sends text one key at a time, as typing does.
func (h *harness) typ(s string) {
	h.t.Helper()
	for _, r := range s {
		if r == ' ' {
			h.send(tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}})
			continue
		}
		h.send(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
}

func (h *harness) resize(w, hh int) { h.t.Helper(); h.send(tea.WindowSizeMsg{Width: w, Height: hh}) }

// setQuery replaces the query line by typing.
func (h *harness) setQuery(q string) {
	h.t.Helper()
	h.send(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'/'}}) // harmless when already there: see below
	if h.m.focus != focusQuery {
		h.t.Fatalf("focus = %v, want query", h.m.focus)
	}
	h.key(tea.KeyCtrlU)
	h.key(tea.KeyCtrlK)
	h.typ(q)
}

func (h *harness) subjects() []string {
	var out []string
	for _, r := range h.m.rows {
		out = append(out, r.hit.Thread.Subject())
	}
	return out
}

func isolate(t *testing.T) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("NO_COLOR", "")
}

func newModel(t *testing.T, dir string, lang i18n.Lang) *harness {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	m := New(ctx, Options{Dir: dir, Lang: lang})
	m.debounce, m.tick = time.Millisecond, time.Millisecond
	m.opener = func(string) error { return errors.New("no viewer in tests") }
	return &harness{t: t, m: m}
}

// start opens a fresh fixture at the given size and waits for the scan, the
// first (empty) query and deep indexing.
func start(t *testing.T, w, hh int) *harness {
	t.Helper()
	isolate(t)
	info, err := fixture.Generate(t.TempDir(), fixture.Options{Seed: 11})
	if err != nil {
		t.Fatal(err)
	}
	h := newModel(t, info.Root, i18n.EN)
	h.info = info
	h.resize(w, hh)
	h.run(h.m.Init())
	if h.m.screen != screenMain || h.m.deepRunning || h.m.res == nil {
		t.Fatalf("not ready: screen %v, deepRunning %v", h.m.screen, h.m.deepRunning)
	}
	return h
}

// checkView asserts the layout contract: no line wider than the terminal, no
// more lines than rows, and a full frame whenever the terminal is big enough.
func checkView(t *testing.T, m *Model, what string) string {
	t.Helper()
	v := m.View()
	lines := strings.Split(v, "\n")
	if len(lines) > m.h && m.h > 0 {
		t.Errorf("%s at %dx%d: %d lines", what, m.w, m.h, len(lines))
	}
	full := m.w >= minWidth && m.h >= minHeight
	if full && len(lines) != m.h {
		t.Errorf("%s at %dx%d: %d lines, want %d", what, m.w, m.h, len(lines), m.h)
	}
	for i, l := range lines {
		if n := width(l); n > m.w || (full && n != m.w) {
			t.Errorf("%s at %dx%d: line %d is %d cells wide: %q", what, m.w, m.h, i, n, l)
			break
		}
	}
	return v
}

func TestStartupShowsEverything(t *testing.T) {
	h := start(t, 120, 40)
	if len(h.m.rows) != len(h.m.sess.Threads) || h.m.focus != focusQuery {
		t.Fatalf("rows = %d, threads = %d, focus = %v", len(h.m.rows), len(h.m.sess.Threads), h.m.focus)
	}
	v := checkView(t, h.m, "main")
	for _, want := range []string{"pmf ── ", "2 snapshots", "bodies indexed", "Query> ", "Results: ", "whole thread",
		"Receipt for the projector", "Subject: ", "Ctrl+S save"} {
		if !strings.Contains(v, want) {
			t.Errorf("main view lacks %q:\n%s", want, v)
		}
	}
	st, err := config.Load()
	if err != nil || len(st.RecentDirs) != 1 || st.RecentDirs[0] != h.info.Root {
		t.Errorf("recent folders = %v, %v", st.RecentDirs, err)
	}
}

func TestTypingFiltersAndParseErrorKeepsResults(t *testing.T) {
	h := start(t, 120, 40)
	h.typ(fixture.KeywordBody)
	if got := h.subjects(); len(got) != 1 || got[0] != "Bakery order for Saturday" {
		t.Fatalf("rows after typing = %q", got)
	}
	v := checkView(t, h.m, "filtered")
	for _, want := range []string{fixture.KeywordBody + " 1", "Results: 1 threads / 1 msgs", "Hits: body",
		"The " + fixture.KeywordBody + " cake is ready", "▶01"} {
		if !strings.Contains(v, want) {
			t.Errorf("filtered view lacks %q:\n%s", want, v)
		}
	}

	// A half-typed predicate is an error for the parser; the list must stay.
	h.typ(" is:fa")
	if h.m.parseErr == "" {
		t.Fatal("no parse error for a half-typed is:")
	}
	if got := h.subjects(); len(got) != 1 {
		t.Errorf("parse error cleared the list: %q", got)
	}
	if v := checkView(t, h.m, "parse error"); !strings.Contains(v, "query not applied") || !strings.Contains(v, "Bakery order") {
		t.Errorf("view during a parse error:\n%s", v)
	}
	h.typ("iled")
	if h.m.parseErr != "" || len(h.m.rows) != 0 {
		t.Errorf("after completing the query: parseErr %q, rows %q", h.m.parseErr, h.subjects())
	}
	if v := checkView(t, h.m, "no results"); !strings.Contains(v, "No conversations match.") {
		t.Errorf("empty result view:\n%s", v)
	}

	// A term that matches nothing on its own is pointed out.
	h.setQuery(fixture.KeywordBody + ",zzzznope")
	if v := h.m.View(); !strings.Contains(v, "zzzznope 0") || len(h.m.rows) != 1 {
		t.Errorf("zero-count term not shown:\n%s", v)
	}
	t.Setenv("NO_COLOR", "1")
	h.m.st = newStyles()
	if v := h.m.View(); !strings.Contains(v, "zzzznope 0 (!)") {
		t.Errorf("without colour the zero count has no marker:\n%s", v)
	}
	h.m.refreshPreview()
	if v := h.m.View(); !strings.Contains(v, "»"+fixture.KeywordBody+"«") {
		t.Errorf("without colour the hit is not marked:\n%s", v)
	}
}

func TestStaleResultsAreDiscarded(t *testing.T) {
	h := start(t, 120, 40)
	h.typ(fixture.KeywordBody)
	stale := resultMsg{seq: h.m.seq - 1, res: &app.SearchResult{Query: h.m.res.Query}}
	h.send(stale)
	if len(h.m.rows) != 1 {
		t.Errorf("a stale result replaced the current one: %q", h.subjects())
	}
	h.send(debounceMsg{seq: h.m.typeSeq - 1}) // an overtaken debounce timer
	if len(h.m.rows) != 1 {
		t.Errorf("a stale debounce changed the list")
	}
}

// While the body index is being built, results that depend on it are marked
// incomplete and are refreshed when it completes.
func TestDeepIndexCompletionRerunsQuery(t *testing.T) {
	isolate(t)
	info, err := fixture.Generate(t.TempDir(), fixture.Options{Seed: 11})
	if err != nil {
		t.Fatal(err)
	}
	h := newModel(t, info.Root, i18n.EN)
	h.resize(100, 30)
	sess, err := app.Open(context.Background(), info.Root, app.OpenOptions{NoCache: true})
	if err != nil {
		t.Fatal(err)
	}
	// Open the session by hand and hold back the indexing command.
	h.m.sess = sess
	h.m.opened(sess)
	h.m.input.SetValue(fixture.KeywordBody)
	h.run(h.m.runQuery())
	if len(h.m.rows) != 0 || !h.m.incomplete {
		t.Fatalf("before indexing: rows %q, incomplete %v", h.subjects(), h.m.incomplete)
	}
	v := checkView(t, h.m, "indexing")
	if !strings.Contains(v, "indexing bodies 0%") || !strings.Contains(v, "body matches incomplete") {
		t.Errorf("indexing state not shown:\n%s", v)
	}
	// Half-typed input must not stop the applied query from being completed.
	h.m.input.SetValue(fixture.KeywordBody + " is:fa")
	if err := sess.BuildDeep(context.Background(), h.m.deepProg.set); err != nil {
		t.Fatal(err)
	}
	h.send(deepDoneMsg{})
	if len(h.m.rows) != 1 || h.m.incomplete || h.m.deepRunning {
		t.Errorf("after indexing: rows %q, incomplete %v", h.subjects(), h.m.incomplete)
	}
	h.send(deepDoneMsg{err: errors.New("deep index: replace cache: disk full")})
	if v := h.m.View(); !strings.Contains(v, "Body index warning") || len(h.m.rows) != 1 {
		t.Errorf("a cache write failure is not shown as a warning:\n%s", v)
	}
}

func TestFocusSwitching(t *testing.T) {
	h := start(t, 120, 40)
	step := func(k tea.Msg, want focus) {
		t.Helper()
		h.send(k)
		if h.m.focus != want {
			t.Errorf("after %v focus = %v, want %v", k, h.m.focus, want)
		}
	}
	r := func(c rune) tea.Msg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{c}} }
	step(tea.KeyMsg{Type: tea.KeyEnter}, focusList)
	step(r('/'), focusQuery)
	step(tea.KeyMsg{Type: tea.KeyDown}, focusList)
	step(tea.KeyMsg{Type: tea.KeyTab}, focusPreview)
	step(tea.KeyMsg{Type: tea.KeyTab}, focusQuery)
	step(tea.KeyMsg{Type: tea.KeyShiftTab}, focusPreview)
	step(tea.KeyMsg{Type: tea.KeyEsc}, focusList)
	step(tea.KeyMsg{Type: tea.KeyShiftTab}, focusQuery)

	// In the query line letters are text, not commands.
	h.typ("q?!")
	if h.quit || h.m.overlay != overlayNone || h.m.input.Value() != "q?!" {
		t.Errorf("command keys acted inside the query line: quit %v, overlay %v, value %q", h.quit, h.m.overlay, h.m.input.Value())
	}
	h.key(tea.KeyEnter)
	h.typ("q")
	if !h.quit {
		t.Error("q in the list does not quit")
	}
	h.quit = false
	h.key(tea.KeyCtrlC)
	if !h.quit || h.m.ctx.Err() == nil {
		t.Error("ctrl+c does not quit and cancel background work")
	}
}

func TestListNavigationAndPreview(t *testing.T) {
	h := start(t, 100, 24)
	h.key(tea.KeyEnter)
	n := len(h.m.rows)
	h.typ("j")
	h.key(tea.KeyDown)
	if h.m.cursor != 2 {
		t.Errorf("cursor = %d after two downs", h.m.cursor)
	}
	h.typ("k")
	h.key(tea.KeyPgDown)
	if want := 1 + h.m.pageRows(); h.m.cursor != want {
		t.Errorf("cursor = %d after page down, want %d", h.m.cursor, want)
	}
	h.typ("G")
	if h.m.cursor != n-1 || h.m.top+h.m.pageRows() < n {
		t.Errorf("G: cursor %d, top %d of %d", h.m.cursor, h.m.top, n)
	}
	checkView(t, h.m, "bottom of list")
	h.key(tea.KeyPgUp)
	h.typ("g")
	if h.m.cursor != 0 || h.m.top != 0 {
		t.Errorf("g: cursor %d, top %d", h.m.cursor, h.m.top)
	}
	h.key(tea.KeyUp)
	if h.m.cursor != 0 {
		t.Error("cursor left the list")
	}

	// The preview follows the cursor and lets a message be chosen.
	h.setQuery("subject:lighthouse")
	h.key(tea.KeyEnter)
	h.key(tea.KeyTab)
	if h.m.focus != focusPreview || h.m.msgCursor != 0 {
		t.Fatalf("focus %v, msgCursor %d", h.m.focus, h.m.msgCursor)
	}
	h.typ("jj")
	h.typ("j")
	if h.m.msgCursor != 2 {
		t.Errorf("msgCursor = %d", h.m.msgCursor)
	}
	h.typ("G")
	v := checkView(t, h.m, "preview")
	if !strings.Contains(v, "▶03") {
		t.Errorf("third message is not marked:\n%s", v)
	}
	h.typ("gk")
	if h.m.msgCursor != 1 || h.m.vp.YOffset != h.m.msgLines[1] && h.m.vp.YOffset != 0 {
		t.Errorf("msgCursor %d, offset %d", h.m.msgCursor, h.m.vp.YOffset)
	}
	v = h.m.View()
	for _, want := range []string{"📎 " + fixture.AttInlineImage, "2026-11-03 → 2026-11-04 · 3 msgs · 2 attachments", "Hits: Subject"} {
		if !strings.Contains(v, want) {
			t.Errorf("preview lacks %q:\n%s", want, v)
		}
	}
}

func TestSelectionModeAndRelated(t *testing.T) {
	h := start(t, 120, 40)
	h.key(tea.KeyEnter)
	h.typ(" ")
	first := h.m.rows[0].hit.Thread.ID
	if !h.m.selected[first] || len(h.m.selected) != 1 {
		t.Fatalf("space did not select: %v", h.m.selected)
	}
	if v := h.m.View(); !strings.Contains(v, ">[x]") || !strings.Contains(v, "1 selected") {
		t.Errorf("selection not shown:\n%s", v)
	}
	h.typ(" ")
	if len(h.m.selected) != 0 {
		t.Error("space did not unselect")
	}
	h.typ("a")
	if len(h.m.selected) != len(h.m.rows) {
		t.Errorf("a selected %d of %d", len(h.m.selected), len(h.m.rows))
	}
	h.typ("a")
	if len(h.m.selected) != 0 {
		t.Error("second a did not clear the selection")
	}

	if h.m.matchedOnly {
		t.Fatal("matched-only is not off by default")
	}
	h.typ("t")
	if v := h.m.View(); !h.m.matchedOnly || !strings.Contains(v, "· matched only") || !strings.Contains(v, "Export mode: matched only") {
		t.Errorf("mode toggle not shown:\n%s", v)
	}
	h.typ("t")
	if h.m.matchedOnly {
		t.Error("t did not toggle back")
	}

	// The reply without reference headers is its own thread; r pulls in the
	// original even though the query does not match it.
	h.setQuery("is:sent harbour")
	h.key(tea.KeyEnter)
	if got := h.subjects(); len(got) != 1 || got[0] != "Re: Lunch on Friday at the harbour" {
		t.Fatalf("rows = %q", got)
	}
	h.typ("r")
	if len(h.m.selected) != 2 || len(h.m.rows) != 2 || !h.m.rows[1].pinned ||
		h.m.rows[1].hit.Thread.Subject() != "Lunch on Friday at the harbour" {
		t.Fatalf("after r: selected %d, rows %q", len(h.m.selected), h.subjects())
	}
	v := checkView(t, h.m, "related")
	for _, want := range []string{"2 selected", "not in results", "Selected this conversation and 1 related."} {
		if !strings.Contains(v, want) {
			t.Errorf("view lacks %q:\n%s", want, v)
		}
	}
	// The pinned row survives a different query and can be dropped again.
	h.setQuery(fixture.KeywordBody)
	if len(h.m.rows) != 3 {
		t.Errorf("selection lost across queries: %q", h.subjects())
	}
	h.key(tea.KeyEnter)
	h.typ("a")
	h.typ("a")
	if len(h.m.selected) != 0 || len(h.m.rows) != 1 {
		t.Errorf("clearing: selected %d, rows %q", len(h.m.selected), h.subjects())
	}
	h.typ("r")
	if v := h.m.View(); !strings.Contains(v, "No related conversations.") {
		t.Errorf("r without related threads:\n%s", v)
	}
}

func emlCount(t *testing.T, dir string) int {
	t.Helper()
	n := 0
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".eml") {
			n++
		}
	}
	return n
}

func TestExportFlow(t *testing.T) {
	h := start(t, 120, 40)
	h.typ("att:" + fixture.AttPDF)
	h.key(tea.KeyEnter)
	h.typ("e")
	if h.m.overlay != overlayExport || h.m.exp.phase != exportEdit || h.m.exp.input.Value() != defaultOutDir {
		t.Fatalf("export dialog: overlay %v, phase %v, dir %q", h.m.overlay, h.m.exp.phase, h.m.exp.input.Value())
	}
	v := checkView(t, h.m, "export dialog")
	for _, want := range []string{"pmf · Export", "1 conversations, 3 messages", "all results", "Mode: whole thread", "Output directory> ./export"} {
		if !strings.Contains(v, want) {
			t.Errorf("export dialog lacks %q:\n%s", want, v)
		}
	}
	// Esc cancels without writing.
	h.key(tea.KeyEsc)
	if h.m.overlay != overlayNone {
		t.Fatal("esc did not close the dialog")
	}

	out := filepath.Join(t.TempDir(), "out put")
	export := func() string {
		t.Helper()
		h.typ("e")
		h.key(tea.KeyCtrlU)
		h.typ(out)
		if h.m.exp.input.Value() != out {
			t.Fatalf("output directory = %q", h.m.exp.input.Value())
		}
		h.key(tea.KeyEnter)
		if h.m.exp.phase != exportDone || h.m.exp.err != nil || len(h.m.exp.result.Threads) != 1 {
			t.Fatalf("export: phase %v, err %v, result %+v", h.m.exp.phase, h.m.exp.err, h.m.exp.result)
		}
		v := checkView(t, h.m, "export result")
		dir := h.m.exp.result.Threads[0].Dir
		for _, want := range []string{"Exported 1 conversations", out, filepath.Base(dir), "Press Enter or Esc to close."} {
			if !strings.Contains(v, want) {
				t.Errorf("result view lacks %q:\n%s", want, v)
			}
		}
		h.key(tea.KeyEnter)
		if h.m.overlay != overlayNone {
			t.Fatal("enter did not close the result")
		}
		return dir
	}
	dir := export()
	if n := emlCount(t, dir); n != 3 || filepath.Dir(dir) != out {
		t.Errorf("whole-thread export wrote %d .eml files to %s", n, dir)
	}
	index, err := os.ReadFile(filepath.Join(dir, "index.md"))
	if err != nil || !strings.Contains(string(index), "- Query: `att:"+fixture.AttPDF+"`") {
		t.Errorf("index.md: %v\n%s", err, index)
	}
	if st, _ := config.Load(); st.LastOutDir != out {
		t.Errorf("last output directory = %q", st.LastOutDir)
	}

	h.typ("t")
	dir2 := export()
	if n := emlCount(t, dir2); n != 1 || dir2 == dir {
		t.Errorf("matched-only export wrote %d .eml files to %s", n, dir2)
	}

	// A refused destination shows the error instead of crashing.
	h.typ("e")
	h.key(tea.KeyCtrlU)
	h.typ(filepath.Join(h.info.Root, "inside"))
	h.key(tea.KeyEnter)
	if h.m.exp.phase != exportDone || h.m.exp.err == nil {
		t.Fatalf("export into the source: phase %v, err %v", h.m.exp.phase, h.m.exp.err)
	}
	if v := checkView(t, h.m, "export error"); !strings.Contains(v, "Export error:") {
		t.Errorf("error not shown:\n%s", v)
	}
	h.key(tea.KeyEsc)

	// Nothing to export.
	h.setQuery(fixture.KeywordHTMLHidden)
	h.key(tea.KeyEnter)
	h.typ("e")
	if h.m.overlay != overlayNone || !strings.Contains(h.m.View(), "Nothing to export.") {
		t.Error("export of an empty result opened the dialog")
	}
}

func TestSaveAndLoadQuery(t *testing.T) {
	h := start(t, 120, 40)
	h.key(tea.KeyCtrlS)
	if h.m.overlay != overlayNone {
		t.Error("saving an empty query opened the dialog")
	}
	h.typ(fixture.KeywordBody)
	h.key(tea.KeyCtrlS)
	if h.m.overlay != overlaySave {
		t.Fatal("ctrl+s did not open the save dialog")
	}
	checkView(t, h.m, "save dialog")
	h.typ("cake q")
	h.key(tea.KeyEnter)
	st, _ := config.Load()
	if h.m.overlay != overlayNone || st.SavedQueries["cake q"] != fixture.KeywordBody {
		t.Fatalf("saved queries = %v", st.SavedQueries)
	}
	if !strings.Contains(h.m.View(), `Saved query "cake q".`) {
		t.Error("no confirmation in the status line")
	}

	h.setQuery("")
	if len(h.m.rows) != len(h.m.sess.Threads) {
		t.Fatal("clearing the query did not restore the full list")
	}
	h.key(tea.KeyCtrlR)
	if v := checkView(t, h.m, "load dialog"); h.m.overlay != overlayLoad || !strings.Contains(v, "> cake q  "+fixture.KeywordBody) {
		t.Fatalf("load dialog:\n%s", v)
	}
	h.key(tea.KeyEnter)
	if h.m.input.Value() != fixture.KeywordBody || len(h.m.rows) != 1 || h.m.overlay != overlayNone {
		t.Errorf("after loading: value %q, rows %q", h.m.input.Value(), h.subjects())
	}

	h.key(tea.KeyCtrlR)
	h.typ("d")
	if st, _ := config.Load(); len(st.SavedQueries) != 0 || len(h.m.loadNames) != 0 {
		t.Errorf("delete left %v", st.SavedQueries)
	}
	if v := checkView(t, h.m, "empty load dialog"); !strings.Contains(v, "none yet") {
		t.Errorf("empty load dialog:\n%s", v)
	}
	h.key(tea.KeyEsc)
}

func TestHealthHelpAndOpen(t *testing.T) {
	h := start(t, 100, 30)
	h.key(tea.KeyEnter)
	h.typ("!")
	v := checkView(t, h.m, "health")
	for _, want := range []string{"pmf · Health report", "Snapshots: 2", "[bad-metadata]", "Esc close"} {
		if !strings.Contains(v, want) {
			t.Errorf("health view lacks %q:\n%s", want, v)
		}
	}
	h.typ("G")
	if v2 := checkView(t, h.m, "health scrolled"); v2 == v || !strings.Contains(v2, "[unassembled]") {
		t.Errorf("health view did not scroll to the end:\n%s", v2)
	}
	h.key(tea.KeyEsc)
	h.typ("?")
	if v := checkView(t, h.m, "help"); h.m.overlay != overlayHelp || !strings.Contains(v, "pmf · Help") || !strings.Contains(v, "space = AND") {
		t.Errorf("help view:\n%s", v)
	}
	h.typ("q")
	if h.m.overlay != overlayNone || h.quit {
		t.Error("q should close the help, not quit")
	}

	// o hands the current message's file to the viewer and reports failure.
	var opened string
	h.m.opener = func(p string) error { opened = p; return nil }
	h.setQuery(fixture.KeywordBody)
	h.key(tea.KeyEnter)
	h.typ("o")
	want := h.m.rows[0].hit.Thread.Messages[0].EMLPath
	if opened != want || !strings.HasSuffix(opened, ".eml") || !strings.Contains(h.m.View(), "Opened ") {
		t.Errorf("opened %q, want %q", opened, want)
	}
	h.m.opener = func(string) error { return errors.New("exec: \"xdg-open\": not found") }
	h.typ("o")
	if v := checkView(t, h.m, "open failure"); !strings.Contains(v, "Could not open the message") || h.quit {
		t.Errorf("open failure not reported:\n%s", v)
	}
	h.setQuery("subject:\"Parking permit\"") // metadata only: nothing to open
	h.key(tea.KeyEnter)
	opened = ""
	h.m.opener = func(p string) error { opened = p; return nil }
	h.typ("o")
	if opened != "" || !strings.Contains(h.m.View(), "no file to open") {
		t.Errorf("opened %q for a message without content", opened)
	}
}

func TestPickerAndOpenFailure(t *testing.T) {
	isolate(t)
	info, err := fixture.Generate(t.TempDir(), fixture.Options{Seed: 5})
	if err != nil {
		t.Fatal(err)
	}
	st := &config.State{}
	st.AddRecent(filepath.Join(t.TempDir(), "gone"))
	st.AddRecent(info.Root)
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}

	h := newModel(t, "", i18n.EN)
	h.resize(90, 24)
	h.run(h.m.Init())
	if h.m.screen != screenPicker || h.m.pickInput.Value() != info.Root {
		t.Fatalf("picker: screen %v, value %q", h.m.screen, h.m.pickInput.Value())
	}
	v := checkView(t, h.m, "picker")
	for _, want := range []string{"Open a Proton Mail export folder", "Recent folders", "> "} {
		if !strings.Contains(v, want) {
			t.Errorf("picker lacks %q:\n%s", want, v)
		}
	}
	// The older entry does not exist any more: opening fails back to the picker.
	h.key(tea.KeyDown)
	h.key(tea.KeyEnter)
	if h.m.screen != screenPicker || h.m.openErr == "" {
		t.Fatalf("failed open: screen %v, err %q", h.m.screen, h.m.openErr)
	}
	if v := checkView(t, h.m, "picker error"); !strings.Contains(v, "Could not open:") {
		t.Errorf("open error not shown:\n%s", v)
	}
	h.key(tea.KeyUp)
	h.key(tea.KeyEnter)
	if h.m.screen != screenMain || len(h.m.rows) == 0 {
		t.Fatalf("open from picker: screen %v", h.m.screen)
	}
	checkView(t, h.m, "main after picker")

	// The loading screen itself, which normally flashes by.
	l := newModel(t, info.Root, i18n.ZH)
	l.resize(90, 24)
	l.m.startOpen(info.Root)
	l.m.scanProg.set(12, 40)
	if v := checkView(t, l.m, "loading"); !strings.Contains(v, "掃描 metadata… 12 / 40") {
		t.Errorf("loading screen:\n%s", v)
	}
}

func TestResizeAndTooSmall(t *testing.T) {
	h := start(t, 120, 40)
	h.resize(79, 40)
	if v := checkView(t, h.m, "narrow"); !strings.Contains(v, "Terminal too small") || strings.Contains(v, "Query>") {
		t.Errorf("79 columns:\n%s", v)
	}
	h.resize(120, 19)
	if v := checkView(t, h.m, "short"); !strings.Contains(v, "80x20 (now 120x19)") {
		t.Errorf("19 rows:\n%s", v)
	}
	// Keys other than quitting are ignored rather than acting on a hidden UI.
	h.typ("e")
	if h.m.overlay != overlayNone || h.m.input.Value() != "" {
		t.Error("a key acted while the notice was shown")
	}
	h.resize(80, 20)
	if v := checkView(t, h.m, "minimum"); !strings.Contains(v, "Query> ") {
		t.Errorf("80x20:\n%s", v)
	}
	h.resize(200, 60)
	checkView(t, h.m, "large")
}

// Every screen must hold the layout contract at every size, including sizes
// no sane terminal has, with wide characters in every pane.
func TestViewAtAnySize(t *testing.T) {
	sizes := func(h *harness, what string) {
		t.Helper()
		for w := 0; w <= 132; w += 7 {
			for hh := 0; hh <= 45; hh += 5 {
				h.resize(w, hh)
				checkView(t, h.m, what)
			}
		}
		for _, s := range [][2]int{{1, 1}, {2, 50}, {300, 3}, {80, 20}, {81, 21}, {83, 23}, {97, 29}, {250, 70}} {
			h.resize(s[0], s[1])
			checkView(t, h.m, what)
		}
		h.resize(100, 30)
	}

	for _, lang := range []i18n.Lang{i18n.EN, i18n.ZH} {
		h := start(t, 100, 30)
		h.m.t = i18n.For(lang)
		h.m.input.Prompt = h.m.t.QueryPrompt
		sizes(h, "main/"+string(lang))

		h.typ("in:inbox,燈塔,報價單 -zz")
		if len(h.m.rows) == 0 {
			t.Fatal("no rows for the mixed query")
		}
		sizes(h, "query/"+string(lang))
		h.key(tea.KeyEnter)
		h.typ("a")
		h.typ("G")
		sizes(h, "list/"+string(lang))

		// Chinese subject, Chinese sender, wide text in list and preview.
		h.setQuery(fixture.KeywordChineseSubject + "," + fixture.KeywordHTMLBody)
		if got := h.subjects(); len(got) == 0 || !strings.Contains(got[0], fixture.KeywordChineseSubject) {
			t.Fatalf("rows = %q", got)
		}
		v := checkView(t, h.m, "chinese")
		for _, want := range []string{fixture.KeywordChineseName, fixture.KeywordChineseSubject, fixture.KeywordHTMLBody} {
			if !strings.Contains(v, want) {
				t.Errorf("view lacks %q:\n%s", want, v)
			}
		}
		sizes(h, "chinese/"+string(lang))
		h.setQuery("subject:minutes") // the very long CJK subject
		h.key(tea.KeyTab)
		sizes(h, "long subject/"+string(lang))

		h.typ("?")
		sizes(h, "help/"+string(lang))
		h.key(tea.KeyEsc)
		h.typ("!")
		sizes(h, "health/"+string(lang))
		h.key(tea.KeyEsc)
		h.typ("e")
		sizes(h, "export/"+string(lang))
		h.key(tea.KeyCtrlU)
		h.typ(filepath.Join(t.TempDir(), "匯出 資料夾"))
		sizes(h, "export typed/"+string(lang))
		h.key(tea.KeyEnter)
		sizes(h, "export done/"+string(lang))
		h.key(tea.KeyEnter)
		h.key(tea.KeyCtrlS)
		h.typ("我的查詢")
		sizes(h, "save/"+string(lang))
		h.key(tea.KeyEnter)
		h.key(tea.KeyCtrlR)
		sizes(h, "load/"+string(lang))
		h.key(tea.KeyEsc)
	}

	p := newModel(t, "", i18n.ZH)
	p.run(p.m.Init())
	p.m.openErr = strings.Repeat("找不到匯出資料 ", 30)
	sizes(p, "picker")
	if got := p.m.View(); p.m.w > 0 && got == "" {
		t.Error("picker renders nothing")
	}
	var zero Model
	_ = zero.View() // a model that never got a size must not panic either
}

// Subjects and names come from untrusted mail: no escape sequence in them
// may reach the terminal.
func TestViewStripsControlSequences(t *testing.T) {
	isolate(t)
	info, err := fixture.Generate(t.TempDir(), fixture.Options{Seed: 11})
	if err != nil {
		t.Fatal(err)
	}
	const evil = "\x1b[2J\x1b]0;pwned\x07"
	meta := filepath.Join(info.Snapshots[1], info.IDs[fixture.KeyPlain]+".metadata.json")
	data, err := os.ReadFile(meta)
	if err != nil {
		t.Fatal(err)
	}
	subject, _ := json.Marshal(evil + "Bakery\u202e order")
	name, _ := json.Marshal(evil + "Bob Stone")
	patched := bytes.Replace(data, []byte(`"Bakery order`), subject[:len(subject)-1], 1)
	patched = bytes.Replace(patched, []byte(`"Bob Stone"`), name, 1)
	if bytes.Equal(patched, data) {
		t.Fatal("fixture metadata not patched")
	}
	if err := os.WriteFile(meta, patched, 0o600); err != nil {
		t.Fatal(err)
	}

	h := newModel(t, info.Root, i18n.EN)
	h.resize(110, 30)
	h.run(h.m.Init())
	h.typ("subject:bakery")
	if len(h.m.rows) != 1 || !strings.Contains(h.m.rows[0].hit.Thread.Subject(), "\x1b") {
		t.Fatalf("patched message not found: %q", h.subjects())
	}
	check := func(what string) {
		t.Helper()
		v := checkView(t, h.m, what)
		if strings.ContainsAny(v, "\x1b\x07\u202e") {
			t.Errorf("%s view contains control characters: %q", what, v)
		}
		if !strings.Contains(v, "pwned") {
			t.Errorf("%s view does not show the message:\n%s", what, v)
		}
	}
	check("main")
	h.key(tea.KeyEnter)
	h.typ(" ")
	check("selected")
	h.typ("e")
	h.key(tea.KeyCtrlU)
	h.typ(filepath.Join(t.TempDir(), "out"))
	h.key(tea.KeyEnter)
	check("export result")
	h.key(tea.KeyEnter)
	h.key(tea.KeyTab)
	check("preview focus")
}
