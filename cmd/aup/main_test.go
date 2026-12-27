package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/creack/pty"
)

func build(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "aup")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	return bin
}

type buffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *buffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *buffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func TestTUIRunEndToEnd(t *testing.T) {
	bin := build(t)
	home, tools := t.TempDir(), t.TempDir()
	write := func(path, body string, mode os.FileMode) {
		if err := os.WriteFile(path, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(tools, "aup-good"), "#!/bin/sh\nif [ \"$1\" = --version ]; then echo 'good 2.0.0'; exit; fi\ntest -t 1 && echo good-on-a-tty\n", 0o755)
	write(filepath.Join(tools, "aup-bad"), "#!/bin/sh\necho bad-output; exit 5\n", 0o755)
	write(filepath.Join(tools, "gap"), "#!/bin/sh\nprintf '\\033[1;32m6 updated, 0 adopted, 100 current, 147 skipped, 0 failed\\033[0m\\n'\nexit 1\n", 0o755)
	write(filepath.Join(tools, "aup-wrapper"), `#!/bin/sh
sh -c 'echo reader-ready; read answer </dev/tty' &
echo $! > "$HOME/reader.pid"
wait
`, 0o755)
	write(filepath.Join(tools, "aup-ask"), `#!/bin/sh
test -t 0 && test -t 1 && test -t 2 || exit 9
echo 'Confirm upgrade?'
read answer
test "$answer" = confirm-test || exit 8
printf '\033[31mregistry rejected upgrade\033[0m\n' >&2
exit 6
`, 0o755)
	cfg := filepath.Join(home, "config.toml")
	write(cfg, `[[step]]
label = "Good"
color = "5FD7A7"
binary = "aup-good"
version = "aup-good"
args = "update"

[[step]]
label = "Bad"
color = "FF6B8B"
binary = "aup-bad"
args = "update"

[[step]]
label = "Ghost"
color = "FFFFFF"
binary = "aup-not-installed"

[[step]]
label = "Invalid"
color = "FFFFFF"
binary = "aup-good"
timeout = "soon"

[[step]]
label = "Wrapper"
color = "ABCDEF"
binary = "aup-wrapper"
interactive = true
timeout = "500ms"

[[step]]
label = "Prompt"
color = "FF6B8B"
binary = "aup-ask"
interactive = true
timeout = "5s"

[[step]]
label = "Skills"
color = "A9B4D0"
skills_provider = "gap"
`, 0o644)

	cmd := exec.Command(bin, "--config", cfg)
	cmd.Env = append(os.Environ(), "HOME="+home, "PATH="+tools+":/bin:/usr/bin", "CI=", "TERM=xterm-256color", "NO_COLOR=")
	f, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 30, Cols: 100})
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	out := &buffer{}
	go io.Copy(out, f)
	wait := func(want string) {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for !strings.Contains(out.String(), want) {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %q\n%q", want, out.String())
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	wait("reader-ready")
	wait("Confirm upgrade?")
	data, err := os.ReadFile(filepath.Join(home, "reader.pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 1 {
		t.Fatalf("invalid reader pid: %q", data)
	}
	if syscall.Kill(pid, 0) == nil {
		state, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
		if err == nil && !strings.HasPrefix(strings.TrimSpace(string(state)), "Z") {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Errorf("interactive reader survived timeout and can steal the next prompt: %s", state)
		}
	}
	if _, err := f.Write([]byte("confirm-test\r")); err != nil {
		t.Fatal(err)
	}
	wait("failed, 1 skipped.")
	for _, want := range []string{
		"Steps: 2 completed, 4 failed, 1 skipped.", "Skills: 6 updated, 0 adopted, 100 current, 147 skipped, 0 failed.",
		"with skips", "step 4: timeout must be a duration", "bad-output",
		"Wrapper: timed out after 500ms", "Prompt last output: registry rejected upgrade",
	} {
		if !strings.Contains(ansi.Strip(out.String()), want) {
			t.Errorf("summary missing %q", want)
		}
	}
	if _, err := f.Write([]byte("\r")); err != nil {
		t.Fatal(err)
	}
	err = cmd.Wait()
	var ee *exec.ExitError
	if err == nil || !errors.As(err, &ee) || ee.ExitCode() != 1 {
		t.Fatalf("exit err=%v\n%q", err, out.String())
	}
	wait("Update report")
	plain := ansi.Strip(out.String())
	for _, want := range []string{"Good already at", "v2.0.0", "Bad update failed (exit 5).", "Prompt update failed (exit 6).", "Ghost skipped (not installed)."} {
		if !strings.Contains(plain, want) {
			t.Fatalf("%q missing from %q", want, plain)
		}
	}
	log, err := os.ReadFile(filepath.Join(home, ".local/state/aup/last.log"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(log), "confirm-test") {
		t.Fatal("log captured interactive input")
	}
	for _, want := range []string{
		"good-on-a-tty", "bad-output", "Bad update failed (exit 5).", "registry rejected upgrade",
		"Steps: 2 completed, 4 failed, 1 skipped.", "Skills: 6 updated, 0 adopted, 100 current, 147 skipped, 0 failed.",
	} {
		if !strings.Contains(string(log), want) {
			t.Fatalf("%q missing from log %q", want, log)
		}
	}
	if strings.Contains(string(log), "\x1b") {
		t.Fatalf("log has escape codes: %q", log)
	}
}
