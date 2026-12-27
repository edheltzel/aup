package cli

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
)

type env struct {
	home, bin string
}

func setup(t *testing.T) env {
	t.Helper()
	e := env{home: t.TempDir(), bin: t.TempDir()}
	t.Setenv("HOME", e.home)
	t.Setenv("PATH", e.bin+":/bin:/usr/bin")
	t.Setenv("NO_COLOR", "")
	t.Setenv("CI", "1")
	t.Setenv("AUP_CONFIG", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	oldDirs, oldTTY := knownDirs, isTTY
	knownDirs = func(string) []string { return nil }
	isTTY = func(any) bool { return false }
	t.Cleanup(func() { knownDirs, isTTY = oldDirs, oldTTY })
	return e
}

func fake(t *testing.T, dir, name, script string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func manifest(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "steps.toml")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func entry(label, binary, args string) string {
	return "[[harness]]\nlabel = \"" + label + "\"\ncolor = \"B392D7\"\nbinary = \"" + binary + "\"\nversion = \"" + binary + "\"\nargs = \"" + args + "\"\n"
}

func aup(t *testing.T, args ...string) (string, int) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := Run(context.Background(), args, strings.NewReader(""), &out, &errOut)
	return out.String() + errOut.String(), code
}

func TestSkipsMissingBinary(t *testing.T) {
	setup(t)
	out, code := aup(t, "--manifest", manifest(t, entry("Ghost", "aup-test-not-installed", "update")))
	if code != 0 || !strings.Contains(out, "Not installed (skipped): Ghost") || !strings.Contains(out, "0 updated, 0 failed, 1 skipped.") {
		t.Fatalf("code=%d out=%q", code, out)
	}
}

func TestChecksInstalledBeforeRunning(t *testing.T) {
	e := setup(t)
	marker := filepath.Join(e.home, "ran")
	fake(t, e.bin, "aup-pm", "touch "+marker)
	fake(t, e.bin, "aup-tool", "true")
	m := manifest(t, entry("Absent", "aup-pm", "x")+"installed = \"aup-test-not-installed\"\n"+entry("Present", "aup-pm", "x")+"installed = \"aup-tool\"\n")
	out, code := aup(t, "--manifest", m)
	if code != 0 || !strings.Contains(out, "Installed: Present\n") || !strings.Contains(out, "Not installed (skipped): Absent\n") {
		t.Fatalf("code=%d out=%q", code, out)
	}
	if strings.Index(out, "Not installed") > strings.Index(out, "Present Update in Progress") {
		t.Fatalf("check did not come first: %q", out)
	}
	if strings.Contains(out, "Absent Update") || !strings.Contains(out, "1 updated, 0 failed, 1 skipped.") {
		t.Fatalf("out=%q", out)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("installed entry did not run")
	}
}

func TestFailureDoesNotStopLaterSteps(t *testing.T) {
	e := setup(t)
	marker := filepath.Join(e.home, "ran")
	fake(t, e.bin, "aup-bad", "exit 3")
	fake(t, e.bin, "aup-good", "echo 'aup-good 1.2.3'; touch "+marker)
	out, code := aup(t, "--manifest", manifest(t, entry("Bad", "aup-bad", "x")+entry("Good", "aup-good", "x")))
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("later step did not run: %q", out)
	}
	if code != 1 || !strings.Contains(out, "Bad update failed (exit 3).") || !strings.Contains(out, "Good already at") || !strings.Contains(out, "v1.2.3") {
		t.Fatalf("code=%d out=%q", code, out)
	}
}

func TestDryRunRunsNothing(t *testing.T) {
	e := setup(t)
	marker := filepath.Join(e.home, "ran")
	fake(t, e.bin, "aup-good", "touch "+marker)
	out, code := aup(t, "--dry-run", "--manifest", manifest(t, entry("Good", "aup-good", "update --now")))
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("dry run executed the binary")
	}
	if _, err := os.Stat(filepath.Join(e.home, ".local/state/aup/last.log")); err == nil {
		t.Fatal("dry run wrote the log")
	}
	if code != 0 || !strings.Contains(out, "Good would run: ") || !strings.Contains(out, "update --now") {
		t.Fatalf("code=%d out=%q", code, out)
	}
}

func TestSkillsProviderCommands(t *testing.T) {
	e := setup(t)
	for _, tc := range []struct{ provider, bin, args string }{
		{"gap", "gap", "update --global"},
		{"skills.sh", "npx", "skills update --global"},
	} {
		fake(t, e.bin, tc.bin, `echo "1.2.3 executed: $*"`)
		cfg := manifest(t, "[[step]]\nlabel = 'Skills'\ncolor = 'A9B4D0'\nskills_provider = '"+tc.provider+"'\n")
		out, code := aup(t, "--config", cfg, "--only", "skills", "--dry-run")
		want := "Skills would run: " + filepath.Join(e.bin, tc.bin) + " " + tc.args + "\n"
		if code != 0 || !strings.Contains(out, want) || strings.Contains(out, "executed:") {
			t.Fatalf("%s dry run: code=%d out=%q", tc.provider, code, out)
		}
		out, code = aup(t, "--config", cfg, "--only", "Skills")
		if code != 0 || !strings.Contains(out, "executed: "+tc.args+"\n") || !strings.Contains(out, "Skills ran (no version to compare).") {
			t.Fatalf("%s: code=%d out=%q", tc.provider, code, out)
		}
	}
}

func TestGapSkipReport(t *testing.T) {
	const provider = "skills_provider = 'gap'"
	const totals = "6 updated, 0 adopted, 100 current, 147 skipped, 0 failed"
	for _, tc := range []struct {
		name, command, output, exit string
		warn                        bool
	}{
		{"skips", provider, strings.Repeat("x", 2048) + "\n" + totals, "1", true},
		{"only skips", provider, "0 updated, 0 adopted, 0 current, 1 skipped, 0 failed", "1", true},
		{"real failures", provider, "6 updated, 0 adopted, 100 current, 147 skipped, 1 failed", "1", false},
		{"missing summary", provider, "cannot read skills", "1", false},
		{"no skips", provider, "0 updated, 0 adopted, 1 current, 0 skipped, 0 failed", "1", false},
		{"partial line", provider, "error: " + strings.Repeat("9", 1024) + totals, "1", false},
		{"trailing error", provider, totals + "\nwrite failed", "1", false},
		{"other exit", provider, totals, "2", false},
		{"custom command", "binary = 'gap'\nargs = 'update --global'", totals, "1", false},
		{"other provider", "skills_provider = 'skills.sh'", totals, "1", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			for _, bin := range []string{"gap", "npx"} {
				fake(t, e.bin, bin, "echo '"+tc.output+"'\nexit "+tc.exit)
			}
			cfg := manifest(t, "[[step]]\nlabel = 'Tools'\ncolor = 'A9B4D0'\n"+tc.command+"\n")
			out, code := aup(t, "--config", cfg)
			log, err := os.ReadFile(filepath.Join(e.home, ".local/state/aup/last.log"))
			if err != nil {
				t.Fatal(err)
			}
			for _, text := range []string{out, string(log)} {
				_, report, _ := strings.Cut(text, "Update report")
				if tc.warn {
					lines := strings.Split(tc.output, "\n")
					if code != 0 || !strings.Contains(report, "Tools: "+lines[len(lines)-1]) ||
						!strings.Contains(report, "Steps: 1 completed, 0 failed, 0 skipped.") {
						t.Fatalf("code=%d report=%s", code, report)
					}
				} else if code != 1 || !strings.Contains(report, "Tools update failed (exit "+tc.exit+").") {
					t.Fatalf("code=%d report=%s", code, report)
				}
			}
		})
	}
}

func TestMissingGapDoesNotFallBackToSkillsSH(t *testing.T) {
	e := setup(t)
	t.Setenv("PATH", e.bin)
	fake(t, e.bin, "npx", "exit 1")
	cfg := manifest(t, "[[harness]]\nlabel = 'Skills'\ncolor = 'A9B4D0'\nskills_provider = 'gap'\n")
	out, code := aup(t, "--config", cfg, "--only", "Skills")
	if code != 0 || !strings.Contains(out, "Not installed (skipped): Skills") {
		t.Fatalf("code=%d out=%q", code, out)
	}
}

func TestOnlyFiltersByNameIgnoringCase(t *testing.T) {
	e := setup(t)
	fake(t, e.bin, "aup-a", "echo ran-a")
	fake(t, e.bin, "aup-b", "echo ran-b")
	m := manifest(t, entry("Alpha", "aup-a", "x")+entry("Beta", "aup-b", "x"))
	out, code := aup(t, "--only", "bETa", "--manifest", m)
	if code != 0 || strings.Contains(out, "ran-a") || !strings.Contains(out, "ran-b") {
		t.Fatalf("code=%d out=%q", code, out)
	}
	if _, code := aup(t, "--only", "nope", "--manifest", m); code != 1 {
		t.Fatalf("unknown --only exit = %d, want 1", code)
	}
}

func TestWarnsOnDuplicateInstalls(t *testing.T) {
	e := setup(t)
	other := t.TempDir()
	fake(t, e.bin, "aup-dup", "true")
	fake(t, other, "aup-dup", "true")
	t.Setenv("PATH", e.bin+":"+other+":/bin:/usr/bin")
	out, _ := aup(t, "--dry-run", "--manifest", manifest(t, entry("Dup", "aup-dup", "x")))
	if !strings.Contains(out, "warning: aup-dup is installed more than once") || !strings.Contains(out, e.bin) || !strings.Contains(out, other) {
		t.Fatalf("out=%q", out)
	}
}

func TestSymlinkToSameBinaryIsNotDuplicate(t *testing.T) {
	e := setup(t)
	other := t.TempDir()
	fake(t, e.bin, "aup-one", "true")
	if err := os.Symlink(filepath.Join(e.bin, "aup-one"), filepath.Join(other, "aup-one")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", e.bin+":"+other+":/bin:/usr/bin")
	out, _ := aup(t, "--dry-run", "--manifest", manifest(t, entry("One", "aup-one", "x")))
	if strings.Contains(out, "warning") {
		t.Fatalf("out=%q", out)
	}
}

func TestLogFileTeesOutput(t *testing.T) {
	e := setup(t)
	fake(t, e.bin, "aup-good", "echo hello-from-child; echo oops >&2")
	out, _ := aup(t, "--manifest", manifest(t, entry("Good", "aup-good", "x")))
	log, err := os.ReadFile(filepath.Join(e.home, ".local/state/aup/last.log"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"hello-from-child", "oops", "Good ran (no version to compare)."} {
		if !strings.Contains(string(log), want) || !strings.Contains(out, want) {
			t.Fatalf("%q missing\nlog=%q\nout=%q", want, log, out)
		}
	}
}

func TestChildKeepsTerminalWhenStdoutIsTTY(t *testing.T) {
	real := isTTY
	e := setup(t)
	isTTY = real
	fake(t, e.bin, "aup-tty", "echo child-output; test -t 1 && test -t 2")
	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer ptmx.Close()
	defer tty.Close()
	go io.Copy(io.Discard, ptmx)
	if code := Run(context.Background(), []string{"--manifest", manifest(t, entry("Tty", "aup-tty", "x"))}, strings.NewReader(""), tty, tty); code != 0 {
		t.Fatalf("child did not get the terminal, exit %d", code)
	}
	log, err := os.ReadFile(filepath.Join(e.home, ".local/state/aup/last.log"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(log), "child-output") || !strings.Contains(string(log), "Tty exit 0") {
		t.Fatalf("log=%q", log)
	}
}

func TestLogKeptWhenRunCannotStart(t *testing.T) {
	e := setup(t)
	logPath := filepath.Join(e.home, ".local/state/aup/last.log")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logPath, []byte("previous run"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := manifest(t, entry("Alpha", "aup-a", "x"))
	aup(t, "--only", "nope", "--manifest", m)
	aup(t, "--manifest", filepath.Join(e.home, "missing.toml"))
	if got, _ := os.ReadFile(logPath); string(got) != "previous run" {
		t.Fatalf("log overwritten: %q", got)
	}
}

func TestLogHasNoColourCodes(t *testing.T) {
	e := setup(t)
	isTTY = func(any) bool { return true }
	fake(t, e.bin, "aup-good", "true")
	out, _ := aup(t, "--manifest", manifest(t, entry("Good", "aup-good", "x")))
	log, err := os.ReadFile(filepath.Join(e.home, ".local/state/aup/last.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "\x1b[") || strings.Contains(string(log), "\x1b") || !strings.Contains(string(log), "Good ran (no version to compare).") {
		t.Fatalf("out=%q log=%q", out, log)
	}
}

func TestNoColorGivesPlainText(t *testing.T) {
	e := setup(t)
	isTTY = func(any) bool { return true }
	fake(t, e.bin, "aup-good", "true")
	m := manifest(t, entry("Good", "aup-good", "x"))
	if out, _ := aup(t, "--manifest", m); !strings.Contains(out, "\x1b[") {
		t.Fatalf("expected colour on a tty: %q", out)
	}
	t.Setenv("NO_COLOR", "1")
	if out, _ := aup(t, "--manifest", m); strings.Contains(out, "\x1b") {
		t.Fatalf("NO_COLOR ignored: %q", out)
	}
}

func TestKnownDirsAreOnPath(t *testing.T) {
	e := setup(t)
	extra := t.TempDir()
	knownDirs = func(string) []string { return []string{extra} }
	fake(t, extra, "aup-extra", "echo ok")
	out, code := aup(t, "--manifest", manifest(t, entry("Extra", "aup-extra", "x")))
	if code != 0 || !strings.Contains(out, "Extra ran (no version to compare).") {
		t.Fatalf("code=%d out=%q home=%s", code, out, e.home)
	}
}

func TestKnownDirsAppendOrder(t *testing.T) {
	real := knownDirs
	setup(t)
	want := "/opt/homebrew/bin,/opt/homebrew/sbin,/h/.local/bin,/h/.bun/bin,/h/.empryo/bin,/h/Library/pnpm,/usr/local/bin"
	if got := strings.Join(real("/h"), ","); got != want {
		t.Fatalf("known dirs %s, want %s", got, want)
	}
}

func TestInheritedPathWinsOverKnownDirs(t *testing.T) {
	e := setup(t)
	first, second := t.TempDir(), t.TempDir()
	knownDirs = func(string) []string { return []string{first, second} }
	fake(t, e.bin, "aup-inherited", "echo from-path")
	fake(t, first, "aup-inherited", "echo from-known")
	fake(t, first, "aup-both", "echo from-first")
	fake(t, second, "aup-both", "echo from-second")
	out, _ := aup(t, "--manifest", manifest(t, entry("Inh", "aup-inherited", "x")+entry("Both", "aup-both", "x")))
	if !strings.Contains(out, "from-path") || strings.Contains(out, "from-known") || !strings.Contains(out, "from-first") || strings.Contains(out, "from-second") {
		t.Fatalf("out=%q", out)
	}
}

func TestInheritedPathOrderIsKept(t *testing.T) {
	setup(t)
	t.Setenv("PATH", "/a:/b")
	knownDirs = func(string) []string { return []string{"/b", "/c"} }
	aup(t, "--dry-run", "--manifest", manifest(t, ""))
	if got := os.Getenv("PATH"); got != "/a:/b:/c" {
		t.Fatalf("PATH=%s, want /a:/b:/c", got)
	}
}

func TestBadRowFailsRunButOthersContinue(t *testing.T) {
	e := setup(t)
	fake(t, e.bin, "aup-good", "echo ran")
	m := manifest(t, "[[harness]]\nlabel = \"NoColor\"\nbinary = \"x\"\n"+entry("Good", "aup-good", "x"))
	out, code := aup(t, "--manifest", m)
	if code != 1 || !strings.Contains(out, "harness 1: missing color") || !strings.Contains(out, "Good ran (no version to compare).") {
		t.Fatalf("code=%d out=%q", code, out)
	}
}

func TestReportShowsVersionChange(t *testing.T) {
	e := setup(t)
	state := filepath.Join(e.home, "v")
	if err := os.WriteFile(state, []byte("1.0.0"), 0o644); err != nil {
		t.Fatal(err)
	}
	fake(t, e.bin, "aup-up", "if [ \"$1\" = --version ]; then echo \"aup-up $(cat "+state+")\"; else echo 1.2.0 > "+state+"; fi")
	fake(t, e.bin, "aup-same", "echo 'aup-same 3.0.0'")
	fake(t, e.bin, "aup-bad", "exit 4")
	m := manifest(t, entry("Up", "aup-up", "x")+entry("Same", "aup-same", "x")+entry("Bad", "aup-bad", "x")+entry("Ghost", "aup-test-not-installed", "x"))
	out, _ := aup(t, "--manifest", m)
	i := strings.Index(out, "Update report")
	if i < 0 {
		t.Fatalf("no report: %q", out)
	}
	rep := out[i:]
	for _, want := range []string{"Up updated from", "v1.0.0", "v1.2.0", "Same already at", "v3.0.0", "Bad update failed (exit 4).", "Ghost skipped (not installed)."} {
		if !strings.Contains(rep, want) {
			t.Fatalf("%q missing from report %q", want, rep)
		}
	}
}

func TestFailedFirstProbeDoesNotImplyCurrent(t *testing.T) {
	e := setup(t)
	fake(t, e.bin, "aup-recover", `
if [ "$1" = --version ]; then
  test -f "$HOME/updated" || exit 1
  echo 2.3.4
else
  touch "$HOME/updated"
fi`)
	out, code := aup(t, "--config", manifest(t, entry("Recover", "aup-recover", "update")))
	_, report, _ := strings.Cut(out, "Update report")
	if code != 0 || strings.Contains(out, "already at") || !strings.Contains(report, "starting version unknown") || !strings.Contains(report, "v2.3.4") {
		t.Fatalf("code=%d output=%s", code, out)
	}
}

func TestTypoIsReportedOnStderr(t *testing.T) {
	e := setup(t)
	fake(t, e.bin, "aup-good", "echo ran")
	m := manifest(t, entry("Good", "aup-good", "x")+"timout = \"5s\"\n")
	out, code := aup(t, "--config", m)
	if code != 0 || !strings.Contains(out, `did you mean "timeout"`) {
		t.Fatalf("code=%d out=%q", code, out)
	}
}

func TestBadFlagExitsTwo(t *testing.T) {
	setup(t)
	if out, code := aup(t, "--bogus"); code != 2 || !strings.Contains(out, "unknown flag") {
		t.Fatalf("code=%d out=%q", code, out)
	}
}

func TestConfigFlagAndStepTables(t *testing.T) {
	e := setup(t)
	fake(t, e.bin, "aup-good", "echo ran-step")
	m := manifest(t, "[[step]]\nlabel = \"Good\"\ncolor = \"B392D7\"\nbinary = \"aup-good\"\nargs = [\"x\"]\n")
	out, code := aup(t, "--config", m)
	if code != 0 || !strings.Contains(out, "ran-step") || !strings.Contains(out, "Good ran (no version to compare).") {
		t.Fatalf("code=%d out=%q", code, out)
	}
}

func TestTimeoutFailsStepAndContinues(t *testing.T) {
	e := setup(t)
	fake(t, e.bin, "aup-slow", `if [ "$1" != --version ]; then echo started-slow; exec sleep 5; fi`)
	fake(t, e.bin, "aup-good", "echo ran-good")
	m := manifest(t, entry("Slow", "aup-slow", "x")+"timeout = \"200ms\"\n"+entry("Good", "aup-good", "x"))
	out, code := aup(t, "--manifest", m)
	if code != 1 || !strings.Contains(out, "started-slow") || !strings.Contains(out, "Slow update failed (exit 124).") || !strings.Contains(out, "timed out after 200ms") || !strings.Contains(out, "ran-good") {
		t.Fatalf("code=%d out=%q", code, out)
	}
}

func TestTimeoutIncludesVersionChecks(t *testing.T) {
	for _, phase := range []string{"before", "after"} {
		t.Run(phase, func(t *testing.T) {
			e := setup(t)
			fake(t, e.bin, "aup-check", `
if [ "$1" = --version ]; then
  if [ -f "$HOME/updated" ]; then phase=after; else phase=before; fi
  if [ "$phase" = `+phase+` ]; then exec sleep 1; fi
  echo 1.2.3
else
  touch "$HOME/updated"
fi`)
			fake(t, e.bin, "aup-next", "echo next-ran")
			cfg := manifest(t, entry("Check", "aup-check", "upgrade")+"timeout = \"150ms\"\n"+entry("Next", "aup-next", "upgrade"))
			out, code := aup(t, "--config", cfg)
			_, err := os.Stat(filepath.Join(e.home, "updated"))
			if code != 1 || (err == nil) != (phase == "after") || !strings.Contains(out, "Check update failed (exit 124)") ||
				!strings.Contains(out, "timed out after 150ms") || !strings.Contains(out, "--version "+phase) || !strings.Contains(out, "next-ran") {
				t.Fatalf("code=%d update=%v output=%s", code, err, out)
			}
		})
	}
}

func TestReportNamesSignalAndFailedExecutable(t *testing.T) {
	e := setup(t)
	fake(t, e.bin, "aup-signal", `if [ "$1" != --version ]; then kill -TERM $$; fi`)
	if err := os.WriteFile(filepath.Join(e.bin, "aup-broken"), []byte("#!/no/such/interpreter\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := manifest(t, entry("Signal", "aup-signal", "upgrade")+entry("Broken", "aup-broken", "upgrade"))
	var out, errOut bytes.Buffer
	code := Run(t.Context(), []string{"--config", cfg}, strings.NewReader(""), &out, &errOut)
	_, report, _ := strings.Cut(out.String(), "Update report")
	if code != 1 || !strings.Contains(report, "Signal update failed (exit 143)") || !strings.Contains(report, "signal: terminated") ||
		!strings.Contains(report, "Broken update failed (exit 127)") || !strings.Contains(report, "aup-broken") {
		t.Fatalf("code=%d report=%q", code, report)
	}
}

func TestOnlyExplainsInvalidStep(t *testing.T) {
	setup(t)
	cfg := manifest(t, entry("Broken", "aup-broken", "upgrade")+"timeout = \"soon\"\n")
	out, code := aup(t, "--config", cfg, "--only", "Broken")
	if code != 1 || !strings.Contains(out, "harness 1: timeout must be a duration") {
		t.Fatalf("code=%d output=%s", code, out)
	}
}

func TestEnvReachesStep(t *testing.T) {
	e := setup(t)
	fake(t, e.bin, "aup-env", "echo value=$AUP_TEST_VALUE")
	out, _ := aup(t, "--manifest", manifest(t, entry("Env", "aup-env", "x")+"env = { AUP_TEST_VALUE = \"42\" }\n"))
	if !strings.Contains(out, "value=42") {
		t.Fatalf("out=%q", out)
	}
}

func TestModeSelection(t *testing.T) {
	setup(t)
	isTTY = func(any) bool { return true }
	t.Setenv("CI", "")
	t.Setenv("TERM", "xterm-256color")
	cases := []struct {
		name string
		o    options
		env  [2]string
		want bool
	}{
		{"terminal", options{}, [2]string{}, true},
		{"plain flag", options{plain: true}, [2]string{}, false},
		{"dry run", options{dry: true}, [2]string{}, false},
		{"dry run with tui", options{dry: true, tui: true}, [2]string{}, true},
		{"ci", options{}, [2]string{"CI", "true"}, false},
		{"dumb terminal", options{}, [2]string{"TERM", "dumb"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.env[0] != "" {
				t.Setenv(c.env[0], c.env[1])
			}
			if got := useTUI(c.o, nil, nil); got != c.want {
				t.Fatalf("useTUI=%v want %v", got, c.want)
			}
		})
	}
	isTTY = func(v any) bool { return v != nil }
	if useTUI(options{}, nil, &bytes.Buffer{}) {
		t.Fatal("tui without a terminal on stdin")
	}
}

func TestGapKeepsTerminalAndSkipReportWhenStdoutIsTTY(t *testing.T) {
	const totals = "0 updated, 0 adopted, 0 current, 3 skipped, 0 failed"
	real := isTTY
	for _, tc := range []struct {
		name, script string
		code         int
		readAfter    time.Duration
	}{
		{name: "styled summary", script: `printf '\033[1m` + totals + `\033[0m\n'`},
		{name: "carriage returns", script: `printf '` + totals + `\r\n'`},
		{name: "slow terminal", script: `i=0; while [ $i -lt 400 ]; do echo "line $i of the skill list"; i=$((i+1)); done; echo '` + totals + `'`, readAfter: 300 * time.Millisecond},
		{name: "background child", script: `sleep 5 2>/dev/null & echo '` + totals + `'`},
		{name: "resize", script: `exec 3>&1; i=0; until [ "$(stty size <&3)" = '40 120' ]; do i=$((i+1)); [ $i -lt 60 ] || exit 8; sleep 0.05; done; echo '` + totals + `'`},
		{name: "summary inside a title sequence", script: `printf '\033]0;'; printf '%02000d' 0; printf '\n` + totals + `\n\033\\'`, code: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			isTTY = real
			fake(t, e.bin, "gap", "test -t 1 && test -t 2 || { echo 'gap: not a terminal'; exit 9; }\n"+tc.script+"\nexit 1")
			ptmx, tty, err := pty.Open()
			if err != nil {
				t.Fatal(err)
			}
			defer ptmx.Close()
			defer tty.Close()
			var out bytes.Buffer
			copied := make(chan struct{})
			go func() { time.Sleep(tc.readAfter); io.Copy(&out, ptmx); close(copied) }()
			stop, stopped := make(chan struct{}), make(chan struct{})
			go func() {
				defer close(stopped)
				for tc.name == "resize" {
					select {
					case <-stop:
						return
					case <-time.After(100 * time.Millisecond):
						_ = pty.Setsize(tty, &pty.Winsize{Rows: 40, Cols: 120})
						_ = syscall.Kill(os.Getpid(), syscall.SIGWINCH)
					}
				}
			}()
			cfg := manifest(t, "[[step]]\nlabel = 'Skills'\ncolor = 'A9B4D0'\nskills_provider = 'gap'\n")
			start := time.Now()
			code := Run(context.Background(), []string{"--plain", "--config", cfg}, strings.NewReader(""), tty, tty)
			took := time.Since(start)
			close(stop)
			<-stopped
			time.Sleep(tc.readAfter)
			tty.Close()
			<-copied
			text := out.String()
			if code != tc.code || took > 4*time.Second || strings.Contains(text, "not a terminal") ||
				tc.name == "styled summary" && strings.Contains(text, "\r\r\n") ||
				!strings.Contains(text, "3 skipped, 0 failed") {
				t.Fatalf("code=%d took=%s out=%q", code, took, text)
			}
		})
	}
}

func TestGapStopsWhenTheTerminalDisconnects(t *testing.T) {
	real := isTTY
	e := setup(t)
	isTTY = real
	fake(t, e.bin, "gap", `i=0; while [ $i -lt 4000 ]; do echo "line $i of the skill list" || exit 7; i=$((i+1)); done`)
	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer tty.Close()
	go func() { io.CopyN(io.Discard, ptmx, 1000); ptmx.Close() }()
	cfg := manifest(t, "[[step]]\nlabel = 'Skills'\ncolor = 'A9B4D0'\nskills_provider = 'gap'\ntimeout = '8s'\n")
	start := time.Now()
	code := Run(context.Background(), []string{"--plain", "--config", cfg}, strings.NewReader(""), tty, tty)
	if took := time.Since(start); code != 1 || took > 5*time.Second {
		t.Fatalf("code=%d took=%s", code, took)
	}
}
