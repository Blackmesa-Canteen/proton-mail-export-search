// Package tui is the interactive terminal interface of pmf.
//
// Update never touches the disk: scanning, indexing, querying, parsing a
// message for the preview, exporting and saving settings all run inside
// tea.Cmds and come back as messages.
package tui

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"sync/atomic"
	"time"

	"github.com/charmbracelet/bubbles/cursor"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/app"
	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/config"
	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/deep"
	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/i18n"
	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/model"
	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/output"
	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/query"
)

const (
	minWidth  = 80
	minHeight = 20

	defaultDebounce = 150 * time.Millisecond
	defaultTick     = 150 * time.Millisecond
	// deepRerun is how often the current query is re-run while the body
	// index is still growing.
	deepRerun = 2 * time.Second

	defaultOutDir = "./export"
	// previewCacheSize bounds how many parsed conversations stay in memory;
	// one message body can be half a megabyte.
	previewCacheSize = 24
	// previewMaxMessages bounds the work of previewing one huge thread.
	previewMaxMessages = 200
)

// Options configures the UI.
type Options struct {
	Dir     string // export folder; empty shows the folder picker
	NoCache bool
	Lang    i18n.Lang
}

// Run shows the UI until the user quits.
func Run(ctx context.Context, opt Options) error {
	m := New(ctx, opt)
	defer m.cancel()
	_, err := tea.NewProgram(m, tea.WithAltScreen(), tea.WithContext(ctx)).Run()
	if err != nil && ctx.Err() != nil && errors.Is(err, tea.ErrProgramKilled) {
		return nil // interrupted from outside: a normal way to leave
	}
	return err
}

type screen int

const (
	screenPicker screen = iota
	screenLoading
	screenMain
)

type focus int

const (
	focusQuery focus = iota
	focusList
	focusPreview
)

type overlay int

const (
	overlayNone overlay = iota
	overlayHelp
	overlayHealth
	overlayExport
	overlaySave
	overlayLoad
)

type exportPhase int

const (
	exportEdit exportPhase = iota
	exportRunning
	exportDone
)

// counter is progress written by a background goroutine and read by View.
type counter struct{ done, total atomic.Int64 }

func (c *counter) set(done, total int) {
	c.done.Store(int64(done))
	c.total.Store(int64(total))
}

func (c *counter) get() (done, total int) {
	return int(c.done.Load()), int(c.total.Load())
}

// row is one line pair of the conversation list.
type row struct {
	hit    app.ThreadHit
	pinned bool // selected by the user but not part of the current results
}

// parsedMessage is what the preview needs from one message body.
type parsedMessage struct {
	parsed *deep.Parsed
	err    string
}

// Model is the Bubble Tea model. It is used through a pointer and mutated in
// place by Update.
type Model struct {
	opt    Options
	t      *i18n.Strings
	st     styles
	home   string
	ctx    context.Context
	cancel context.CancelFunc

	w, h    int
	screen  screen
	focus   focus
	overlay overlay
	cfg     *config.State // owned by Update; Cmds receive copies

	status     string
	statusWarn bool
	ticking    bool

	// Folder picker and loading screen.
	pickInput  textinput.Model
	pickIdx    int
	openErr    string
	loadingDir string
	scanProg   *counter

	// Opened export.
	sess        *app.Session
	accounts    map[string]bool
	deepRunning bool
	deepProg    *counter
	lastRerun   time.Time

	// Query and results.
	input      textinput.Model
	typeSeq    int          // tags debounce timers; only the latest one fires a query
	seq        int          // tags query runs; results with an older tag are stale
	applied    *query.Query // the last query that parsed; what re-runs evaluate
	parseErr   string
	res        *app.SearchResult
	incomplete bool // res was computed before the body index was complete

	rows        []row
	cursor, top int
	selected    map[string]bool
	matchedOnly bool

	// Preview of the conversation under the cursor.
	vp         viewport.Model
	previews   map[string]map[string]parsedMessage // thread ID → message ID
	previewing map[string]bool
	msgCursor  int
	msgLines   []int // first preview line of each message

	// Overlays.
	overlayVP    viewport.Model
	overlayLines []string
	exp          exportState
	saveInput    textinput.Model
	loadNames    []string
	loadIdx      int

	// Replaceable for tests.
	debounce time.Duration
	tick     time.Duration
	opener   func(path string) error
}

type exportState struct {
	phase   exportPhase
	input   textinput.Model
	hits    []app.ThreadHit
	fromSel bool
	query   string
	prog    *counter
	outDir  string
	result  *output.Result
	err     error
}

// Messages produced by Cmds.
type (
	configMsg struct {
		state *config.State
		err   error
	}
	configSavedMsg struct{ err error }
	openedMsg      struct {
		dir  string
		sess *app.Session
		err  error
	}
	deepDoneMsg struct{ err error }
	tickMsg     struct{}
	debounceMsg struct{ seq int }
	resultMsg   struct {
		seq        int
		res        *app.SearchResult
		incomplete bool
	}
	previewMsg struct {
		threadID string
		msgs     map[string]parsedMessage
	}
	exportDoneMsg struct {
		result *output.Result
		err    error
	}
	openFileMsg struct {
		path string
		err  error
	}
)

func newInput(prompt string) textinput.Model {
	ti := textinput.New()
	ti.Prompt = prompt
	// A blinking cursor would redraw the screen twice a second for nothing.
	ti.Cursor.SetMode(cursor.CursorStatic)
	return ti
}

// New builds the model. ctx bounds every background operation.
func New(ctx context.Context, opt Options) *Model {
	t := i18n.For(opt.Lang)
	ctx, cancel := context.WithCancel(ctx)
	home, _ := os.UserHomeDir()
	m := &Model{
		opt: opt, t: t, st: newStyles(), home: home, ctx: ctx, cancel: cancel,
		cfg:        &config.State{SavedQueries: map[string]string{}},
		selected:   map[string]bool{},
		previews:   map[string]map[string]parsedMessage{},
		previewing: map[string]bool{},
		pickIdx:    -1,
		debounce:   defaultDebounce,
		tick:       defaultTick,
		opener:     openWithSystem,
	}
	m.input = newInput(t.QueryPrompt)
	m.input.Placeholder = t.QueryPlaceholder
	m.pickInput = newInput(t.PickerPrompt)
	m.saveInput = newInput(t.SavePrompt)
	m.exp.input = newInput(t.ExportOutDir)
	m.vp = viewport.New(0, 0)
	m.overlayVP = viewport.New(0, 0)
	if opt.Dir == "" {
		m.screen = screenPicker
		m.pickInput.Focus()
	} else {
		m.screen = screenLoading
	}
	return m
}

// Init loads the settings and, when a folder was given, starts opening it.
func (m *Model) Init() tea.Cmd {
	cmds := []tea.Cmd{loadConfigCmd}
	if m.opt.Dir != "" {
		cmds = append(cmds, m.startOpen(m.opt.Dir))
	}
	return tea.Batch(cmds...)
}

func loadConfigCmd() tea.Msg {
	st, err := config.Load()
	return configMsg{state: st, err: err}
}

// saveConfig writes a copy of the settings: the Cmd runs concurrently with
// later Updates, which keep mutating m.cfg.
func (m *Model) saveConfig() tea.Cmd {
	cp := &config.State{
		RecentDirs:   append([]string(nil), m.cfg.RecentDirs...),
		SavedQueries: make(map[string]string, len(m.cfg.SavedQueries)),
		LastOutDir:   m.cfg.LastOutDir,
	}
	for k, v := range m.cfg.SavedQueries {
		cp.SavedQueries[k] = v
	}
	return func() tea.Msg { return configSavedMsg{err: cp.Save()} }
}

func (m *Model) startOpen(dir string) tea.Cmd {
	m.screen = screenLoading
	m.loadingDir = dir
	m.openErr = ""
	prog := &counter{}
	m.scanProg = prog
	ctx, noCache := m.ctx, m.opt.NoCache
	open := func() tea.Msg {
		s, err := app.Open(ctx, dir, app.OpenOptions{NoCache: noCache, Progress: prog.set})
		return openedMsg{dir: dir, sess: s, err: err}
	}
	return tea.Batch(open, m.startTick())
}

func (m *Model) startDeep() tea.Cmd {
	prog := &counter{}
	m.deepProg, m.deepRunning = prog, true
	m.lastRerun = time.Now()
	ctx, sess := m.ctx, m.sess
	build := func() tea.Msg { return deepDoneMsg{err: sess.BuildDeep(ctx, prog.set)} }
	return tea.Batch(build, m.startTick())
}

// startTick keeps exactly one tick chain alive while something is running in
// the background, so progress numbers repaint without any goroutine having
// to send messages.
func (m *Model) startTick() tea.Cmd {
	if m.ticking {
		return nil
	}
	m.ticking = true
	return m.tickCmd()
}

func (m *Model) tickCmd() tea.Cmd {
	return tea.Tick(m.tick, func(time.Time) tea.Msg { return tickMsg{} })
}

func (m *Model) busy() bool {
	return m.screen == screenLoading || m.deepRunning ||
		(m.overlay == overlayExport && m.exp.phase == exportRunning)
}

// scheduleQuery debounces typing: only the last keystroke of a burst is
// evaluated.
func (m *Model) scheduleQuery() tea.Cmd {
	m.typeSeq++
	seq := m.typeSeq
	return tea.Tick(m.debounce, func(time.Time) tea.Msg { return debounceMsg{seq: seq} })
}

// runQuery parses the query line and, if it is valid, evaluates it in the
// background. An invalid (usually half-typed) query leaves the current
// results on screen.
func (m *Model) runQuery() tea.Cmd {
	if m.sess == nil {
		return nil
	}
	q, err := query.Parse(m.input.Value())
	if err != nil {
		m.parseErr = err.Error()
		return nil
	}
	m.parseErr = ""
	m.applied = q
	return m.rerun()
}

// rerun evaluates the last valid query again, for instance because the body
// index has grown. It deliberately ignores the query line: half-typed input
// must not stop the visible results from being completed.
func (m *Model) rerun() tea.Cmd {
	if m.sess == nil {
		return nil
	}
	q := m.applied
	m.seq++
	seq, sess := m.seq, m.sess
	incomplete := m.deepRunning && q.NeedsDeep()
	m.lastRerun = time.Now()
	return func() tea.Msg {
		return resultMsg{seq: seq, res: sess.Search(q), incomplete: incomplete}
	}
}

func (m *Model) previewCmd(t *model.Thread) tea.Cmd {
	if t == nil || m.previews[t.ID] != nil || m.previewing[t.ID] {
		return nil
	}
	m.previewing[t.ID] = true
	msgs := t.Messages
	if len(msgs) > previewMaxMessages {
		msgs = msgs[:previewMaxMessages]
	}
	id := t.ID
	return func() tea.Msg {
		out := make(map[string]parsedMessage, len(msgs))
		for _, msg := range msgs {
			p, err := deep.ParseMessage(msg)
			pm := parsedMessage{parsed: p}
			if err != nil {
				pm.err = err.Error()
			}
			out[msg.ID] = pm
		}
		return previewMsg{threadID: id, msgs: out}
	}
}

func (m *Model) exportCmd() tea.Cmd {
	prog := &counter{}
	m.exp.prog = prog
	ctx, sess, hits := m.ctx, m.sess, m.exp.hits
	opt := app.ExportOptions{
		OutDir: m.exp.outDir, Query: m.exp.query, Lang: string(m.t.Lang),
		MatchedOnly: m.matchedOnly, Progress: prog.set,
	}
	return func() tea.Msg {
		res, err := sess.Export(ctx, hits, opt)
		return exportDoneMsg{result: res, err: err}
	}
}

func (m *Model) openFileCmd(path string) tea.Cmd {
	opener := m.opener
	return func() tea.Msg { return openFileMsg{path: path, err: opener(path)} }
}

// openWithSystem hands a file to the desktop's default application. The
// viewer is started without a terminal and not waited for, so it neither
// draws over the UI nor dies with it.
func openWithSystem(path string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", path)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", path)
	default:
		cmd = exec.Command("xdg-open", path)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }() // reap the launcher; its outcome is not ours to report
	return nil
}
