package plain

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strconv"
	"strings"

	"github.com/edheltzel/aup/internal/config"
	"github.com/edheltzel/aup/internal/runner"
)

const (
	markUpdated = "32"
	markCurrent = "33"
	markFailed  = "31"
	markSkipped = "90"
	markVersion = "1"
)

var ansiRe = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\x07\x1b\r\n]*(?:\x07|\x1b\\)|\x1b[()*+][0-9A-Za-z]|\x1b[^\[\]()*+\r\n]`)

const maxHeld = 1024

type Stripper struct {
	W    io.Writer
	held []byte
}

func (s *Stripper) Write(p []byte) (int, error) {
	out := ansiRe.ReplaceAll(append(s.held, p...), nil)
	s.held = nil
	if i := bytes.IndexByte(out, 0x1b); i >= 0 {
		if len(out)-i <= maxHeld && !bytes.ContainsAny(out[i:], "\r\n") {
			s.held = append([]byte(nil), out[i:]...)
			out = out[:i]
		} else {
			out = bytes.ReplaceAll(out, []byte{0x1b}, nil)
		}
	}
	if _, err := s.W.Write(out); err != nil {
		return 0, err
	}
	return len(p), nil
}

var rule = strings.Repeat("-", 45)

type Printer struct {
	Out, ErrOut        io.Writer
	ChildOut, ChildErr io.Writer
	Stdin              io.Reader
	Log                io.Writer
	Direct, Color      bool
}

func (p *Printer) Paint(code, s string) string {
	if !p.Color || code == "" {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}

func RGB(hex string) string {
	hex = strings.TrimPrefix(strings.TrimSpace(hex), "#")
	n, err := strconv.ParseUint(hex, 16, 32)
	if err != nil || len(hex) != 6 {
		return ""
	}
	return fmt.Sprintf("38;2;%d;%d;%d", n>>16, n>>8&0xff, n&0xff)
}

func (p *Printer) Bad(bad []config.RowError) {
	for _, e := range bad {
		fmt.Fprint(p.ErrOut, p.Paint("31", "aup: "+e.Error()+"\n"))
	}
}

func (p *Printer) Begin(plan runner.Plan, bad []config.RowError) {
	p.Bad(bad)
	if have := plan.Installed(); len(have) > 0 {
		fmt.Fprintf(p.Out, "Installed: %s\n", strings.Join(have, ", "))
	}
	if missing := plan.Skipped(); len(missing) > 0 {
		fmt.Fprint(p.Out, p.Paint("90", "Not installed (skipped): "+strings.Join(missing, ", ")+"\n"))
	}
}

func (p *Printer) Started(_ int, t runner.Task, _ context.CancelFunc) {
	fmt.Fprintln(p.Out)
	if len(t.Dups) > 0 {
		fmt.Fprint(p.Out, p.Paint("33", fmt.Sprintf("warning: %s is installed more than once: %s\n", t.Binary, strings.Join(t.Dups, ", "))))
	}
}

func (p *Printer) Command(_ int, t runner.Task, cmd *exec.Cmd) runner.Exec {
	fmt.Fprint(p.Out, p.Paint("1;"+RGB(t.Color), rule+"\n"+t.Label+" Update in Progress\n"+rule+"\n"))
	fmt.Fprintln(p.Out)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = p.Stdin, p.ChildOut, p.ChildErr
	return runner.Direct
}

func (p *Printer) Done(_ int, t runner.Task, r runner.Result) {
	if r.Dry {
		fmt.Fprintf(p.Out, "%s would run: %s %s\n", t.Label, t.Path, strings.Join(t.Args, " "))
		return
	}
	if r.Err != nil {
		fmt.Fprintln(p.ErrOut, "aup:", r.Err)
	}
	if p.Direct && p.Log != nil {
		fmt.Fprintf(p.Log, "%s exit %d\n", t.Label, r.Code)
	}
	fmt.Fprintln(p.Out)
	fmt.Fprint(p.Out, p.Paint(RGB(t.Color), t.Label)+p.detail(r)+"\n")
}

func (p *Printer) reportLine(t runner.Task, r runner.Result) string {
	mark, code := "·", markSkipped
	switch {
	case r.Skipped:
		mark, code = "·", markSkipped
	case r.Outcome() == runner.OutcomeWithSkips:
		mark, code = "!", markCurrent
	case r.Outcome() == runner.OutcomeUpdated || r.Outcome() == runner.OutcomeRan:
		mark, code = "✓", markUpdated
	case r.Outcome() == runner.OutcomeCurrent:
		mark, code = "–", markCurrent
	case r.Outcome() == runner.OutcomeFailed:
		mark, code = "✗", markFailed
	}
	line := p.Paint(code, mark) + " " + p.Paint(RGB(t.Color), t.Label) + p.detail(r)
	if r.Err != nil {
		line += " " + r.Err.Error()
	} else if r.Cancelled {
		line += " Cancelled."
	}
	return line + "\n"
}

func (p *Printer) detail(r runner.Result) string {
	var body string
	switch r.Outcome() {
	case runner.OutcomeFailed:
		body = fmt.Sprintf(" update failed (exit %d).", r.Code)
	case runner.OutcomeWithSkips:
		body = ": " + r.SkipReport + "."
	case runner.OutcomeUpdated:
		body = fmt.Sprintf(" updated from %s to %s.", p.version(r.Before), p.version(r.After))
	case runner.OutcomeCurrent:
		body = fmt.Sprintf(" already at %s.", p.version(r.After))
	default:
		body = " ran (no version to compare)."
		if r.Skipped {
			body = " skipped (not installed)."
		} else if r.After != "" {
			body = fmt.Sprintf(" ran (starting version unknown, now at %s).", p.version(r.After))
		}
	}
	return p.Paint(markVersion, body)
}

func (p *Printer) version(v string) string {
	return p.Paint("97", "v"+v)
}

func (p *Printer) Finish(plan runner.Plan, s runner.Summary, failed int, dry bool) {
	var report []string
	format := "%d updated, %d failed, %d skipped.\n"
	if dry {
		format = "%d would run, %d failed, %d skipped.\n"
	} else {
		for i, t := range plan.Tasks {
			report = append(report, p.reportLine(t, s.Results[i]))
			if s.Results[i].SkipReport != "" {
				format = "Steps: %d completed, %d failed, %d skipped.\n"
			}
		}
	}
	missing := plan.Skipped()
	if len(report) > 0 || len(missing) > 0 {
		fmt.Fprint(p.Out, "\n"+rule+"\nUpdate report\n"+rule+"\n")
		for _, line := range report {
			fmt.Fprint(p.Out, line)
		}
		for _, label := range missing {
			fmt.Fprint(p.Out, p.reportLine(runner.Task{Step: config.Step{Label: label}}, runner.Result{Skipped: true}))
		}
	}
	summary := fmt.Sprintf(format, s.Done, failed, s.Skipped)
	fmt.Fprintln(p.Out)
	if failed > 0 {
		fmt.Fprint(p.Out, p.Paint("31", summary))
		return
	}
	fmt.Fprint(p.Out, summary)
}
