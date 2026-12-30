package tui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"sync"
	"syscall"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/creack/pty"
	"golang.org/x/sys/unix"

	"github.com/edheltzel/aup/internal/runner"
)

// A step on the TUI pty sees a terminal, so a line prompt waits. Answer yes once, and not again until the next line.
// ponytail: line readers only. A read -n1 keeps the extra CR and would answer the next prompt with its default.
var confirmRe = regexp.MustCompile(`(?i)(?:\[[yn]/[yn](?:/q)?\]|\([yn]/[yn]\)\??)\s*$`)
var csiRe = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)

type yeser struct {
	tail []byte
	hold bool
}

func (y *yeser) reply(p []byte) []byte {
	y.tail = append(y.tail, p...)
	if i := bytes.LastIndexByte(y.tail, '\n'); i >= 0 {
		y.tail = append([]byte(nil), y.tail[i+1:]...)
		y.hold = false
	}
	if len(y.tail) > 512 {
		y.tail = append([]byte(nil), y.tail[len(y.tail)-512:]...)
	}
	if y.hold {
		return nil
	}
	plain := csiRe.ReplaceAll(y.tail, nil)
	plain = plain[bytes.LastIndexByte(plain, '\r')+1:]
	if !bytes.Contains(plain, []byte{'?'}) || !confirmRe.Match(plain) {
		return nil
	}
	y.hold = true
	return []byte("y\r")
}

type execMsg struct {
	cmd    *exec.Cmd
	log    io.Writer
	out    *screen
	size   pty.Winsize
	start  chan struct{}
	result chan error
}

func (m *execMsg) SetStdin(r io.Reader)  { m.cmd.Stdin = r }
func (m *execMsg) SetStdout(w io.Writer) { m.cmd.Stdout = w }
func (m *execMsg) SetStderr(w io.Writer) { m.cmd.Stderr = w }

func (m *execMsg) Run() (err error) {
	close(m.start)
	m.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if input, ok := m.cmd.Stdin.(*os.File); ok {
		fd := int(input.Fd())
		group, queryErr := unix.IoctlGetInt(fd, unix.TIOCGPGRP)
		if queryErr != nil && !errors.Is(queryErr, unix.ENOTTY) {
			return fmt.Errorf("reading terminal process group: %w", queryErr)
		}
		if queryErr == nil && group == unix.Getpgrp() {
			m.cmd.SysProcAttr.Foreground = true
			m.cmd.SysProcAttr.Ctty = fd
		}
	}
	cancelGroup(m.cmd)
	master, tty, err := pty.Open()
	if err != nil {
		return err
	}
	console := m.cmd.Stdout
	m.cmd.Stdout, m.cmd.Stderr = tty, tty
	if err = pty.Setsize(tty, &m.size); err == nil {
		err = m.cmd.Start()
		if attr := m.cmd.SysProcAttr; attr.Foreground {
			if !signal.Ignored(unix.SIGTTOU) {
				signal.Ignore(unix.SIGTTOU)
				defer signal.Reset(unix.SIGTTOU)
			}
			defer func() {
				if restore := unix.IoctlSetPointerInt(attr.Ctty, unix.TIOCSPGRP, unix.Getpgrp()); restore != nil {
					err = errors.Join(err, fmt.Errorf("restoring terminal process group: %w", restore))
				}
			}()
		}
	}
	tty.Close()
	if err != nil {
		master.Close()
		return err
	}
	f, err := pollableMaster(master, m.cmd)
	if err != nil {
		return err
	}
	defer f.Close()
	return drainPTY(f, m.cmd, m.log, func(p []byte) {
		_, _ = console.Write(p)
		m.out.Write(p, int(m.size.Rows), int(m.size.Cols))
	})
}

type Sender interface{ Send(tea.Msg) }

type Bridge struct {
	Program Sender
	Log     runner.Sink
	Size    *Size

	mu   sync.Mutex
	kill func()
	in   *inbox
}

type inbox struct {
	mu   sync.Mutex
	buf  [][]byte
	wake chan struct{}
	stop chan struct{}
}

func newInbox() *inbox {
	return &inbox{wake: make(chan struct{}, 1), stop: make(chan struct{})}
}

func (q *inbox) put(p []byte) {
	q.mu.Lock()
	q.buf = append(q.buf, p)
	q.mu.Unlock()
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (q *inbox) take() [][]byte {
	q.mu.Lock()
	defer q.mu.Unlock()
	buf := q.buf
	q.buf = nil
	return buf
}

func (q *inbox) feed(w io.Writer) {
	for {
		select {
		case <-q.wake:
		case <-q.stop:
			return
		}
		for _, p := range q.take() {
			if _, err := w.Write(p); err != nil {
				return
			}
		}
	}
}

func (b *Bridge) Started(i int, t runner.Task, cancel context.CancelFunc) {
	b.setKill(cancel)
	b.Log.Started(i, t, cancel)
	b.Program.Send(StartedMsg{I: i})
}

func (b *Bridge) Command(i int, t runner.Task, cmd *exec.Cmd) runner.Exec {
	b.Log.Command(i, t, cmd)
	if t.Interactive {
		return b.interactive
	}
	return func(_ context.Context, cmd *exec.Cmd) error { return b.pty(i, cmd) }
}

func (b *Bridge) Done(i int, t runner.Task, r runner.Result) {
	b.setKill(nil)
	b.Log.Done(i, t, r)
	b.Program.Send(DoneMsg{I: i, Result: r})
}

func (b *Bridge) CancelStep() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.kill != nil {
		b.kill()
	}
}

func (b *Bridge) Input(p []byte) {
	b.mu.Lock()
	in := b.in
	b.mu.Unlock()
	if in != nil {
		in.put(p)
	}
}

func (b *Bridge) setKill(f func()) {
	b.mu.Lock()
	b.kill = f
	b.mu.Unlock()
}

func (b *Bridge) setInput(f *inbox) {
	b.mu.Lock()
	b.in = f
	b.mu.Unlock()
}

func (b *Bridge) interactive(ctx context.Context, cmd *exec.Cmd) error {
	start := make(chan struct{})
	ch := make(chan error, 1)
	b.Program.Send(&execMsg{cmd: cmd, log: cmd.Stdout, start: start, result: ch})
	select {
	case err := <-ch:
		return err
	case <-ctx.Done():
		select {
		case <-start:
			return <-ch
		default:
			return ctx.Err()
		}
	}
}

func cancelGroup(cmd *exec.Cmd) {
	cmd.Cancel = func() error { return unix.Kill(-cmd.Process.Pid, unix.SIGKILL) }
}

func (b *Bridge) pty(i int, cmd *exec.Cmd) error {
	log := cmd.Stdout
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil
	size := &pty.Winsize{Rows: 24, Cols: 80}
	if b.Size != nil {
		if rows, cols := b.Size.Get(); rows > 0 && cols > 0 {
			size = &pty.Winsize{Rows: uint16(rows), Cols: uint16(cols)}
		}
	}
	cancelGroup(cmd)
	master, err := pty.StartWithSize(cmd, size)
	if err != nil {
		return err
	}
	f, err := pollableMaster(master, cmd)
	if err != nil {
		return err
	}
	defer f.Close()
	in := newInbox()
	go in.feed(f)
	b.setInput(in)
	defer func() {
		b.setInput(nil)
		close(in.stop)
	}()
	var auto yeser
	return drainPTY(f, cmd, log, func(p []byte) {
		if ans := auto.reply(p); ans != nil {
			in.put(ans)
		}
		b.Program.Send(OutputMsg{I: i, Data: append([]byte(nil), p...), Rows: int(size.Rows), Cols: int(size.Cols)})
	})
}

func pollableMaster(master *os.File, cmd *exec.Cmd) (*os.File, error) {
	f, err := runner.Pollable(master)
	if err != nil {
		_ = cmd.Cancel()
		_ = cmd.Wait()
	}
	return f, err
}

func drainPTY(f *os.File, cmd *exec.Cmd, log io.Writer, output func([]byte)) error {
	copied := make(chan struct{})
	go func() {
		defer close(copied)
		buf := make([]byte, 32*1024)
		for {
			n, err := f.Read(buf)
			if n > 0 {
				if log != nil {
					_, _ = log.Write(buf[:n])
				}
				output(buf[:n])
			}
			if err != nil {
				return
			}
		}
	}()
	werr := cmd.Wait()
	_ = f.SetReadDeadline(time.Now().Add(250 * time.Millisecond))
	<-copied
	return werr
}
