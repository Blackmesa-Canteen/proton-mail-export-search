package tui

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/app"
	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/model"
)

// Update handles one message. It only changes in-memory state; anything slow
// is returned as a Cmd.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		m.layout()
		return m, nil

	case tea.KeyMsg:
		return m, m.key(msg)

	case configMsg:
		// Folders opened before the settings arrived must not be lost.
		recent := m.cfg.RecentDirs
		m.cfg = msg.state
		for i := len(recent) - 1; i >= 0; i-- {
			m.cfg.AddRecent(recent[i])
		}
		if msg.err != nil {
			m.setStatus(fmt.Sprintf(m.t.StatusConfig, msg.err), true)
		}
		if m.screen == screenPicker && m.pickInput.Value() == "" && len(m.cfg.RecentDirs) > 0 {
			m.pickIdx = 0
			m.pickInput.SetValue(m.cfg.RecentDirs[0])
			m.pickInput.CursorEnd()
		}
		if len(recent) > 0 {
			return m, m.saveConfig()
		}
		return m, nil

	case configSavedMsg:
		if msg.err != nil {
			m.setStatus(fmt.Sprintf(m.t.StatusSaveFailed, msg.err), true)
		}
		return m, nil

	case openedMsg:
		if msg.err != nil {
			// Back to the picker with the path still there to correct.
			m.screen = screenPicker
			m.openErr = msg.err.Error()
			if m.pickInput.Value() == "" {
				m.pickInput.SetValue(msg.dir)
				m.pickInput.CursorEnd()
			}
			m.layout()
			return m, m.pickInput.Focus()
		}
		return m, m.opened(msg.sess)

	case deepDoneMsg:
		m.deepRunning = false
		if msg.err != nil && !errors.Is(msg.err, context.Canceled) {
			m.setStatus(fmt.Sprintf(m.t.StatusDeepWarning, msg.err), true)
		}
		// Whatever is on screen may have been computed from a partial index.
		return m, m.rerun()

	case tickMsg:
		if !m.busy() {
			m.ticking = false
			return m, nil
		}
		cmds := []tea.Cmd{m.tickCmd()}
		if m.deepRunning && m.applied.NeedsDeep() && time.Since(m.lastRerun) >= deepRerun {
			cmds = append(cmds, m.rerun())
		}
		return m, tea.Batch(cmds...)

	case debounceMsg:
		if msg.seq != m.typeSeq {
			return m, nil // more typing happened since
		}
		return m, m.runQuery()

	case resultMsg:
		if msg.seq != m.seq {
			return m, nil // a newer query is already on its way
		}
		// A re-run of the same query (the body index grew) keeps the user's
		// place; a different query starts at its best match, the top.
		same := m.res != nil && m.res.Query.Raw == msg.res.Query.Raw
		m.res, m.incomplete = msg.res, msg.incomplete
		if !same {
			m.cursor, m.top = -1, 0
		}
		return m, m.rebuildRows()

	case previewMsg:
		delete(m.previewing, msg.threadID)
		if len(m.previews) >= previewCacheSize {
			m.previews = map[string]map[string]parsedMessage{}
		}
		m.previews[msg.threadID] = msg.msgs
		if t := m.currentThread(); t != nil && t.ID == msg.threadID {
			m.refreshPreview()
		}
		return m, nil

	case exportDoneMsg:
		m.exp.phase, m.exp.result, m.exp.err = exportDone, msg.result, msg.err
		return m, nil

	case openFileMsg:
		if msg.err != nil {
			m.setStatus(fmt.Sprintf(m.t.StatusOpenFailed, msg.err), true)
		} else {
			m.setStatus(fmt.Sprintf(m.t.StatusOpened, tildePath(msg.path, m.home)), false)
		}
		return m, nil
	}
	return m, nil
}

func (m *Model) setStatus(s string, warn bool) {
	m.status, m.statusWarn = clean(s), warn
}

// opened switches to the main screen: metadata search works at once, body
// indexing continues in the background.
func (m *Model) opened(s *app.Session) tea.Cmd {
	m.sess = s
	m.screen = screenMain
	m.focus = focusQuery
	m.accounts = map[string]bool{}
	for _, sn := range s.Scan.Snapshots {
		if strings.Contains(sn.Account, "@") {
			m.accounts[strings.ToLower(sn.Account)] = true
		}
	}
	if s.CacheNote != "" {
		m.setStatus(fmt.Sprintf(m.t.StatusNoCache, s.CacheNote), true)
	}
	m.cfg.AddRecent(s.Root)
	m.layout()
	return tea.Batch(m.input.Focus(), m.saveConfig(), m.startDeep(), m.runQuery())
}

// layout recomputes every size that depends on the window.
func (m *Model) layout() {
	if m.w < minWidth || m.h < minHeight {
		return
	}
	cw := m.w - 4
	for _, in := range []*struct {
		prompt string
		w      *int
	}{
		{m.input.Prompt, &m.input.Width},
		{m.pickInput.Prompt, &m.pickInput.Width},
		{m.saveInput.Prompt, &m.saveInput.Width},
		{m.exp.input.Prompt, &m.exp.input.Width},
	} {
		// One cell is the cursor when it sits behind the last character.
		*in.w = max(cw-width(in.prompt)-1, 1)
	}
	_, pw := m.paneWidths()
	m.vp.Width, m.vp.Height = pw, m.bodyHeight()
	m.overlayVP.Width, m.overlayVP.Height = cw, m.h-3
	m.fillOverlay()
	m.clampList()
	m.refreshPreview()
}

func (m *Model) bodyHeight() int { return m.h - 8 }

// paneWidths splits the inner width between list and preview; the three
// vertical borders take the rest.
func (m *Model) paneWidths() (list, preview int) {
	list = min(max(m.w*42/100, 34), 64)
	return list, m.w - 3 - list
}

func (m *Model) pageRows() int { return max(m.bodyHeight()/2, 1) }

func (m *Model) currentRow() *row {
	if m.cursor < 0 || m.cursor >= len(m.rows) {
		return nil
	}
	return &m.rows[m.cursor]
}

func (m *Model) currentThread() *model.Thread {
	if r := m.currentRow(); r != nil {
		return r.hit.Thread
	}
	return nil
}

func (m *Model) currentMessage() *model.Message {
	t := m.currentThread()
	if t == nil || m.msgCursor < 0 || m.msgCursor >= len(t.Messages) {
		return nil
	}
	return t.Messages[m.msgCursor]
}

// rebuildRows recomputes the list from the results and the selection, keeping
// the cursor on the conversation it was on when that is still listed.
func (m *Model) rebuildRows() tea.Cmd {
	prev := ""
	if t := m.currentThread(); t != nil {
		prev = t.ID
	}
	m.rows = m.rows[:0]
	listed := map[string]bool{}
	if m.res != nil {
		for _, h := range m.res.Threads {
			m.rows = append(m.rows, row{hit: h})
			listed[h.Thread.ID] = true
		}
	}
	// Selected conversations outside the results stay visible: an export
	// must never include something the user cannot see.
	if m.hasUnlistedSelection(listed) {
		for _, t := range m.sess.Threads {
			if m.selected[t.ID] && !listed[t.ID] {
				m.rows = append(m.rows, row{hit: app.ThreadHit{Thread: t}, pinned: true})
			}
		}
	}
	m.cursor = 0
	for i := range m.rows {
		if m.rows[i].hit.Thread.ID == prev {
			m.cursor = i
			break
		}
	}
	m.clampList()
	if t := m.currentThread(); t == nil || t.ID != prev {
		m.resetMessageCursor()
		m.vp.GotoTop()
	}
	m.refreshPreview()
	return m.previewCmd(m.currentThread())
}

func (m *Model) hasUnlistedSelection(listed map[string]bool) bool {
	if m.sess == nil {
		return false
	}
	for id := range m.selected {
		if !listed[id] {
			return true
		}
	}
	return false
}

// clampList keeps cursor and scroll offset inside the list.
func (m *Model) clampList() {
	m.cursor = max(min(m.cursor, len(m.rows)-1), 0)
	page := m.pageRows()
	if m.cursor < m.top {
		m.top = m.cursor
	}
	if m.cursor >= m.top+page {
		m.top = m.cursor - page + 1
	}
	m.top = max(min(m.top, len(m.rows)-page), 0)
}

// resetMessageCursor points at the first matching message of the thread,
// which is the one the user most likely wants to open.
func (m *Model) resetMessageCursor() {
	m.msgCursor = 0
	r := m.currentRow()
	if r == nil || len(r.hit.Matched) == 0 {
		return
	}
	for i, msg := range r.hit.Thread.Messages {
		if msg == r.hit.Matched[0] {
			m.msgCursor = i
			return
		}
	}
}

func (m *Model) moveCursor(to int) tea.Cmd {
	before := m.cursor
	m.cursor = to
	m.clampList()
	if m.cursor == before {
		return nil
	}
	m.resetMessageCursor()
	m.vp.GotoTop()
	m.refreshPreview()
	return m.previewCmd(m.currentThread())
}

func (m *Model) moveMessage(delta int) {
	t := m.currentThread()
	if t == nil {
		return
	}
	m.msgCursor = max(min(m.msgCursor+delta, len(t.Messages)-1), 0)
	m.refreshPreview()
	if m.msgCursor < len(m.msgLines) {
		line := m.msgLines[m.msgCursor]
		if line < m.vp.YOffset || line >= m.vp.YOffset+m.vp.Height-1 {
			m.vp.SetYOffset(line)
		}
	}
}

func (m *Model) setFocus(f focus) tea.Cmd {
	m.focus = f
	if f == focusQuery {
		return m.input.Focus()
	}
	m.input.Blur()
	return nil
}

func (m *Model) key(k tea.KeyMsg) tea.Cmd {
	s := k.String()
	if s == "ctrl+c" {
		m.cancel()
		return tea.Quit
	}
	if m.w < minWidth || m.h < minHeight {
		if s == "q" {
			m.cancel()
			return tea.Quit
		}
		return nil
	}
	switch m.screen {
	case screenPicker:
		return m.keyPicker(k)
	case screenLoading:
		return nil
	}
	if m.overlay != overlayNone {
		return m.keyOverlay(k)
	}
	m.status = "" // a status line describes the previous action only

	// Keys that work wherever the focus is.
	switch s {
	case "ctrl+s":
		if strings.TrimSpace(m.input.Value()) == "" {
			return nil
		}
		m.overlay = overlaySave
		m.saveInput.SetValue("")
		return m.saveInput.Focus()
	case "ctrl+r":
		m.overlay = overlayLoad
		m.loadNames = m.loadNames[:0]
		for name := range m.cfg.SavedQueries {
			m.loadNames = append(m.loadNames, name)
		}
		sort.Strings(m.loadNames)
		m.loadIdx = 0
		return nil
	case "tab":
		return m.setFocus((m.focus + 1) % 3)
	case "shift+tab":
		return m.setFocus((m.focus + 2) % 3)
	}

	switch m.focus {
	case focusQuery:
		return m.keyQuery(k)
	case focusList:
		return m.keyList(s)
	}
	return m.keyPreview(s)
}

func (m *Model) keyQuery(k tea.KeyMsg) tea.Cmd {
	switch k.String() {
	case "enter", "down", "esc":
		return m.setFocus(focusList)
	}
	before := m.input.Value()
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(k)
	if m.input.Value() != before {
		return tea.Batch(cmd, m.scheduleQuery())
	}
	return cmd
}

// keyShared handles the actions available from both list and preview. The
// second result says whether the key was consumed.
func (m *Model) keyShared(s string) (tea.Cmd, bool) {
	switch s {
	case "q":
		m.cancel()
		return tea.Quit, true
	case "/":
		return m.setFocus(focusQuery), true
	case " ":
		if t := m.currentThread(); t != nil {
			if m.selected[t.ID] {
				delete(m.selected, t.ID)
			} else {
				m.selected[t.ID] = true
			}
			return m.rebuildRows(), true
		}
		return nil, true
	case "t":
		m.matchedOnly = !m.matchedOnly
		m.setStatus(fmt.Sprintf(m.t.StatusMode, m.modeName()), false)
		return nil, true
	case "r":
		return m.selectRelated(), true
	case "e":
		return m.openExport(), true
	case "o":
		msg := m.currentMessage()
		if msg == nil {
			return nil, true
		}
		path := msg.EMLPath
		if path == "" {
			path = msg.PartsDir
		}
		if path == "" {
			m.setStatus(m.t.StatusNoFile, true)
			return nil, true
		}
		return m.openFileCmd(path), true
	case "!":
		m.overlay = overlayHealth
		m.overlayLines = m.sess.HealthReport(m.t)
		m.fillOverlay()
		m.overlayVP.GotoTop()
		return nil, true
	case "?":
		m.overlay = overlayHelp
		m.overlayLines = strings.Split(m.t.Help, "\n")
		m.fillOverlay()
		m.overlayVP.GotoTop()
		return nil, true
	}
	return nil, false
}

func (m *Model) keyList(s string) tea.Cmd {
	if cmd, ok := m.keyShared(s); ok {
		return cmd
	}
	switch s {
	case "up", "k":
		return m.moveCursor(m.cursor - 1)
	case "down", "j":
		return m.moveCursor(m.cursor + 1)
	case "pgup":
		return m.moveCursor(m.cursor - m.pageRows())
	case "pgdown":
		return m.moveCursor(m.cursor + m.pageRows())
	case "g", "home":
		return m.moveCursor(0)
	case "G", "end":
		return m.moveCursor(len(m.rows) - 1)
	case "enter":
		return m.setFocus(focusPreview)
	case "a":
		return m.toggleAll()
	}
	return nil
}

func (m *Model) keyPreview(s string) tea.Cmd {
	if cmd, ok := m.keyShared(s); ok {
		return cmd
	}
	switch s {
	case "up", "k":
		m.moveMessage(-1)
	case "down", "j":
		m.moveMessage(1)
	case "pgup":
		m.vp.PageUp()
	case "pgdown":
		m.vp.PageDown()
	case "g", "home":
		m.vp.GotoTop()
	case "G", "end":
		m.vp.GotoBottom()
	case "esc":
		return m.setFocus(focusList)
	}
	return nil
}

func (m *Model) modeName() string {
	if m.matchedOnly {
		return m.t.ModeMatched
	}
	return m.t.ModeWhole
}

// toggleAll selects every result, or clears the selection when they all are
// selected already.
func (m *Model) toggleAll() tea.Cmd {
	all := true
	n := 0
	for _, r := range m.rows {
		if !r.pinned {
			n++
			all = all && m.selected[r.hit.Thread.ID]
		}
	}
	if all || n == 0 {
		m.selected = map[string]bool{}
	} else {
		for _, r := range m.rows {
			if !r.pinned {
				m.selected[r.hit.Thread.ID] = true
			}
		}
	}
	return m.rebuildRows()
}

// selectRelated selects the current conversation together with the ones
// thread reconstruction could not link to it but that look like the same
// exchange.
func (m *Model) selectRelated() tea.Cmd {
	t := m.currentThread()
	if t == nil {
		return nil
	}
	n := 0
	for _, id := range t.Related {
		if m.sess.Thread(id) != nil {
			m.selected[id] = true
			n++
		}
	}
	if n == 0 {
		m.setStatus(m.t.StatusNoRelated, false)
		return nil
	}
	m.selected[t.ID] = true
	m.setStatus(fmt.Sprintf(m.t.StatusRelated, n), false)
	return m.rebuildRows()
}

// exportHits is what "e" would export: the selection, or every result when
// nothing is selected.
func (m *Model) exportHits() (hits []app.ThreadHit, fromSelection bool) {
	fromSelection = len(m.selected) > 0
	for _, r := range m.rows {
		if (!fromSelection && !r.pinned) || m.selected[r.hit.Thread.ID] {
			hits = append(hits, r.hit)
		}
	}
	return hits, fromSelection
}

func (m *Model) openExport() tea.Cmd {
	hits, fromSel := m.exportHits()
	if len(hits) == 0 || m.res == nil {
		m.setStatus(m.t.StatusNothing, true)
		return nil
	}
	dir := m.cfg.LastOutDir
	if dir == "" {
		dir = defaultOutDir
	}
	m.overlay = overlayExport
	m.exp = exportState{phase: exportEdit, input: m.exp.input, hits: hits, fromSel: fromSel, query: m.res.Query.Raw}
	m.exp.input.SetValue(dir)
	m.exp.input.CursorEnd()
	return m.exp.input.Focus()
}

func (m *Model) closeOverlay() tea.Cmd {
	m.overlay = overlayNone
	m.saveInput.Blur()
	m.exp.input.Blur()
	if m.focus == focusQuery {
		return m.input.Focus()
	}
	return nil
}

func (m *Model) keyOverlay(k tea.KeyMsg) tea.Cmd {
	s := k.String()
	switch m.overlay {
	case overlayHelp, overlayHealth:
		switch s {
		case "up", "k":
			m.overlayVP.ScrollUp(1)
		case "down", "j":
			m.overlayVP.ScrollDown(1)
		case "pgup":
			m.overlayVP.PageUp()
		case "pgdown", " ":
			m.overlayVP.PageDown()
		case "g", "home":
			m.overlayVP.GotoTop()
		case "G", "end":
			m.overlayVP.GotoBottom()
		case "esc", "q", "enter", "?", "!":
			return m.closeOverlay()
		}

	case overlaySave:
		switch s {
		case "esc":
			return m.closeOverlay()
		case "enter":
			name := strings.TrimSpace(m.saveInput.Value())
			if name == "" {
				return nil
			}
			m.cfg.SaveQuery(name, m.input.Value())
			m.setStatus(fmt.Sprintf(m.t.StatusSaved, name), false)
			return tea.Batch(m.closeOverlay(), m.saveConfig())
		}
		var cmd tea.Cmd
		m.saveInput, cmd = m.saveInput.Update(k)
		return cmd

	case overlayLoad:
		switch s {
		case "esc", "q":
			return m.closeOverlay()
		case "up", "k":
			m.loadIdx = max(m.loadIdx-1, 0)
		case "down", "j":
			m.loadIdx = max(min(m.loadIdx+1, len(m.loadNames)-1), 0)
		case "d", "delete":
			if m.loadIdx < len(m.loadNames) {
				m.cfg.DeleteQuery(m.loadNames[m.loadIdx])
				m.loadNames = append(m.loadNames[:m.loadIdx], m.loadNames[m.loadIdx+1:]...)
				m.loadIdx = max(min(m.loadIdx, len(m.loadNames)-1), 0)
				return m.saveConfig()
			}
		case "enter":
			if m.loadIdx >= len(m.loadNames) {
				return m.closeOverlay()
			}
			name := m.loadNames[m.loadIdx]
			m.input.SetValue(m.cfg.SavedQueries[name])
			m.input.CursorEnd()
			m.setStatus(fmt.Sprintf(m.t.StatusLoaded, name), false)
			return tea.Batch(m.closeOverlay(), m.runQuery())
		}

	case overlayExport:
		return m.keyExport(k)
	}
	return nil
}

func (m *Model) keyExport(k tea.KeyMsg) tea.Cmd {
	s := k.String()
	switch m.exp.phase {
	case exportRunning:
		return nil // the copy cannot be half-cancelled from here; Ctrl+C quits
	case exportDone:
		if s == "enter" || s == "esc" || s == "q" {
			return m.closeOverlay()
		}
		return nil
	}
	switch s {
	case "esc":
		return m.closeOverlay()
	case "ctrl+t":
		m.matchedOnly = !m.matchedOnly
		return nil
	case "enter":
		dir := expandHome(m.exp.input.Value(), m.home)
		if dir == "" {
			return nil
		}
		m.exp.outDir = dir
		m.exp.phase = exportRunning
		m.exp.input.Blur()
		// Remember what was typed, not its expansion, so "~/x" stays "~/x".
		m.cfg.LastOutDir = strings.TrimSpace(m.exp.input.Value())
		return tea.Batch(m.exportCmd(), m.saveConfig(), m.startTick())
	}
	var cmd tea.Cmd
	m.exp.input, cmd = m.exp.input.Update(k)
	return cmd
}

func (m *Model) keyPicker(k tea.KeyMsg) tea.Cmd {
	recent := m.cfg.RecentDirs
	switch k.String() {
	case "up":
		if len(recent) > 0 {
			m.pickIdx = max(m.pickIdx-1, 0)
			m.pickInput.SetValue(recent[m.pickIdx])
			m.pickInput.CursorEnd()
		}
		return nil
	case "down":
		if len(recent) > 0 {
			m.pickIdx = min(m.pickIdx+1, len(recent)-1)
			m.pickInput.SetValue(recent[m.pickIdx])
			m.pickInput.CursorEnd()
		}
		return nil
	case "enter":
		dir := expandHome(m.pickInput.Value(), m.home)
		if dir == "" {
			return nil
		}
		m.pickInput.Blur()
		return m.startOpen(dir)
	}
	var cmd tea.Cmd
	m.pickInput, cmd = m.pickInput.Update(k)
	return cmd
}
