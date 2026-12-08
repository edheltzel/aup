package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func lines(cols int, chunks ...string) string {
	s := screen{rows: 6, cols: cols}
	for _, c := range chunks {
		s.Write([]byte(c))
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
		{"wrapped status redraws without eating the line above", 4, []string{"keep\r\nabcdefgh\r\n", "\x1b[2A\x1b[Jnew\r\n"}, "keep|new"},
		{"wide character wraps early", 4, []string{"keep\r\nabc\u754cdef\r\n", "\x1b[3A\x1b[Jnew\r\n"}, "keep|new"},
		{"huge cursor down stays on screen", 20, []string{"a\r\nb\x1b[999999999Bc\r\n"}, "a|b|||| c"},
	}
	for _, c := range cases {
		if got := lines(c.cols, c.chunks...); got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
}

func TestScreenKeepsColour(t *testing.T) {
	s := screen{rows: 4, cols: 20}
	s.Write([]byte("\x1b[31mred\x1b[0m\r\n"))
	if got := strings.Join(s.Lines(), ""); !strings.Contains(got, "31m") || ansi.Strip(got) != "red" {
		t.Fatalf("got %q", got)
	}
}

func TestScreenKeepsTextScrolledAway(t *testing.T) {
	s := screen{rows: 3, cols: 20}
	for i := range 10 {
		s.Write([]byte(strings.Repeat("x", i+1) + "\r\n"))
	}
	got := s.Lines()
	if len(got) != 10 || got[0] != "x" || ansi.Strip(got[9]) != strings.Repeat("x", 10) {
		t.Fatalf("got %q", got)
	}
}

func TestScreenCapsLines(t *testing.T) {
	s := screen{rows: 4, cols: 20}
	for range maxLines + 10 {
		s.Write([]byte("x\r\n"))
	}
	if n := len(s.Lines()); n > maxLines+4 {
		t.Fatalf("lines=%d", n)
	}
}
