package tui

import (
	"fmt"
	"strings"

	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/app"
	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/model"
	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/query"
)

// View renders the whole screen: exactly m.h lines, none wider than m.w.
func (m *Model) View() string {
	if m.w <= 0 || m.h <= 0 {
		return ""
	}
	var lines []string
	switch {
	case m.w < minWidth || m.h < minHeight:
		lines = m.viewTooSmall()
	case m.screen == screenPicker:
		lines = m.viewPicker()
	case m.screen == screenLoading:
		lines = m.viewLoading()
	case m.overlay != overlayNone:
		lines = m.viewOverlay()
	default:
		lines = m.viewMain()
	}
	if len(lines) > m.h {
		lines = lines[:m.h]
	}
	for i, l := range lines {
		// Every builder above already fits its lines; this is the backstop
		// that keeps a mistake there from wrapping and scrambling the screen.
		if width(l) > m.w {
			lines[i] = pad(l, m.w)
		}
	}
	return strings.Join(lines, "\n")
}

func (m *Model) viewTooSmall() []string {
	msg := fmt.Sprintf(m.t.TooSmall, m.w, m.h)
	lines := wrap([]chunk{{text: msg}}, m.w, "")
	if len(lines) > m.h {
		lines = lines[:m.h]
	}
	return lines
}

// frame draws the outer box: a title in the top border, content lines, and
// footer lines above the bottom border. The result is always m.h lines.
func (m *Model) frame(title string, content, footer []string) []string {
	cw := m.w - 4
	lines := make([]string, 0, m.h)
	lines = append(lines, m.topBorder(title))
	rows := m.h - 2 - len(footer)
	for i := range rows {
		l := ""
		if i < len(content) {
			l = content[i]
		}
		lines = append(lines, "│ "+pad(l, cw)+" │")
	}
	for _, l := range footer {
		lines = append(lines, "│ "+pad(l, cw)+" │")
	}
	return append(lines, "└"+strings.Repeat("─", m.w-2)+"┘")
}

func (m *Model) topBorder(title string) string {
	inner := m.w - 2
	title = trunc(title, inner-2)
	return "┌ " + m.st.title.Render(title) + " " + strings.Repeat("─", inner-2-width(title)) + "┐"
}

func (m *Model) dim(s string) string { return m.st.dim.Render(s) }

func (m *Model) statusLine() string {
	if m.status == "" {
		return ""
	}
	if m.statusWarn {
		return m.st.warn.Render(m.status)
	}
	return m.st.ok.Render(m.status)
}

func (m *Model) viewPicker() []string {
	cw := m.w - 4
	content := []string{"", m.pickInput.View(), ""}
	if m.openErr != "" {
		for _, l := range wrap([]chunk{{clean(fmt.Sprintf(m.t.OpenFailed, m.openErr)), &m.st.err}}, cw, "") {
			content = append(content, l)
		}
		content = append(content, "")
	}
	content = append(content, m.st.bold.Render(m.t.PickerRecent))
	if len(m.cfg.RecentDirs) == 0 {
		content = append(content, m.dim("  "+m.t.PickerNoRecent))
	}
	for i, d := range m.cfg.RecentDirs {
		mark := "  "
		if i == m.pickIdx {
			mark = "> "
		}
		line := mark + trunc(clean(tildePath(d, m.home)), cw-2)
		if i == m.pickIdx {
			line = m.st.bold.Render(line)
		}
		content = append(content, line)
	}
	return m.frame("pmf · "+m.t.PickerTitle, content, []string{m.statusLine(), m.dim(m.t.PickerHint)})
}

func (m *Model) viewLoading() []string {
	cw := m.w - 4
	done, total := 0, 0
	if m.scanProg != nil {
		done, total = m.scanProg.get()
	}
	content := []string{
		"",
		trunc(fmt.Sprintf(m.t.LoadingTitle, clean(tildePath(m.loadingDir, m.home))), cw),
		"",
		fmt.Sprintf(m.t.LoadingScan, done, total),
		bar(done, total, min(cw, 50)),
	}
	return m.frame("pmf", content, []string{"", ""})
}

// bar is a text progress bar w cells wide.
func bar(done, total, w int) string {
	if w < 3 {
		return ""
	}
	fill := 0
	if total > 0 {
		fill = min(done*(w-2)/total, w-2)
	}
	return "[" + strings.Repeat("#", fill) + strings.Repeat(".", w-2-fill) + "]"
}

// titleText fills the top border. When it does not fit, the folder path is
// what gets shortened (from the left, its tail being the telling part): the
// indexing state at the end must stay visible.
func (m *Model) titleText() string {
	s := m.sess
	info := fmt.Sprintf(m.t.TitleSnapshots, len(s.Scan.Snapshots)) + " · " +
		fmt.Sprintf(m.t.TitleMessages, thousands(len(s.Scan.Messages)))
	if n := len(s.Scan.Snapshots); n > 0 && !s.Scan.Snapshots[n-1].Time.IsZero() {
		info += " · " + fmt.Sprintf(m.t.TitleLatest, s.Scan.Snapshots[n-1].Time.Format("2006-01-02"))
	}
	deepState := m.t.DeepReady
	if m.deepRunning {
		pct := 0
		if done, total := m.deepProg.get(); total > 0 {
			pct = done * 100 / total
		}
		deepState = fmt.Sprintf(m.t.DeepPercent, pct)
	}
	const sep = " ── "
	rest := sep + info + sep + deepState
	path := truncLeft(clean(tildePath(s.Root, m.home)), max(m.w-4-width("pmf"+sep+rest), 8))
	return "pmf" + sep + path + rest
}

// truncLeft shortens plain text to w cells by dropping its beginning.
func truncLeft(s string, w int) string {
	if width(s) <= w {
		return s
	}
	r := []rune(s)
	for len(r) > 0 && width(string(r))+1 > w {
		r = r[1:]
	}
	return "…" + string(r)
}

// termBar is the line under the query: per-term counts on the left (or the
// reason the typed query is not applied), the result summary on the right.
func (m *Model) termBar(w int) string {
	var left []string
	if m.parseErr != "" {
		left = append(left, m.st.warn.Render(clean(fmt.Sprintf(m.t.ParseError, m.parseErr))))
	} else if m.res != nil {
		for _, tc := range m.res.TermCounts {
			label := clean(tc.Term.Text)
			if tc.Term.Field != "" {
				label = tc.Term.Field + ":" + label
			}
			label = fmt.Sprintf("%s %d", trunc(label, 24), tc.Count)
			if tc.Count == 0 {
				// A term that matches nothing on its own is usually a typo.
				if m.st.plain {
					label += " (!)"
				}
				label = m.st.warn.Render(label)
			}
			left = append(left, label)
		}
	}
	if m.incomplete {
		left = append(left, m.dim(m.t.Incomplete))
	}
	threads, msgs := 0, 0
	if m.res != nil {
		threads, msgs = len(m.res.Threads), m.res.Messages
	}
	right := fmt.Sprintf(m.t.ResultSummary, threads, msgs)
	if n := len(m.selected); n > 0 {
		right += " · " + fmt.Sprintf(m.t.SelectedCount, n)
	}
	right += " · " + m.modeName()
	return leftRight(strings.Join(left, " · "), right, w)
}

func (m *Model) viewMain() []string {
	cw := m.w - 4
	lw, pw := m.paneWidths()
	bodyH := m.bodyHeight()

	lines := append(make([]string, 0, m.h), m.topBorder(m.titleText()),
		"│ "+pad(m.input.View(), cw)+" │",
		"│ "+m.termBar(cw)+" │",
		"├"+strings.Repeat("─", lw)+"┬"+strings.Repeat("─", pw)+"┤",
	)
	list := m.listLines(lw, bodyH)
	preview := strings.Split(m.vp.View(), "\n")
	for i := range bodyH {
		p := ""
		if i < len(preview) {
			p = preview[i]
		}
		lines = append(lines, "│"+list[i]+"│"+pad(p, pw)+"│")
	}
	hints := m.t.HintsList
	switch m.focus {
	case focusQuery:
		hints = m.t.HintsQuery
	case focusPreview:
		hints = m.t.HintsPreview
	}
	return append(lines,
		"├"+strings.Repeat("─", lw)+"┴"+strings.Repeat("─", pw)+"┤",
		"│ "+pad(m.statusLine(), cw)+" │",
		"│ "+pad(m.dim(trunc(hints, cw)), cw)+" │",
		"└"+strings.Repeat("─", m.w-2)+"┘",
	)
}

// displayName is how a correspondent is shown in the narrow list.
func (m *Model) displayName(a model.Address) string {
	if m.accounts[strings.ToLower(a.Address)] {
		return m.t.Me
	}
	if a.Name != "" {
		return clean(a.Name)
	}
	return clean(a.Address)
}

// participants lists who wrote in the thread; for a thread only the account
// owner wrote in, the first recipient says what it is about.
func (m *Model) participants(t *model.Thread) string {
	var names []string
	seen := map[string]bool{}
	onlyMe := true
	for _, msg := range t.Messages {
		n := m.displayName(msg.Sender)
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		names = append(names, n)
		onlyMe = onlyMe && n == m.t.Me
	}
	if onlyMe && len(t.Messages) > 0 && len(t.Messages[0].To) > 0 {
		names = append(names, "→ "+m.displayName(t.Messages[0].To[0]))
		return strings.Join(names, " ")
	}
	return strings.Join(names, ", ")
}

// listLines renders the conversation list, two lines per conversation,
// exactly h lines of w cells.
func (m *Model) listLines(w, h int) []string {
	lines := make([]string, 0, h)
	if len(m.rows) == 0 {
		msg := ""
		if m.res != nil {
			msg = " " + m.t.NoResults
		}
		lines = append(lines, pad(m.dim(trunc(msg, w)), w))
	}
	for i := m.top; i < len(m.rows) && len(lines)+2 <= h; i++ {
		r := &m.rows[i]
		t := r.hit.Thread
		mark, box := " ", "[ ]"
		if i == m.cursor {
			mark = ">"
		}
		if m.selected[t.ID] {
			box = "[x]"
		}
		count := fmt.Sprint(len(t.Messages))
		if n := len(r.hit.Matched); n > 0 && n < len(t.Messages) {
			count = fmt.Sprintf("%d/%d", n, len(t.Messages))
		}
		if n := t.AttachmentCount(); n > 0 {
			count += fmt.Sprintf(" 📎%d", n)
		}
		head := mark + box + " " + t.Last().Local().Format("2006-01-02") + " "
		line1 := head + leftRight(trunc(m.participants(t), w-width(head)-width(count)-2), count, w-width(head)-1)

		subject := clean(t.Subject())
		if strings.TrimSpace(subject) == "" {
			subject = m.t.NoSubject
		}
		where := clean(strings.Join(t.Folders(), ", "))
		if r.pinned {
			where = m.t.Pinned
		}
		where = trunc(where, w/3)
		line2 := "     " + leftRight(trunc(subject, w-7-width(where)), where, w-6)

		line1, line2 = pad(line1, w), pad(line2, w)
		switch {
		case i == m.cursor && m.focus == focusList:
			line1, line2 = m.st.cursor.Render(line1), m.st.cursor.Render(line2)
		case i == m.cursor:
			line1, line2 = m.st.bold.Render(line1), m.st.bold.Render(line2)
		default:
			line2 = m.dim(line2)
		}
		lines = append(lines, line1, line2)
	}
	for len(lines) < h {
		lines = append(lines, strings.Repeat(" ", w))
	}
	return lines
}

func addressList(as []model.Address) string {
	parts := make([]string, len(as))
	for i, a := range as {
		parts[i] = clean(a.String())
	}
	return strings.Join(parts, ", ")
}

// refreshPreview rebuilds the right pane for the conversation under the
// cursor. It is called when its inputs change, not on every View.
func (m *Model) refreshPreview() {
	m.msgLines = m.msgLines[:0]
	r := m.currentRow()
	if r == nil || m.vp.Width < 4 {
		m.vp.SetContent("")
		return
	}
	w := m.vp.Width - 1 // one cell of left margin
	t := r.hit.Thread
	var terms, bodyTerms []string
	if m.res != nil {
		for _, term := range m.res.Query.Terms() {
			terms = append(terms, term.Text)
			if term.Field == "" || term.Field == "body" {
				bodyTerms = append(bodyTerms, term.Text)
			}
		}
	}

	var lines []string
	add := func(chunks []chunk, indent string) {
		lines = append(lines, wrap(chunks, w, indent)...)
	}
	subject := t.Subject()
	if strings.TrimSpace(clean(subject)) == "" {
		subject = m.t.NoSubject
	}
	add(append([]chunk{{m.t.LabelSubject, &m.st.bold}}, m.st.segments(app.Highlight(subject, terms), &m.st.bold)...), "")
	add([]chunk{{fmt.Sprintf(m.t.PreviewRange, t.First().Local().Format("2006-01-02"),
		t.Last().Local().Format("2006-01-02"), len(t.Messages), t.AttachmentCount()), &m.st.dim}}, "")
	if f := t.Folders(); len(f) > 0 {
		add([]chunk{{m.t.LabelFolders + clean(strings.Join(f, ", ")), &m.st.dim}}, "")
	}
	if n := len(t.Related); n > 0 {
		add([]chunk{{fmt.Sprintf(m.t.RelatedCount, n), &m.st.dim}}, "")
	}
	lines = append(lines, m.dim(strings.Repeat("─", w)))

	parsed, loaded := m.previews[t.ID]
	for i, msg := range t.Messages {
		m.msgLines = append(m.msgLines, len(lines))
		hits, matched := r.hit.Hits[msg.ID]
		mark := " "
		if i == m.msgCursor {
			mark = "▶"
		}
		head := []chunk{{fmt.Sprintf("%s%02d %s ", mark, i+1, msg.Time.Local().Format("01-02 15:04")), &m.st.bold}}
		add(append(head, m.st.segments(app.Highlight(msg.Sender.String(), terms), nil)...), "    ")

		rcpt := "→ " + addressList(msg.To)
		if len(msg.CC) > 0 {
			rcpt += "  cc " + addressList(msg.CC)
		}
		if len(msg.BCC) > 0 {
			rcpt += "  bcc " + addressList(msg.BCC)
		}
		add(append([]chunk{{"    ", nil}}, m.st.segments(app.Highlight(rcpt, terms), &m.st.dim)...), "      ")
		if msg.Subject != t.Subject() {
			add(append([]chunk{{"    ", nil}}, m.st.segments(app.Highlight(msg.Subject, terms), nil)...), "      ")
		}
		if msg.State != model.StateOK {
			add([]chunk{{"    " + m.t.MessageStates[msg.State.String()], &m.st.warn}}, "      ")
		}
		if note := app.HitNote(hits); note != "" {
			add([]chunk{{"    " + m.t.LabelHits + clean(note), &m.st.ok}}, "      ")
		}

		pm := parsed[msg.ID]
		for _, a := range m.attachmentNames(msg, pm) {
			add(append([]chunk{{"    📎 ", nil}}, m.st.segments(app.Highlight(a, terms), nil)...), "      ")
		}
		switch {
		case !loaded && msg.State != model.StateMissing:
			if i < previewMaxMessages {
				add([]chunk{{"    " + m.t.PreviewWait, &m.st.dim}}, "    ")
			}
		case pm.parsed != nil:
			if pm.err != "" {
				add([]chunk{{"    " + clean(fmt.Sprintf(m.t.ParseWarning, pm.err)), &m.st.warn}}, "      ")
			}
			m.bodyLines(add, pm, matched && hasLoc(hits, query.LocBody), hasLoc(hits, query.LocNested), bodyTerms)
		}
		lines = append(lines, "")
	}
	for i, l := range lines {
		lines[i] = " " + l
	}
	m.vp.SetContent(strings.Join(lines, "\n"))
}

func hasLoc(hits []query.Hit, loc query.Loc) bool {
	for _, h := range hits {
		if h.Loc == loc {
			return true
		}
	}
	return false
}

// attachmentNames prefers the metadata list, which has sizes; orphan .eml
// files have none, so the MIME tree is the fallback.
func (m *Model) attachmentNames(msg *model.Message, pm parsedMessage) []string {
	var out []string
	for _, a := range msg.Attachments {
		out = append(out, fmt.Sprintf("%s (%s)", a.Name, app.HumanSize(a.Size)))
	}
	if len(out) == 0 && pm.parsed != nil {
		for _, a := range pm.parsed.Attachments {
			out = append(out, fmt.Sprintf("%s (%s)", a.Name, app.HumanSize(a.Size)))
		}
	}
	return out
}

// bodyLines adds excerpts around the hits, or the opening lines when the
// body itself did not match. The full text is never dumped: it holds both
// the plain and the HTML rendering of a multipart/alternative message.
func (m *Model) bodyLines(add func([]chunk, string), pm parsedMessage, bodyHit, nestedHit bool, terms []string) {
	const indent = "    "
	shown := false
	if bodyHit {
		for _, sn := range app.Snippets(pm.parsed.Text, terms, 3, 50) {
			add(append([]chunk{{indent, nil}}, m.st.segments(sn, nil)...), indent)
			shown = true
		}
	}
	if nestedHit {
		for _, n := range pm.parsed.Nested {
			text := "From: " + n.From + "\nTo: " + n.To + "\nCc: " + n.Cc + "\nSubject: " + n.Subject + "\n" + n.Text
			for _, sn := range app.Snippets(text, terms, 2, 50) {
				add(append([]chunk{{indent + m.t.LabelNested, &m.st.dim}}, m.st.segments(sn, nil)...), indent)
				shown = true
			}
		}
	}
	if shown {
		return
	}
	first := app.FirstLines(pm.parsed.Text, 3)
	if len(first) == 0 {
		add([]chunk{{indent + m.t.LabelNoBody, &m.st.dim}}, indent)
		return
	}
	for _, l := range first {
		// One line each: the opening is context, not content to read here.
		add([]chunk{{indent + trunc(clean(l), max(m.vp.Width-6, 1)), &m.st.dim}}, indent)
	}
}

// fillOverlay wraps the help or health text to the current width.
func (m *Model) fillOverlay() {
	if m.overlay != overlayHelp && m.overlay != overlayHealth {
		return
	}
	var lines []string
	for _, l := range m.overlayLines {
		lines = append(lines, wrap([]chunk{{text: clean(l)}}, m.overlayVP.Width, "    ")...)
	}
	m.overlayVP.SetContent(strings.Join(lines, "\n"))
}

func (m *Model) viewOverlay() []string {
	cw := m.w - 4
	t := m.t
	switch m.overlay {
	case overlayHelp, overlayHealth:
		title := t.HelpTitle
		if m.overlay == overlayHealth {
			title = t.HealthTitle
		}
		return m.frame("pmf · "+title, strings.Split(m.overlayVP.View(), "\n"), []string{m.dim(t.HintsOverlay)})

	case overlaySave:
		content := []string{"", m.dim(trunc(clean(m.input.Value()), cw)), "", m.saveInput.View()}
		return m.frame("pmf · "+t.SaveTitle, content, []string{m.dim(t.SaveHint)})

	case overlayLoad:
		content := []string{""}
		if len(m.loadNames) == 0 {
			content = append(content, m.dim(t.LoadEmpty))
		}
		rows := m.h - 5
		start := max(min(m.loadIdx-rows+1, len(m.loadNames)-rows), 0)
		for i := start; i < len(m.loadNames) && i < start+rows; i++ {
			name := m.loadNames[i]
			line := "  "
			if i == m.loadIdx {
				line = "> "
			}
			line += trunc(clean(name), cw/3) + "  " + clean(m.cfg.SavedQueries[name])
			line = trunc(line, cw)
			if i == m.loadIdx {
				line = m.st.bold.Render(line)
			}
			content = append(content, line)
		}
		return m.frame("pmf · "+t.LoadTitle, content, []string{m.dim(t.LoadHint)})
	}
	return m.viewExport(cw)
}

func (m *Model) viewExport(cw int) []string {
	t, e := m.t, &m.exp
	scope := t.ExportScopeAll
	if e.fromSel {
		scope = t.ExportScopeSel
	}
	content := []string{
		"",
		fmt.Sprintf(t.ExportCount, len(e.hits), app.CountMessages(e.hits, m.matchedOnly)) + " · " + scope,
		fmt.Sprintf(t.ExportMode, m.modeName()),
		"",
	}
	footer := m.dim(t.ExportHint)
	switch e.phase {
	case exportEdit:
		content = append(content, e.input.View())
	case exportRunning:
		done, total := e.prog.get()
		content = append(content, fmt.Sprintf(t.ExportRunning, done, total), bar(done, total, min(cw, 50)))
		footer = ""
	case exportDone:
		footer = m.dim(t.ExportClose)
		if e.err != nil {
			content = append(content, wrap([]chunk{{clean(fmt.Sprintf(t.ExportFailed, e.err)), &m.st.err}}, cw, "  ")...)
			content = append(content, "")
		}
		if res := e.result; res != nil {
			content = append(content, m.st.ok.Render(fmt.Sprintf(t.ExportDone, len(res.Threads), res.Files, app.HumanSize(res.Bytes))))
			content = append(content, wrap([]chunk{{text: "  " + clean(e.outDir)}}, cw, "  ")...)
			// Warnings come before the directory list: they are what needs
			// attention, and the list can be long.
			if len(res.Warnings) > 0 {
				content = append(content, "", m.st.warn.Render(fmt.Sprintf(t.ExportWarnings, len(res.Warnings))))
				content = m.capped(content, res.Warnings, 5, cw)
			}
			dirs := make([]string, len(res.Threads))
			for i, tr := range res.Threads {
				dirs[i] = tr.Dir[strings.LastIndexAny(tr.Dir, `/\`)+1:]
			}
			content = append(content, "")
			content = m.capped(content, dirs, max(m.h-4-len(content), 1), cw)
		}
	}
	return m.frame("pmf · "+t.ExportTitle, content, []string{footer})
}

// capped appends up to n items, one line each, and says how many were left out.
func (m *Model) capped(content, items []string, n, cw int) []string {
	for i, it := range items {
		if i == n {
			return append(content, m.dim("  "+fmt.Sprintf(m.t.Truncated, len(items)-n)))
		}
		content = append(content, "  "+trunc(clean(it), cw-2))
	}
	return content
}
