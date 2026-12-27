package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/charmbracelet/x/term"
	"github.com/creack/pty"
	"github.com/edheltzel/aup/internal/config"
	"golang.org/x/sys/unix"
)

var versionRe = regexp.MustCompile(`\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.+-]+)?|devel\+[0-9a-f]+(?:-[A-Za-z0-9]+)*`)

func KnownDirs(home string) []string {
	return []string{
		"/opt/homebrew/bin",
		"/opt/homebrew/sbin",
		filepath.Join(home, ".local/bin"),
		filepath.Join(home, ".bun/bin"),
		filepath.Join(home, ".empryo/bin"),
		filepath.Join(home, "Library/pnpm"),
		"/usr/local/bin",
	}
}

func ExtendPath(extra []string) {
	inherited := filepath.SplitList(os.Getenv("PATH"))
	have := map[string]bool{}
	for _, d := range inherited {
		have[d] = true
	}
	for _, d := range extra {
		if !have[d] {
			have[d] = true
			inherited = append(inherited, d)
		}
	}
	os.Setenv("PATH", strings.Join(inherited, string(os.PathListSeparator)))
}

type Task struct {
	config.Step
	Path string
	Dups []string
}

type Plan struct {
	Tasks   []Task
	Missing []config.Step
}

func (p Plan) Installed() []string {
	labels := make([]string, len(p.Tasks))
	for i, t := range p.Tasks {
		labels[i] = t.Label
	}
	return labels
}

func (p Plan) Skipped() []string {
	labels := make([]string, len(p.Missing))
	for i, s := range p.Missing {
		labels[i] = s.Label
	}
	return labels
}

func Has(steps []config.Step, label string) bool {
	for _, s := range steps {
		if strings.EqualFold(s.Label, label) {
			return true
		}
	}
	return false
}

func NewPlan(steps []config.Step, only string) Plan {
	var p Plan
	warned := map[string]bool{}
	for _, s := range steps {
		if only != "" && !strings.EqualFold(s.Label, only) {
			continue
		}
		path, err := exec.LookPath(s.Binary)
		if _, ierr := exec.LookPath(s.Installed); err != nil || ierr != nil {
			p.Missing = append(p.Missing, s)
			continue
		}
		t := Task{Step: s, Path: path}
		if !warned[s.Binary] {
			warned[s.Binary] = true
			if dups := RealPaths(s.Binary); len(dups) > 1 {
				t.Dups = dups
			}
		}
		p.Tasks = append(p.Tasks, t)
	}
	return p
}

func RealPaths(bin string) []string {
	var found []string
	seen := map[string]bool{}
	for _, d := range filepath.SplitList(os.Getenv("PATH")) {
		if d == "" {
			continue
		}
		p := filepath.Join(d, bin)
		fi, err := os.Stat(p)
		if err != nil || fi.IsDir() || fi.Mode()&0o111 == 0 {
			continue
		}
		if r, err := filepath.EvalSymlinks(p); err == nil && !seen[r] {
			seen[r] = true
			found = append(found, r)
		}
	}
	return found
}

type versionOutput []byte

func (v *versionOutput) Write(p []byte) (int, error) {
	*v = append(*v, p[:min(len(p), 4096-len(*v))]...)
	return len(p), nil
}

func probeVersion(ctx context.Context, bin string) string {
	if bin == "-" || bin == "" {
		return ""
	}
	path, err := exec.LookPath(bin)
	if err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "--version")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 250 * time.Millisecond
	var out versionOutput
	cmd.Stdout, cmd.Stderr = &out, &out
	if cmd.Run() != nil {
		return ""
	}
	return string(versionRe.Find(out))
}

const tailLimit = 1024

// Only colour and cursor codes. Anything else stays in the text and fails the summary match.
var csi = regexp.MustCompile(`\x1b\[[0-9;?]*[@-~]`)

type outputTail struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (w *outputTail) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := len(p)
	if excess := w.buf.Len() + n - tailLimit; excess > 0 {
		w.buf.Next(excess)
	}
	w.buf.Write(p[max(0, n-tailLimit):])
	return n, nil
}

func (w *outputTail) lines() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	data := w.buf.Bytes()
	if len(data) == tailLimit {
		_, data, _ = bytes.Cut(data, []byte{'\n'})
	}
	return csi.ReplaceAllString(string(data), "")
}

// tee copies the step's stdout into w and returns the function that finishes the copy after the step.
// os/exec turns any writer that is not an *os.File into a pipe, so a terminal stdout would stop being one
// for the child. Keep it a terminal: give the child a pty and relay what it writes.
func tee(cmd *exec.Cmd, w io.Writer) (finish func()) {
	if out, ok := cmd.Stdout.(*os.File); ok && term.IsTerminal(out.Fd()) {
		if master, slave, err := openRelay(out); err == nil {
			cmd.Stdout = slave
			return relay(out, master, slave, w)
		}
	}
	cmd.Stdout = io.MultiWriter(cmd.Stdout, w)
	return func() {}
}

func openRelay(out *os.File) (master, slave *os.File, err error) {
	master, slave, err = pty.Open()
	if err != nil {
		return nil, nil, err
	}
	err = pty.InheritSize(out, master)
	if err == nil {
		// The real terminal already turns \n into \r\n.
		_, err = term.MakeRaw(slave.Fd())
	}
	if err != nil {
		_, _ = master.Close(), slave.Close()
		return nil, nil, err
	}
	if master, err = Pollable(master); err != nil {
		_ = slave.Close()
		return nil, nil, err
	}
	return master, slave, nil
}

func relay(out, master, slave *os.File, w io.Writer) (finish func()) {
	resized := make(chan os.Signal, 1)
	signal.Notify(resized, syscall.SIGWINCH)
	sized := make(chan struct{})
	go func() {
		defer close(sized)
		for range resized {
			if ws, err := unix.IoctlGetWinsize(int(out.Fd()), unix.TIOCGWINSZ); err == nil {
				_ = unix.IoctlSetWinsize(int(slave.Fd()), unix.TIOCSWINSZ, ws)
			}
		}
	}()
	copied := make(chan struct{})
	go func() {
		defer close(copied)
		// If the terminal is gone, closing the master makes the step's writes fail instead of block.
		defer master.Close()
		both := io.MultiWriter(out, w)
		if _, err := io.Copy(both, master); errors.Is(err, os.ErrDeadlineExceeded) {
			drain(both, master)
		}
	}()
	return func() {
		_ = master.SetReadDeadline(time.Now())
		<-copied
		signal.Stop(resized)
		close(resized)
		<-sized
		// macOS drops unread output when the last slave closes, so close it after the drain.
		_ = slave.Close()
	}
}

// drain copies what the ended step left in the pty. It limits bytes and time spent reading, so a
// grandchild that keeps writing cannot hold the step and a slow terminal does not lose output.
func drain(w io.Writer, master *os.File) {
	buf := make([]byte, 32*1024)
	for bytesLeft, wait := 1<<20, time.Second; bytesLeft > 0 && wait > 0; {
		start := time.Now()
		_ = master.SetReadDeadline(start.Add(50 * time.Millisecond))
		n, err := master.Read(buf)
		wait -= time.Since(start)
		bytesLeft -= n
		if _, werr := w.Write(buf[:n]); err != nil || werr != nil {
			return
		}
	}
}

// Pollable reopens a pty master so that read deadlines work on it. It always closes master.
func Pollable(master *os.File) (*os.File, error) {
	fd, err := unix.FcntlInt(master.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	_ = master.Close()
	if err != nil {
		return nil, err
	}
	if err := unix.SetNonblock(fd, true); err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	return os.NewFile(uintptr(fd), master.Name()), nil
}

type Result struct {
	Code          int
	Err           error
	Before, After string
	Dry           bool
	Cancelled     bool
	Skipped       bool
	SkipReport    string
}

func (r Result) OK() bool {
	return r.Err == nil && !r.Cancelled && (r.Code == 0 || r.Code == 1 && r.SkipReport != "")
}

type Outcome int

const (
	OutcomeRan Outcome = iota
	OutcomeUpdated
	OutcomeCurrent
	OutcomeFailed
	OutcomeSkipped
	OutcomeWithSkips
)

func (r Result) Outcome() Outcome {
	switch {
	case !r.OK():
		return OutcomeFailed
	case r.SkipReport != "":
		return OutcomeWithSkips
	case r.Before == "" || r.After == "":
		return OutcomeRan
	case r.Before == r.After:
		return OutcomeCurrent
	default:
		return OutcomeUpdated
	}
}

func (r Result) Change(label string) string {
	switch r.Outcome() {
	case OutcomeFailed:
		return fmt.Sprintf("%s update failed (exit %d).", label, r.Code)
	case OutcomeWithSkips:
		return label + ": " + r.SkipReport + "."
	case OutcomeUpdated:
		return fmt.Sprintf("%s updated from v%s to v%s.", label, r.Before, r.After)
	case OutcomeCurrent:
		return fmt.Sprintf("%s already at v%s.", label, r.After)
	default:
		if r.After != "" {
			return fmt.Sprintf("%s ran (starting version unknown, now at v%s).", label, r.After)
		}
		return label + " ran (no version to compare)."
	}
}

type Exec func(ctx context.Context, cmd *exec.Cmd) error

type Sink interface {
	Started(i int, t Task, cancel context.CancelFunc)
	Command(i int, t Task, cmd *exec.Cmd) Exec
	Done(i int, t Task, r Result)
}

type Summary struct {
	Done, Failed, Skipped int
	Results               []Result
}

type Runner struct {
	DryRun bool
}

func Direct(_ context.Context, cmd *exec.Cmd) error { return cmd.Run() }

func (r *Runner) Run(ctx context.Context, plan Plan, sink Sink) Summary {
	s := Summary{Skipped: len(plan.Missing), Results: make([]Result, len(plan.Tasks))}
	for i, t := range plan.Tasks {
		if ctx.Err() != nil {
			res := Result{Code: 130, Cancelled: true}
			s.Results[i] = res
			s.Failed++
			sink.Done(i, t, res)
			continue
		}
		res := r.step(ctx, i, t, sink)
		s.Results[i] = res
		if res.OK() {
			s.Done++
		} else {
			s.Failed++
		}
		sink.Done(i, t, res)
	}
	return s
}

func (r *Runner) step(ctx context.Context, i int, t Task, sink Sink) Result {
	var cancel context.CancelFunc
	if t.Timeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, t.Timeout)
	} else {
		ctx, cancel = context.WithCancel(ctx)
	}
	defer cancel()
	sink.Started(i, t, cancel)
	if r.DryRun {
		return Result{Dry: true}
	}
	res := Result{Before: probeVersion(ctx, t.Version)}
	if ctx.Err() != nil {
		return interrupted(ctx, t, " during --version before update")
	}
	cmd := exec.CommandContext(ctx, t.Path, t.Args...)
	cmd.WaitDelay = time.Second
	if len(t.Env) > 0 {
		cmd.Env = os.Environ()
		for k, v := range t.Env {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	run := sink.Command(i, t, cmd)
	if run == nil {
		run = Direct
	}
	var tail *outputTail
	finish := func() {}
	if t.SkipSummary != nil && cmd.Stdout != nil {
		tail = &outputTail{}
		finish = tee(cmd, tail)
	}
	err := run(ctx, cmd)
	finish()
	var ee *exec.ExitError
	switch {
	case err == nil:
		res.After = probeVersion(ctx, t.Version)
		if ctx.Err() != nil {
			return interrupted(ctx, t, " during --version after update")
		}
	case ctx.Err() != nil:
		return interrupted(ctx, t, "")
	case errors.As(err, &ee):
		res.Code = ee.ExitCode()
		if status, ok := ee.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			res.Code, res.Err = 128+int(status.Signal()), ee
		} else if res.Code == 1 && err == ee && tail != nil {
			res.SkipReport = strings.TrimSpace(t.SkipSummary.FindString(tail.lines()))
		}
	default:
		res.Code, res.Err = 127, err
	}
	return res
}

func interrupted(ctx context.Context, t Task, phase string) Result {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) && t.Timeout > 0 {
		return Result{Code: 124, Err: fmt.Errorf("timed out after %s%s", t.Timeout, phase)}
	}
	return Result{Code: 130, Cancelled: true}
}
