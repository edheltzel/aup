package tui

import (
	"fmt"
	"math"
	"strings"
	"time"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"charm.land/lipgloss/v2/table"
	"github.com/charmbracelet/x/ansi"

	"github.com/edheltzel/aup/internal/config"
	"github.com/edheltzel/aup/internal/runner"
)

type status int

const (
	pending status = iota
	running
	succeeded
	failed
	skipped
)

type StartedMsg struct{ I int }

type OutputMsg struct {
	I          int
	Data       []byte
	Rows, Cols int
}

type DoneMsg struct {
	I      int
	Result runner.Result
}

type FinishedMsg struct{}

type tickMsg time.Time

type row struct {
	label, color string
	dups         []string
	status       status
	result       runner.Result
	out          screen
	began, ended time.Time
}

type keyMap struct {
	Up, Down, Follow, Type, Ask, Cancel, Quit, Close, Review key.Binding
}

func newKeys() keyMap {
	return keyMap{
		Up:     key.NewBinding(key.WithKeys("k", "up"), key.WithHelp("k/\u2191", "prev step")),
		Down:   key.NewBinding(key.WithKeys("j", "down"), key.WithHelp("j/\u2193", "next step")),
		Follow: key.NewBinding(key.WithKeys("f"), key.WithHelp("f", "follow")),
		Type:   key.NewBinding(key.WithKeys("y", "n", "enter"), key.WithHelp("y/n/enter", "answer step")),
		Ask:    key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "cancel or stop")),
		Cancel: key.NewBinding(key.WithKeys("ctrl+c"), key.WithHelp("ctrl+c", "cancel step")),
		Quit:   key.NewBinding(key.WithKeys("q"), key.WithHelp("q", "quit")),
		Close:  key.NewBinding(key.WithKeys("q", "enter", "esc", "ctrl+c"), key.WithHelp("enter", "close")),
		Review: key.NewBinding(key.WithKeys("tab"), key.WithHelp("tab", "review output")),
	}
}

type Options struct {
	CancelStep func()
	Abort      func()
	Input      func([]byte)
	LogPath    string
	Size       *Size
	Now        func() time.Time
	AutoClose  bool
	CloseAfter time.Duration
	Bad        []config.RowError
}

type Model struct {
	opts                           Options
	rows                           []row
	failureOutput                  []string
	review                         bool
	withSkips                      bool
	tasks                          int
	sel, current                   int
	follow, done, quitting, asking bool
	choice                         int
	width, height                  int
	start, now, closeAt            time.Time
	spin                           spinner.Model
	frame                          int
	vp                             viewport.Model
	help                           help.Model
	keys                           keyMap
}

func New(plan runner.Plan, opts Options) *Model {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	m := &Model{
		opts:    opts,
		tasks:   len(plan.Tasks),
		current: -1,
		follow:  true,
		width:   100,
		height:  30,
		spin:    spinner.New(spinner.WithSpinner(spinner.MiniDot), spinner.WithStyle(lipgloss.NewStyle().Foreground(accent))),
		vp:      viewport.New(),
		help:    help.New(),
		keys:    newKeys(),
	}
	for _, t := range plan.Tasks {
		r := row{label: t.Label, color: t.Color, dups: t.Dups}
		if len(t.Dups) > 0 {
			r.out.head = []string{warn.Render("warning: installed more than once: " + strings.Join(t.Dups, ", ")), ""}
		}
		m.rows = append(m.rows, r)
	}
	for _, s := range plan.Missing {
		m.rows = append(m.rows, row{label: s.Label, color: s.Color, status: skipped})
	}
	m.start = opts.Now()
	m.now = m.start
	m.layout()
	return m
}

func tick() tea.Cmd {
	return tea.Tick(time.Second, func(t time.Time) tea.Msg { return tickMsg(t) })
}

func (m *Model) Init() tea.Cmd { return tea.Batch(m.spin.Tick, tick()) }

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.layout()
	case tickMsg:
		m.now = m.opts.Now()
		if !m.done {
			return m, tick()
		}
		if !m.closeAt.IsZero() {
			if !m.now.Before(m.closeAt) {
				return m, tea.Quit
			}
			return m, tick()
		}
	case spinner.TickMsg:
		var cmd tea.Cmd
		m.spin, cmd = m.spin.Update(msg)
		if !m.done {
			m.frame++
		}
		return m, cmd
	case StartedMsg:
		r := &m.rows[msg.I]
		r.status, r.began = running, m.opts.Now()
		m.current = msg.I
		if m.follow {
			m.sel = msg.I
		}
		m.refresh()
	case OutputMsg:
		m.rows[msg.I].out.Write(msg.Data, msg.Rows, msg.Cols)
		if msg.I == m.sel {
			m.refresh()
		}
	case DoneMsg:
		r := &m.rows[msg.I]
		r.out.Close()
		r.result, r.ended = msg.Result, m.opts.Now()
		r.status = succeeded
		if r.result.SkipReport != "" {
			m.withSkips = true
		}
		if !msg.Result.OK() {
			r.status = failed
			if !r.result.Cancelled && r.result.Err == nil {
				lines := r.out.Lines()
				for i := len(lines) - 1; i >= len(r.out.head); i-- {
					if line := strings.TrimSpace(ansi.Strip(lines[i])); line != "" {
						m.failureOutput = append(m.failureOutput, r.label+" last output: "+line)
						break
					}
				}
			}
		}
		if m.current == msg.I {
			m.current, m.asking = -1, false
		}
		m.refresh()
	case FinishedMsg:
		m.done = true
		m.now = m.opts.Now()
		if m.quitting || m.opts.AutoClose {
			return m, tea.Quit
		}
		if _, bad, _ := m.counts(); bad == 0 && len(m.opts.Bad) == 0 && m.opts.CloseAfter > 0 {
			m.closeAt = m.now.Add(m.opts.CloseAfter)
		}
		for i := range m.rows {
			if m.rows[i].status == failed {
				m.sel = i
				break
			}
		}
		m.layout()
		m.vp.GotoTop()
	case *execMsg:
		msg.out = &m.rows[m.current].out
		msg.size.Rows, msg.size.Cols = uint16(max(m.height, 1)), uint16(max(m.width, 1))
		return m, tea.Exec(msg, func(err error) tea.Msg {
			msg.result <- err
			return nil
		})
	case tea.PasteMsg:
		if !m.done && !m.asking && m.typing() {
			m.opts.Input([]byte(msg.Content))
		}
	case tea.KeyPressMsg:
		return m, m.key(msg)
	}
	return m, nil
}

func (m *Model) key(msg tea.KeyPressMsg) tea.Cmd {
	if m.done {
		if key.Matches(msg, m.keys.Close) {
			return tea.Quit
		}
		m.closeAt = time.Time{}
		switch {
		case key.Matches(msg, m.keys.Review):
			m.review = !m.review
			m.layout()
			if !m.review {
				m.vp.GotoTop()
			}
			return nil
		case m.review && key.Matches(msg, m.keys.Up):
			m.move(-1)
			return nil
		case m.review && key.Matches(msg, m.keys.Down):
			m.move(1)
			return nil
		}
		var cmd tea.Cmd
		m.vp, cmd = m.vp.Update(msg)
		return cmd
	}
	if m.asking {
		m.answer(msg)
		return nil
	}
	switch {
	case key.Matches(msg, m.keys.Ask):
		if m.current >= 0 {
			m.asking, m.choice = true, 0
		}
	case key.Matches(msg, m.keys.Cancel):
		if m.current >= 0 && m.opts.CancelStep != nil {
			m.opts.CancelStep()
		}
	case key.Matches(msg, m.keys.Quit):
		m.quitting = true
		if m.opts.Abort != nil {
			m.opts.Abort()
		}
	case key.Matches(msg, m.keys.Up):
		m.move(-1)
	case key.Matches(msg, m.keys.Down):
		m.move(1)
	case key.Matches(msg, m.keys.Follow):
		m.follow = true
		if m.current >= 0 {
			m.sel = m.current
		}
		m.refresh()
	default:
		vk := m.vp.KeyMap
		if p := keyBytes(msg); p != nil && m.typing() && !key.Matches(msg, vk.PageDown, vk.PageUp, vk.HalfPageDown, vk.HalfPageUp, vk.Left, vk.Right) {
			m.opts.Input(p)
			return nil
		}
		var cmd tea.Cmd
		m.vp, cmd = m.vp.Update(msg)
		return cmd
	}
	return nil
}

func (m *Model) typing() bool {
	return m.current >= 0 && m.sel == m.current && m.opts.Input != nil
}

func keyBytes(msg tea.KeyPressMsg) []byte {
	switch msg.String() {
	case "enter":
		return []byte("\r")
	case "backspace":
		return []byte{0x7f}
	case "tab":
		return []byte("\t")
	}
	if msg.Text != "" && msg.Mod&(tea.ModCtrl|tea.ModAlt) == 0 {
		return []byte(msg.Text)
	}
	return nil
}

func (m *Model) answer(msg tea.KeyPressMsg) {
	switch msg.String() {
	case "up", "k":
		m.choice = 0
	case "down", "j":
		m.choice = 1
	case "esc":
		m.asking = false
	case "enter":
		m.asking = false
		if m.choice == 1 {
			m.quitting = true
			if m.opts.Abort != nil {
				m.opts.Abort()
			}
			return
		}
		if m.opts.CancelStep != nil {
			m.opts.CancelStep()
		}
	}
}

func (m *Model) move(d int) {
	n := m.sel + d
	if n < 0 || n >= len(m.rows) {
		return
	}
	m.sel, m.follow = n, false
	m.refresh()
}

func (m *Model) listWidth() int {
	w := 24
	for _, r := range m.rows {
		w = max(w, lipgloss.Width(r.label)+24)
	}
	return min(w, max(m.width/2, 24))
}

func (m *Model) paneHeight() int {
	head := 1
	if !m.done {
		head = bannerRows
	}
	return max(m.height-head-2, 6)
}

func (m *Model) FailureOutput() []string { return m.failureOutput }

func (m *Model) Close() {
	for i := range m.rows {
		m.rows[i].out.Close()
	}
}

func (m *Model) layout() {
	m.help.SetWidth(m.width - 1)
	m.vp.SoftWrap = m.done && !m.review
	if m.done && !m.review {
		height := m.paneHeight() - 1
		if m.opts.LogPath != "" {
			height--
		}
		if !m.closeAt.IsZero() {
			height--
		}
		m.vp.SetWidth(max(1, m.width))
		m.vp.SetHeight(height)
		m.vp.SetContent(m.report())
		return
	}
	body := m.paneHeight() - 3
	right := max(m.width-m.listWidth()-4, 10)
	m.vp.SetWidth(right)
	m.vp.SetHeight(body)
	if m.opts.Size != nil {
		m.opts.Size.Set(body, right)
	}
	m.refresh()
}

func (m *Model) refresh() {
	if len(m.rows) == 0 {
		return
	}
	r := &m.rows[m.sel]
	var content []string
	switch {
	case r.status == skipped:
		content = []string{faint.Render("Not installed. Nothing to run.")}
	default:
		content = r.out.Lines()
	}
	if len(content) == 0 && r.status == pending {
		content = []string{faint.Render("Waiting to run.")}
	}
	m.vp.SetContentLines(content)
	if m.follow || m.review || r.status == running {
		m.vp.GotoBottom()
	}
}

func (m *Model) counts() (ok, bad, skip int) {
	for _, r := range m.rows {
		switch r.status {
		case succeeded:
			ok++
		case failed:
			bad++
		case skipped:
			skip++
		}
	}
	return ok, bad, skip
}

func (m *Model) View() tea.View {
	v := tea.NewView(m.render())
	v.AltScreen = true
	v.WindowTitle = "aup"
	return v
}

func (m *Model) render() string {
	ok, bad, skip := m.counts()
	finished := ok + bad
	elapsed := m.now.Sub(m.start).Round(time.Second)
	title := titleStyle.Render(" aup ") + " " + faint.Render("agent harness updater")
	if !m.done {
		title = banner(m.frame)
	}
	stat := fmt.Sprintf("%d/%d  %s", finished, m.tasks, clock(elapsed))
	gap := max(m.width-lipgloss.Width(title)-lipgloss.Width(stat), 1)
	header := lipgloss.JoinHorizontal(lipgloss.Top, title, strings.Repeat(" ", gap), faint.Render(stat))
	var body string
	switch {
	case m.done && !m.review:
		body = m.summary(ok, bad+len(m.opts.Bad), skip)
	case m.asking:
		body = m.prompt()
	default:
		body = lipgloss.JoinHorizontal(lipgloss.Top, m.list(), m.output())
	}
	pct := 1.0
	if m.tasks > 0 {
		pct = float64(finished) / float64(m.tasks)
	}
	bar := m.meter(pct)
	keys := []key.Binding{m.keys.Up, m.keys.Down, m.keys.Follow, m.keys.Ask, m.keys.Cancel, m.keys.Quit}
	if m.typing() {
		keys = append(keys, m.keys.Type)
	}
	switch {
	case m.review:
		keys = []key.Binding{m.keys.Close, key.NewBinding(key.WithKeys("tab"), key.WithHelp("tab", "summary")), m.keys.Up, m.keys.Down}
	case m.done:
		keys = []key.Binding{m.keys.Close, m.keys.Review}
		if m.vp.TotalLineCount() > m.vp.Height() {
			keys = append(keys, key.NewBinding(key.WithKeys("pgup", "pgdown"), key.WithHelp("pgup/pgdn", "scroll")))
		}
	case m.asking:
		keys = nil
	}
	return lipgloss.JoinVertical(lipgloss.Left, header, body, bar, " "+m.help.ShortHelpView(keys))
}

func (m *Model) meter(pct float64) string {
	filled := int(math.Round(float64(m.width-8) * pct))
	cells := lipgloss.Blend1D(max(filled, 1), lipgloss.Color("#6E5A9A"), accent, done)
	var b strings.Builder
	b.WriteString(" ")
	for i := range m.width - 8 {
		ch := "░"
		if i < filled {
			ch = lipgloss.NewStyle().Foreground(cells[i]).Render("━")
		}
		b.WriteString(ch)
	}
	b.WriteString(faint.Render(fmt.Sprintf(" %3.0f%%", pct*100)))
	return b.String()
}

func (m *Model) prompt() string {
	label := m.rows[m.current].label
	options := []string{"Cancel " + label, "Stop the whole run"}
	lines := []string{" " + label + " is still running.", ""}
	for i, o := range options {
		mark := "  "
		if i == m.choice {
			mark = selected.Render("\u258c ")
		}
		lines = append(lines, mark+o)
	}
	lines = append(lines, "", faint.Render(" enter to choose, esc to go back"))
	box := pane.Render(strings.Join(lines, "\n"))
	return lipgloss.Place(m.width, m.paneHeight(), lipgloss.Center, lipgloss.Center, box)
}

func (m *Model) list() string {
	w := m.listWidth()
	height := m.paneHeight() - 2
	first := max(0, min(m.sel-height/2, len(m.rows)-height))
	var lines []string
	for i := first; i < min(first+height, len(m.rows)); i++ {
		r := m.rows[i]
		mark, note := m.mark(r)
		label := lipgloss.NewStyle().Foreground(hex(r.color)).Render(r.label)
		if r.status == skipped {
			label = faint.Render(r.label)
		}
		pointer := "  "
		if i == m.sel {
			pointer = selected.Render("\u258c ")
		}
		line := pointer + mark + " " + label
		if note != "" {
			line += strings.Repeat(" ", max(w-4-lipgloss.Width(line)-lipgloss.Width(note), 1)) + note
		}
		lines = append(lines, ansi.Truncate(line, w-4, "…"))
	}
	return pane.Width(w).Height(m.paneHeight()).Render(strings.Join(lines, "\n"))
}

func (m *Model) mark(r row) (string, string) {
	switch r.status {
	case running:
		return m.spin.View(), faint.Render(clock(m.now.Sub(r.began).Round(time.Second)))
	case succeeded:
		note := ""
		switch r.result.Outcome() {
		case runner.OutcomeWithSkips:
			return warn.Render("!"), warn.Render("with skips")
		case runner.OutcomeUpdated:
			note = r.result.Before + "\u2192" + r.result.After
		case runner.OutcomeCurrent:
			note = r.result.After
			return warn.Render("\u2013"), versionText.Render(" " + note + " ")
		case runner.OutcomeRan:
			if r.result.After != "" {
				note = "?\u2192" + r.result.After
			}
		}
		return okStyle.Render("\u2713"), faint.Render(note)
	case failed:
		if r.result.Cancelled {
			return badStyle.Render("\u2717"), badStyle.Render("cancelled")
		}
		return badStyle.Render("\u2717"), badStyle.Render(fmt.Sprintf("exit %d", r.result.Code))
	case skipped:
		return faint.Render("\u2013"), faint.Render("not installed")
	}
	if len(r.dups) > 0 {
		return warn.Render("\u26a0"), warn.Render("2+ installs")
	}
	return faint.Render("\u00b7"), ""
}

func (m *Model) output() string {
	r := m.rows[m.sel]
	title := lipgloss.NewStyle().Bold(true).Foreground(hex(r.color)).Render(ansi.Truncate(" "+r.label+" ", m.vp.Width(), "…"))
	return pane.Width(m.vp.Width() + 4).Height(m.paneHeight()).Render(title + "\n" + m.vp.View())
}

func (m *Model) report() string {
	t := table.New().Border(lipgloss.RoundedBorder()).BorderStyle(borderStyle).Headers("Step", "Result", "Version").
		StyleFunc(func(row, _ int) lipgloss.Style {
			if row == table.HeaderRow {
				return lipgloss.NewStyle().Bold(true).Padding(0, 1)
			}
			return lipgloss.NewStyle().Padding(0, 1)
		})
	var details []string
	for _, row := range m.opts.Bad {
		line := row.Error()
		if row.Label != "" {
			line = row.Label + ": " + line
		}
		details = append(details, badStyle.Render(line))
	}
	for _, r := range m.rows {
		res, ver := "", ""
		switch r.status {
		case succeeded:
			switch r.result.Outcome() {
			case runner.OutcomeWithSkips:
				res = warn.Render("with skips")
				details = append(details, warn.Render(r.result.Change(r.label)))
			case runner.OutcomeUpdated:
				res = okStyle.Render("updated")
				ver = chip(r.result.Before) + " \u2192 " + chip(r.result.After)
			case runner.OutcomeCurrent:
				res = warn.Render("current")
				ver = chip(r.result.After)
			default:
				res = okStyle.Render("ran")
				if r.result.After != "" {
					ver = "unknown \u2192 " + chip(r.result.After)
				}
			}
		case failed:
			res = badStyle.Render(fmt.Sprintf("failed (exit %d)", r.result.Code))
			if r.result.Cancelled {
				res = badStyle.Render("cancelled")
			} else if r.result.Err != nil {
				details = append(details, badStyle.Render(r.label+": "+r.result.Err.Error()))
			}
		case skipped:
			res = faint.Render("not installed")
		default:
			res = faint.Render("not run")
		}
		t.Row(lipgloss.NewStyle().Foreground(hex(r.color)).Render(r.label), res, ver)
	}
	details = append(details, m.failureOutput...)
	return strings.Join(append(details, t.String()), "\n")
}

func (m *Model) summary(ok, bad, skip int) string {
	format := "%d updated, %d failed, %d skipped."
	if m.withSkips {
		format = "Steps: %d completed, %d failed, %d skipped."
	}
	line := fmt.Sprintf(format, ok, bad, skip)
	if bad > 0 {
		line = badStyle.Render(line)
	}
	parts := []string{m.vp.View(), " " + line}
	if m.opts.LogPath != "" {
		parts = append(parts, faint.Render(" log: "+m.opts.LogPath))
	}
	if !m.closeAt.IsZero() {
		left := int(math.Ceil(m.closeAt.Sub(m.now).Seconds()))
		parts = append(parts, faint.Render(fmt.Sprintf(" closing in %ds, any key to stay", max(left, 0))))
	}
	return lipgloss.NewStyle().Height(m.paneHeight()).Render(lipgloss.JoinVertical(lipgloss.Left, parts...))
}

func chip(v string) string {
	if v == "" {
		return ""
	}
	return versionText.Render(" v" + v + " ")
}

func clock(d time.Duration) string {
	return fmt.Sprintf("%02d:%02d", int(d.Minutes()), int(d.Seconds())%60)
}
