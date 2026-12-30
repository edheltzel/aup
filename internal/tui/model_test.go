package tui

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/exp/golden"
	"github.com/charmbracelet/x/exp/teatest/v2"

	"github.com/edheltzel/aup/internal/config"
	"github.com/edheltzel/aup/internal/plain"
	"github.com/edheltzel/aup/internal/runner"
)

func fixedPlan() runner.Plan {
	task := func(label, color string, dups ...string) runner.Task {
		return runner.Task{Step: config.Step{Label: label, Color: color, Binary: strings.ToLower(label), Version: "-"}, Path: "/bin/" + strings.ToLower(label), Dups: dups}
	}
	return runner.Plan{
		Tasks: []runner.Task{
			task("Opencode", "61747f"),
			task("Claude Code", "D97757"),
			task("Codex", "10A37F", "/a/codex", "/b/codex"),
			task("Amp", "F34E3F"),
		},
		Missing: []config.Step{{Label: "Grok", Color: "FFFFFF"}},
	}
}

func step(m *Model, msgs ...tea.Msg) {
	for _, msg := range msgs {
		m.Update(msg)
	}
}

func screenText(m *Model) []byte {
	lines := strings.Split(ansi.Strip(m.render()), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " ")
	}
	return []byte(strings.Join(lines, "\n") + "\n")
}

func TestViewGolden(t *testing.T) {
	t0 := time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC)
	m := New(fixedPlan(), Options{Now: func() time.Time { return t0.Add(42 * time.Second) }, LogPath: "~/.local/state/aup/last.log"})
	m.start = t0
	step(m, tea.WindowSizeMsg{Width: 100, Height: 20},
		StartedMsg{I: 0},
		OutputMsg{I: 0, Data: []byte("Checking for updates...\r\nUpdated to 1.5.0\r\n")},
		DoneMsg{I: 0, Result: runner.Result{Before: "1.4.0", After: "1.5.0"}},
		StartedMsg{I: 1},
		OutputMsg{I: 1, Data: []byte("Downloading 2.3.1\r\x1b[K\x1b[32m 80%\x1b[0m")},
	)
	t.Run("running", func(t *testing.T) { golden.RequireEqual(t, screenText(m)) })
	step(m,
		DoneMsg{I: 1, Result: runner.Result{Code: 3}},
		StartedMsg{I: 2},
		DoneMsg{I: 2, Result: runner.Result{After: "0.9.0"}},
		StartedMsg{I: 3},
		DoneMsg{I: 3, Result: runner.Result{Code: 130, Cancelled: true}},
		FinishedMsg{},
	)
	t.Run("summary", func(t *testing.T) { golden.RequireEqual(t, screenText(m)) })
}

func TestSelectingAStepShowsItsOutput(t *testing.T) {
	m := New(fixedPlan(), Options{})
	step(m, tea.WindowSizeMsg{Width: 100, Height: 20},
		StartedMsg{I: 0}, OutputMsg{I: 0, Data: []byte("first-output\n")}, DoneMsg{I: 0},
		StartedMsg{I: 1}, OutputMsg{I: 1, Data: []byte("second-output\n")},
	)
	if v := ansi.Strip(m.render()); !strings.Contains(v, "second-output") {
		t.Fatalf("follow mode did not show the running step:\n%s", v)
	}
	m.Update(tea.KeyPressMsg{Code: 'k', Text: "k"})
	if v := ansi.Strip(m.render()); !strings.Contains(v, "first-output") || m.follow {
		t.Fatalf("k did not select the previous step:\n%s", v)
	}
	m.Update(tea.KeyPressMsg{Code: 'f', Text: "f"})
	if m.sel != 1 || !m.follow {
		t.Fatalf("f did not return to the running step: sel=%d", m.sel)
	}
	m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	if v := ansi.Strip(m.render()); !strings.Contains(v, "Not installed. Nothing to run.") {
		t.Fatalf("skipped step view:\n%s", v)
	}
}

func TestKeysCancelStepAndQuit(t *testing.T) {
	var cancelled, aborted int
	m := New(fixedPlan(), Options{CancelStep: func() { cancelled++ }, Abort: func() { aborted++ }})
	tm := teatest.NewTestModel(t, m, teatest.WithInitialTermSize(100, 24))
	tm.Send(StartedMsg{I: 0})
	teatest.WaitFor(t, tm.Output(), func(b []byte) bool { return bytes.Contains(b, []byte("Opencode")) })
	tm.Send(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	tm.Send(tea.KeyPressMsg{Code: 'q', Text: "q"})
	tm.Send(DoneMsg{I: 0, Result: runner.Result{Code: 130, Cancelled: true}})
	tm.Send(FinishedMsg{})
	final := tm.FinalModel(t, teatest.WithFinalTimeout(3*time.Second)).(*Model)
	if cancelled != 1 || aborted != 1 || !final.done || final.rows[0].status != failed {
		t.Fatalf("cancelled=%d aborted=%d done=%v status=%v", cancelled, aborted, final.done, final.rows[0].status)
	}
}

func TestEscapeAsksThenCancelsTheStep(t *testing.T) {
	var cancelled, aborted int
	m := New(fixedPlan(), Options{CancelStep: func() { cancelled++ }, Abort: func() { aborted++ }})
	step(m, tea.WindowSizeMsg{Width: 100, Height: 20}, StartedMsg{I: 1})
	if cmd := m.key(tea.KeyPressMsg{Code: tea.KeyEscape}); cmd != nil || cancelled != 0 || !m.asking {
		t.Fatalf("escape did not open the prompt: cancelled=%d asking=%v", cancelled, m.asking)
	}
	if v := ansi.Strip(m.render()); !strings.Contains(v, "Cancel Claude Code") || !strings.Contains(v, "Stop the whole run") {
		t.Fatalf("prompt text:\n%s", v)
	}
	if cmd := m.key(tea.KeyPressMsg{Code: tea.KeyEscape}); cmd != nil || m.asking {
		t.Fatal("escape again did not dismiss the prompt")
	}
	m.key(tea.KeyPressMsg{Code: tea.KeyEscape})
	if cmd := m.key(tea.KeyPressMsg{Code: tea.KeyEnter}); cmd != nil || cancelled != 1 || aborted != 0 || m.asking {
		t.Fatalf("enter did not cancel the step: cancelled=%d aborted=%d asking=%v", cancelled, aborted, m.asking)
	}
}

func TestEscapeAsksThenStopsTheRun(t *testing.T) {
	var cancelled, aborted int
	m := New(fixedPlan(), Options{CancelStep: func() { cancelled++ }, Abort: func() { aborted++ }})
	step(m, tea.WindowSizeMsg{Width: 100, Height: 20}, StartedMsg{I: 0})
	m.key(tea.KeyPressMsg{Code: tea.KeyEscape})
	m.key(tea.KeyPressMsg{Code: tea.KeyDown})
	if cmd := m.key(tea.KeyPressMsg{Code: tea.KeyEnter}); cmd != nil || aborted != 1 || cancelled != 0 || !m.quitting {
		t.Fatalf("down+enter did not stop the run: aborted=%d cancelled=%d quitting=%v", aborted, cancelled, m.quitting)
	}
}

func TestPromptClosesWhenItsStepEnds(t *testing.T) {
	var cancelled int
	m := New(fixedPlan(), Options{CancelStep: func() { cancelled++ }})
	step(m, tea.WindowSizeMsg{Width: 100, Height: 20}, StartedMsg{I: 1})
	m.key(tea.KeyPressMsg{Code: tea.KeyEscape})
	step(m, DoneMsg{I: 1})
	if v := ansi.Strip(m.render()); m.asking || strings.Contains(v, "still running") {
		t.Fatalf("prompt stayed open after its step ended:\n%s", v)
	}
	step(m, StartedMsg{I: 2})
	m.key(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cancelled != 0 {
		t.Fatal("enter cancelled a step the prompt was not opened for")
	}
}

func TestSummaryClosesOnEnter(t *testing.T) {
	m := New(fixedPlan(), Options{})
	tm := teatest.NewTestModel(t, m, teatest.WithInitialTermSize(100, 24))
	for i := range 4 {
		tm.Send(StartedMsg{I: i})
		tm.Send(DoneMsg{I: i})
	}
	tm.Send(FinishedMsg{})
	teatest.WaitFor(t, tm.Output(), func(b []byte) bool { return bytes.Contains(b, []byte("4 updated, 0 failed, 1 skipped.")) })
	tm.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	tm.WaitFinished(t, teatest.WithFinalTimeout(3*time.Second))
}

func TestCleanRunClosesAfterDelay(t *testing.T) {
	m := New(fixedPlan(), Options{CloseAfter: 2 * time.Second})
	tm := teatest.NewTestModel(t, m, teatest.WithInitialTermSize(100, 24))
	for i := range 4 {
		tm.Send(StartedMsg{I: i})
		tm.Send(DoneMsg{I: i})
	}
	tm.Send(FinishedMsg{})
	teatest.WaitFor(t, tm.Output(), func(b []byte) bool { return bytes.Contains(b, []byte("any key to stay")) })
	tm.WaitFinished(t, teatest.WithFinalTimeout(5*time.Second))
}

func TestFailedRunWaitsAndKeyStopsCountdown(t *testing.T) {
	m := New(fixedPlan(), Options{CloseAfter: time.Second})
	step(m, DoneMsg{I: 0, Result: runner.Result{Code: 1}}, FinishedMsg{})
	if !m.closeAt.IsZero() {
		t.Fatal("failed run started a countdown")
	}
	m = New(fixedPlan(), Options{CloseAfter: time.Second})
	step(m, DoneMsg{I: 0}, FinishedMsg{})
	if m.closeAt.IsZero() {
		t.Fatal("clean run did not start a countdown")
	}
	if cmd := m.key(tea.KeyPressMsg{Code: 'j', Text: "j"}); cmd != nil || !m.closeAt.IsZero() {
		t.Fatal("key did not stop the countdown")
	}
}

func TestAutoCloseQuitsEvenAfterFailure(t *testing.T) {
	m := New(fixedPlan(), Options{AutoClose: true})
	tm := teatest.NewTestModel(t, m, teatest.WithInitialTermSize(100, 24))
	tm.Send(StartedMsg{I: 0})
	tm.Send(DoneMsg{I: 0, Result: runner.Result{Code: 1}})
	tm.Send(FinishedMsg{})
	tm.WaitFinished(t, teatest.WithFinalTimeout(3*time.Second))
}

type recorder struct {
	mu   sync.Mutex
	msgs []tea.Msg
}

func (r *recorder) Send(msg tea.Msg) {
	r.mu.Lock()
	r.msgs = append(r.msgs, msg)
	r.mu.Unlock()
}

func (r *recorder) output(i int) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var b strings.Builder
	for _, m := range r.msgs {
		if o, ok := m.(OutputMsg); ok && o.I == i {
			b.Write(o.Data)
		}
	}
	return b.String()
}

func script(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "step")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func bridge(rec *recorder, log *bytes.Buffer) *Bridge {
	out := &plain.Stripper{W: log}
	return &Bridge{Program: rec, Log: &plain.Printer{Out: out, ErrOut: out, ChildOut: out, ChildErr: out}, Size: &Size{}}
}

func TestBridgeRunsStepOnPTYAndLogsPlainText(t *testing.T) {
	path := script(t, "test -t 1 && test -t 2 && printf '\\033[31mred-out\\033[0m\\n'")
	plan := runner.Plan{Tasks: []runner.Task{{Step: config.Step{Label: "Tty", Color: "B392D7", Version: "-"}, Path: path}}}
	rec, log := &recorder{}, &bytes.Buffer{}
	s := (&runner.Runner{}).Run(context.Background(), plan, bridge(rec, log))
	if s.Failed != 0 || !strings.Contains(rec.output(0), "\x1b[31mred-out") {
		t.Fatalf("summary=%+v output=%q", s, rec.output(0))
	}
	if l := log.String(); !strings.Contains(l, "red-out") || strings.Contains(l, "\x1b") || !strings.Contains(l, "Tty Update in Progress") {
		t.Fatalf("log=%q", l)
	}
}

func TestBridgeAnswersAStepPrompt(t *testing.T) {
	path := script(t, "printf 'Name? '; read a; echo got-$a")
	plan := runner.Plan{Tasks: []runner.Task{{Step: config.Step{Label: "Ask", Version: "-"}, Path: path}}}
	rec, log := &recorder{}, &bytes.Buffer{}
	b := bridge(rec, log)
	m := New(plan, Options{Input: b.Input})
	step(m, StartedMsg{I: 0})
	go func() {
		for !strings.Contains(rec.output(0), "Name?") {
			time.Sleep(10 * time.Millisecond)
		}
		m.key(tea.KeyPressMsg{Code: 'y', Text: "y"})
		m.key(tea.KeyPressMsg{Code: tea.KeyEnter})
	}()
	done := make(chan runner.Summary, 1)
	go func() { done <- (&runner.Runner{}).Run(context.Background(), plan, b) }()
	select {
	case s := <-done:
		if s.Failed != 0 || !strings.Contains(rec.output(0), "got-y") {
			t.Fatalf("summary=%+v output=%q", s, rec.output(0))
		}
	case <-time.After(10 * time.Second):
		b.CancelStep()
		t.Fatalf("step stayed blocked on its prompt: %q", rec.output(0))
	}
}

func TestBridgeAnswersYesToEveryPrompt(t *testing.T) {
	path := script(t, "printf 'Run it? [y/N] '; read a; printf 'Sync recall? [Y/n/q] '; read b; echo got-$a-$b")
	plan := runner.Plan{Tasks: []runner.Task{{Step: config.Step{Label: "Ask", Version: "-"}, Path: path}}}
	rec := &recorder{}
	b := bridge(rec, &bytes.Buffer{})
	done := make(chan runner.Summary, 1)
	go func() { done <- (&runner.Runner{}).Run(context.Background(), plan, b) }()
	select {
	case s := <-done:
		if s.Failed != 0 || !strings.Contains(rec.output(0), "got-y-y") {
			t.Fatalf("summary=%+v output=%q", s, rec.output(0))
		}
	case <-time.After(10 * time.Second):
		b.CancelStep()
		t.Fatalf("step stayed blocked on its prompt: %q", rec.output(0))
	}
}

func TestYeserAnswersAQuestionOnceUntilTheNextLine(t *testing.T) {
	var y yeser
	if got := string(y.reply([]byte("Run it? [y/N] "))); got != "y\r" {
		t.Fatalf("first=%q", got)
	}
	if y.reply([]byte("\rRun it? [y/N] ")) != nil {
		t.Fatal("reprinted prompt was answered again")
	}
	var note yeser
	if note.reply([]byte("Keys: [y/n]")) != nil {
		t.Fatal("a non-question ending in [y/n] was answered")
	}
	if note.reply([]byte("\x1b[?25lKeys: [y/n]")) != nil {
		t.Fatal("a cursor-hide sequence was read as a question")
	}
	if note.reply([]byte("Checking?\rKeys: [y/n]")) != nil {
		t.Fatal("an overwritten question was still answered")
	}
	if got := string(y.reply([]byte("\nSync recall? [Y/n/q] "))); got != "y\r" {
		t.Fatalf("second=%q", got)
	}
}

func TestKeysGoToTheStepOnlyWhenItIsShown(t *testing.T) {
	var got []string
	m := New(fixedPlan(), Options{Input: func(p []byte) { got = append(got, string(p)) }})
	step(m, tea.WindowSizeMsg{Width: 100, Height: 20}, StartedMsg{I: 0}, DoneMsg{I: 0}, StartedMsg{I: 1})
	m.key(tea.KeyPressMsg{Code: 'y', Text: "y"})
	m.key(tea.KeyPressMsg{Code: 'q', Text: "q"})
	m.key(tea.KeyPressMsg{Code: 'k', Text: "k"})
	m.key(tea.KeyPressMsg{Code: 'n', Text: "n"})
	m.Update(tea.PasteMsg{Content: "pasted"})
	if strings.Join(got, "|") != "y" || !m.quitting {
		t.Fatalf("got=%q quitting=%v", got, m.quitting)
	}
}

func TestScrollKeysAndPasteOnTheRunningStep(t *testing.T) {
	var got []string
	m := New(fixedPlan(), Options{Input: func(p []byte) { got = append(got, string(p)) }})
	step(m, tea.WindowSizeMsg{Width: 100, Height: 20}, StartedMsg{I: 0})
	m.key(tea.KeyPressMsg{Code: 'd', Text: "d"})
	m.key(tea.KeyPressMsg{Code: ' ', Text: " "})
	m.key(tea.KeyPressMsg{Code: 'd', Mod: tea.ModCtrl})
	m.Update(tea.PasteMsg{Content: "yes"})
	m.key(tea.KeyPressMsg{Code: tea.KeyEnter})
	if strings.Join(got, "|") != "yes|\r" {
		t.Fatalf("got=%q", got)
	}
}

func TestBigPasteDoesNotBlockWhenTheStepIgnoresInput(t *testing.T) {
	path := script(t, "stty raw -echo && echo started && exec sleep 30")
	plan := runner.Plan{Tasks: []runner.Task{{Step: config.Step{Label: "Deaf", Version: "-"}, Path: path}}}
	rec, log := &recorder{}, &bytes.Buffer{}
	b := bridge(rec, log)
	done := make(chan struct{})
	go func() {
		(&runner.Runner{}).Run(context.Background(), plan, b)
		close(done)
	}()
	for deadline := time.Now().Add(5 * time.Second); !strings.Contains(rec.output(0), "started"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			b.CancelStep()
			t.Fatalf("step never reached raw mode: %q", rec.output(0))
		}
	}
	sent := make(chan struct{})
	go func() {
		chunk := bytes.Repeat([]byte("x"), 64*1024)
		for range 64 {
			b.Input(chunk)
		}
		close(sent)
	}()
	select {
	case <-sent:
	case <-time.After(5 * time.Second):
		t.Fatal("Input blocked on a step that does not read")
	}
	b.CancelStep()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("step did not stop after cancel")
	}
}

func TestBridgeCancelStopsOnlyTheCurrentStep(t *testing.T) {
	slow := script(t, "echo started; exec sleep 30")
	fast := script(t, "echo second-ran")
	plan := runner.Plan{Tasks: []runner.Task{
		{Step: config.Step{Label: "Slow", Version: "-"}, Path: slow},
		{Step: config.Step{Label: "Fast", Version: "-"}, Path: fast},
	}}
	rec, log := &recorder{}, &bytes.Buffer{}
	b := bridge(rec, log)
	go func() {
		for !strings.Contains(rec.output(0), "started") {
			time.Sleep(10 * time.Millisecond)
		}
		b.CancelStep()
	}()
	start := time.Now()
	s := (&runner.Runner{}).Run(context.Background(), plan, b)
	if time.Since(start) > 10*time.Second || !s.Results[0].Cancelled || !s.Results[1].OK() || !strings.Contains(rec.output(1), "second-ran") {
		t.Fatalf("results=%+v", s.Results)
	}
}

func TestBridgeDoesNotWaitForInheritedTerminal(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		timeout    time.Duration
		code       int
	}{
		{"success", "exit 0", 0, 0},
		{"failure", "exit 7", 0, 7},
		{"timeout", "wait", 150 * time.Millisecond, 124},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := script(t, "trap '' HUP; sleep 3 & echo $!; echo final-output; "+tc.body)
			plan := runner.Plan{Tasks: []runner.Task{
				{Step: config.Step{Label: "Wrapper", Version: "-", Timeout: tc.timeout}, Path: path},
				{Step: config.Step{Label: "Next", Version: "-"}, Path: script(t, "echo next-ran")},
			}}
			rec := &recorder{}
			start := time.Now()
			s := (&runner.Runner{}).Run(t.Context(), plan, bridge(rec, &bytes.Buffer{}))
			if time.Since(start) > 2*time.Second || s.Results[0].Code != tc.code || !strings.Contains(rec.output(0), "final-output") || !strings.Contains(rec.output(1), "next-ran") {
				t.Fatalf("elapsed=%s results=%+v output=%q next=%q", time.Since(start), s.Results, rec.output(0), rec.output(1))
			}
			if tc.code == 124 {
				pid, err := strconv.Atoi(strings.Fields(rec.output(0))[0])
				if err != nil || pid <= 0 {
					t.Fatalf("missing child PID: %q", rec.output(0))
				}
				for deadline := time.Now().Add(time.Second); !childExited(pid); time.Sleep(10 * time.Millisecond) {
					if time.Now().After(deadline) {
						t.Fatalf("child %d is still running after the wrapper timed out", pid)
					}
				}
			}
		})
	}
}

func childExited(pid int) bool {
	if syscall.Kill(pid, 0) == syscall.ESRCH {
		return true
	}
	if runtime.GOOS == "linux" {
		status, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
		return err == nil && bytes.Contains(status, []byte("\nState:\tZ"))
	}
	return false
}

func TestCancelDuringVersionCheck(t *testing.T) {
	dir := t.TempDir()
	check := script(t, `touch "`+dir+`/checking"; exec sleep 2`)
	plan := runner.Plan{Tasks: []runner.Task{
		{Step: config.Step{Label: "Check", Version: check}, Path: script(t, "echo should-not-run; exit 3")},
		{Step: config.Step{Label: "Next", Version: "-"}, Path: script(t, "echo next-ran")},
	}}
	rec := &recorder{}
	b := bridge(rec, &bytes.Buffer{})
	done := make(chan runner.Summary, 1)
	go func() { done <- (&runner.Runner{}).Run(t.Context(), plan, b) }()
	for deadline := time.Now().Add(time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(dir, "checking")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("version check never started")
		}
	}
	b.CancelStep()
	s := <-done
	if !s.Results[0].Cancelled || rec.output(0) != "" || !strings.Contains(rec.output(1), "next-ran") {
		t.Fatalf("results=%+v output=%q next=%q", s.Results, rec.output(0), rec.output(1))
	}
}

func TestInteractiveQuitWithoutCallback(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	rec := &recorder{}
	b := bridge(rec, &bytes.Buffer{})
	done := make(chan error, 1)
	go func() { done <- b.interactive(ctx, exec.CommandContext(ctx, "true")) }()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		rec.mu.Lock()
		rec.msgs[0].(*execMsg).result <- context.Canceled
		rec.mu.Unlock()
		t.Fatal("quit waited for a callback from a closed TUI")
	}
}

func TestSummaryExplainsFailuresAfterOtherStepsRun(t *testing.T) {
	m := New(fixedPlan(), Options{})
	defer m.Close()
	step(m, tea.WindowSizeMsg{Width: 100, Height: 24},
		StartedMsg{I: 0}, OutputMsg{I: 0, Data: []byte("starting\r\n\x1b[31mregistry denied\x1b[0m\r\n\r\n")},
		DoneMsg{I: 0, Result: runner.Result{Code: 3}},
		StartedMsg{I: 1}, DoneMsg{I: 1, Result: runner.Result{Code: 124, Err: errors.New("timed out after 10s")}},
		StartedMsg{I: 2}, DoneMsg{I: 2, Result: runner.Result{Code: 127, Err: errors.New("permission denied")}},
		StartedMsg{I: 3}, DoneMsg{I: 3}, FinishedMsg{})
	view := string(screenText(m))
	for _, want := range []string{"registry denied", "timed out after 10s", "permission denied", "1 updated, 3 failed, 1 skipped."} {
		if !strings.Contains(view, want) {
			t.Errorf("missing %q:\n%s", want, view)
		}
	}
}

func TestReviewEarlierErrorFromSummary(t *testing.T) {
	m := New(fixedPlan(), Options{})
	defer m.Close()
	tab := tea.KeyPressMsg{Code: tea.KeyTab}
	step(m, StartedMsg{I: 0}, OutputMsg{I: 0, Data: []byte("package locked\r\ncleaning up\r\n")},
		DoneMsg{I: 0, Result: runner.Result{Code: 1}},
		StartedMsg{I: 1}, OutputMsg{I: 1, Data: []byte("second completed\r\n")}, DoneMsg{I: 1},
		FinishedMsg{}, tab)
	if view := string(screenText(m)); !strings.Contains(view, "package locked") {
		t.Fatalf("cannot inspect the failed update after a later success:\n%s", view)
	}
	step(m, tea.KeyPressMsg{Code: 'j', Text: "j"})
	if view := string(screenText(m)); !strings.Contains(view, "second completed") {
		t.Fatalf("cannot select the next step:\n%s", view)
	}
	step(m, tab)
	if view := string(screenText(m)); !strings.Contains(view, "1 updated, 1 failed") {
		t.Fatalf("cannot return to the summary:\n%s", view)
	}
}

func TestLongPlanKeepsActiveStepAndSummaryReachable(t *testing.T) {
	p := fixedPlan()
	for range 4 {
		p.Tasks = append(p.Tasks, p.Tasks...)
	}
	p.Tasks[len(p.Tasks)-1].Label = "Last tool"
	m := New(p, Options{})
	step(m, tea.WindowSizeMsg{Width: 80, Height: 18}, StartedMsg{I: len(p.Tasks) - 1})
	if view := string(screenText(m)); strings.Count(view, "\n") > 18 || !strings.Contains(view, "Last tool") {
		t.Errorf("active step lost in %d lines", strings.Count(view, "\n"))
	}
	step(m, DoneMsg{I: len(p.Tasks) - 1, Result: runner.Result{Code: 9}}, FinishedMsg{})
	for range 10 {
		m.key(tea.KeyPressMsg{Code: tea.KeyPgDown})
	}
	if view := string(screenText(m)); strings.Count(view, "\n") > 18 || !strings.Contains(view, "Last tool") || !strings.Contains(view, "1 failed") || !strings.Contains(view, "close") {
		t.Fatalf("summary not reachable in %d lines", strings.Count(view, "\n"))
	}
}
