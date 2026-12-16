package plain

import (
	"bytes"
	"strings"
	"testing"

	"github.com/edheltzel/aup/internal/config"
	"github.com/edheltzel/aup/internal/runner"
)

func TestStripperHandlesSplitAndCharsetEscapes(t *testing.T) {
	var log bytes.Buffer
	s := &Stripper{W: &log}
	for _, chunk := range []string{"a\x1b[3", "1mred\x1b[0m", "\x1b(Bplain\x1b[m", "\x1b]0;ti", "tle\x1b", "\\end"} {
		if n, err := s.Write([]byte(chunk)); err != nil || n != len(chunk) {
			t.Fatalf("write %q: n=%d err=%v", chunk, n, err)
		}
	}
	if got := log.String(); got != "aredplainend" {
		t.Fatalf("log=%q", got)
	}
	if strings.Contains(log.String(), "\x1b") {
		t.Fatalf("log has escape codes: %q", log.String())
	}
}

func TestLogKeepsFailureAfterTerminalControls(t *testing.T) {
	var log bytes.Buffer
	s := &Stripper{W: &log}
	for _, part := range []string{"\x1b[38:2::255:0:0mdenied\x1b[0m\n", "\x1b[", "\nTool update failed (exit 3).\n"} {
		if _, err := s.Write([]byte(part)); err != nil {
			t.Fatal(err)
		}
	}
	if got := log.String(); !strings.Contains(got, "denied") || !strings.Contains(got, "Tool update failed") || strings.Contains(got, "\x1b") {
		t.Fatalf("log lost the failure: %q", got)
	}
}

func TestReportKeepsVersionBold(t *testing.T) {
	var out bytes.Buffer
	p := &Printer{Out: &out, Color: true}
	plan := runner.Plan{Tasks: []runner.Task{{Step: config.Step{Label: "Good", Color: "5BA8FF"}}}, Missing: []config.Step{{Label: "Gone"}}}
	p.Finish(plan, runner.Summary{Done: 1, Results: []runner.Result{{Before: "1.0.0", After: "1.0.0"}}}, 0, false)
	got := out.String()
	for _, want := range []string{"\x1b[33m–", "\x1b[38;2;91;168;255mGood", "\x1b[97mv1.0.0", "\x1b[90m·", "Gone"} {
		if !strings.Contains(got, want) {
			t.Fatalf("%q missing from %q", want, got)
		}
	}
	if strings.Contains(got, "\x1b[7m") {
		t.Fatalf("version uses a reversed background: %q", got)
	}
}
