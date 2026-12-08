package tui

import (
	"strconv"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func lines(cols int, chunks ...string) string {
	var s screen
	for _, c := range chunks {
		s.Write([]byte(c), 6, cols)
	}
	return ansi.Strip(strings.Join(s.Lines(), "|"))
}

func TestScreen(t *testing.T) {
	cases := []struct {
		name   string
		cols   int
		chunks []string
		want   string
	}{
		{"plain lines", 20, []string{"a\r\nb\r\n"}, "a|b"},
		{"partial line shows", 20, []string{"a\r\nb"}, "a|b"},
		{"carriage return overwrites", 20, []string{" 10%\r 50%\r100%\r\n"}, "100%"},
		{"cursor hide dropped", 20, []string{"a\x1b[?25lb\r\n"}, "ab"},
		{"erase line clears", 20, []string{"old\x1b[2K\rnew\r\n"}, "new"},
		{"escape split across chunks", 20, []string{"x\x1b[3", "1my\r\n"}, "xy"},
		{"utf8 split across chunks", 20, []string{"\xe2\x9c", "\x93\r\n"}, "\u2713"},
		{"osc title dropped", 20, []string{"\x1b]0;title\x07ok\r\n"}, "ok"},
		{"backspace", 20, []string{"ab\bc\r\n"}, "ac"},
		{"cursor up redraws in place", 20, []string{"done\r\n\u280b a\r\n\u280b b\r\n", "\x1b[2A\x1b[J\u2819 a\r\n\u2819 b\r\n"}, "done|\u2819 a|\u2819 b"},
		{"spinner frames stay on one line", 20, []string{"x\r\n\u280b work", "\x1b[2K\x1b[G\u2819 work", "\x1b[2K\x1b[G\u2713 work\r\n"}, "x|\u2713 work"},
		{"cleared status line is hidden", 20, []string{"log\r\nstatus", "\x1b[2K\r"}, "log"},
		{"completed blank line is kept", 20, []string{"heading\r\n\r\n"}, "heading|"},
		{"long status line is cut, not wrapped", 4, []string{"keep\r\nabcdefgh\r\n", "\x1b[1A\x1b[Jnew\r\n"}, "keep|new"},
		{"wide character is cut, not wrapped", 4, []string{"keep\r\nabc\u754cdef\r\n", "\x1b[1A\x1b[Jnew\r\n"}, "keep|new"},
		{"huge cursor down stays on screen", 20, []string{"a\r\nb\x1b[999999999Bc\r\n"}, "a|b|||| c"},
	}
	for _, c := range cases {
		if got := lines(c.cols, c.chunks...); got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
}

func TestScreenLongStatusLineRedrawsInPlace(t *testing.T) {
	var s screen
	s.Write([]byte("log\r\n"), 6, 20)
	for i := range 10 {
		s.Write([]byte("\r\x1b[K"+strconv.Itoa(i)+" Resolving main on https://github.com/org/repo.git"), 6, 20)
	}
	if len(s.history) != 0 {
		t.Fatalf("status redraw pushed %d lines into history", len(s.history))
	}
	if got := ansi.Strip(strings.Join(s.Lines(), "|")); got != "log|9 Resolving main ont" {
		t.Fatalf("got %q", got)
	}
}

func TestScreenKeepsColour(t *testing.T) {
	var s screen
	s.Write([]byte("\x1b[31mred\x1b[0m\r\n"), 4, 20)
	if got := strings.Join(s.Lines(), ""); !strings.Contains(got, "31m") || ansi.Strip(got) != "red" {
		t.Fatalf("got %q", got)
	}
}

func TestScreenKeepsTextScrolledAway(t *testing.T) {
	var s screen
	for i := range 10 {
		s.Write([]byte(strings.Repeat("x", i+1)+"\r\n"), 3, 20)
	}
	got := s.Lines()
	if len(got) != 10 || got[0] != "x" || ansi.Strip(got[9]) != strings.Repeat("x", 10) {
		t.Fatalf("got %q", got)
	}
}

func TestScreenCapsLinesKeepingTheNewest(t *testing.T) {
	var s screen
	total := maxLines + 50
	for i := range total {
		s.Write([]byte(strconv.Itoa(i)+"\r\n"), 4, 20)
	}
	got := s.Lines()
	if len(got) < maxLines || len(got) > maxLines+4 {
		t.Fatalf("lines=%d", len(got))
	}
	first, _ := strconv.Atoi(ansi.Strip(got[0]))
	for i, l := range got {
		if ansi.Strip(l) != strconv.Itoa(first+i) {
			t.Fatalf("line %d = %q want %d", i, l, first+i)
		}
	}
	if ansi.Strip(got[len(got)-1]) != strconv.Itoa(total-1) {
		t.Fatalf("last=%q", got[len(got)-1])
	}
}

func TestScreenRedrawDoesNotTouchHistory(t *testing.T) {
	var s screen
	for i := range 20 {
		s.Write([]byte(strconv.Itoa(i)+"\r\n"), 4, 20)
	}
	before := s.Lines()
	s.Write([]byte("\x1b[2K\rspin"), 4, 20)
	after := s.Lines()
	if &before[0] != &after[0] || ansi.Strip(after[len(after)-1]) != "spin" {
		t.Fatalf("history rebuilt or redraw missing: %q", after)
	}
}

func TestScreenHeadStaysAboveOutput(t *testing.T) {
	s := screen{head: []string{"warn", ""}}
	if got := strings.Join(s.Lines(), "|"); got != "warn|" {
		t.Fatalf("before output: %q", got)
	}
	s.Write([]byte("a\r\nb"), 4, 20)
	if got := ansi.Strip(strings.Join(s.Lines(), "|")); got != "warn||a|b" {
		t.Fatalf("got %q", got)
	}
}

func TestScreenCloseTwiceIsSafe(t *testing.T) {
	var s screen
	s.Close()
	s.Write([]byte("x"), 4, 20)
	s.Close()
	s.Close()
}
