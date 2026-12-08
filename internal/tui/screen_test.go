package tui

import (
	"strings"
	"testing"
)

func lines(chunks ...string) string {
	var s screen
	for _, c := range chunks {
		s.Write([]byte(c))
	}
	return strings.Join(s.Lines(), "|")
}

func TestScreen(t *testing.T) {
	cases := []struct {
		name   string
		chunks []string
		want   string
	}{
		{"plain lines", []string{"a\nb\n"}, "a|b"},
		{"partial line shows", []string{"a\nb"}, "a|b"},
		{"carriage return overwrites", []string{" 10%\r 50%\r100%\n"}, "100%"},
		{"crlf is a newline", []string{"a\r\nb\r\n"}, "a|b"},
		{"colour kept", []string{"\x1b[31mred\x1b[0m\n"}, "\x1b[31mred\x1b[0m"},
		{"cursor hide dropped", []string{"a\x1b[?25lb\n"}, "ab"},
		{"cursor up redraws in place", []string{"done\n⠋ a\n⠋ b\n", "\x1b[2K\x1b[1A\x1b[2K\x1b[1A\x1b[2K\x1b[G⠙ a\n⠙ b\n"}, "done|⠙ a|⠙ b"},
		{"spinner frames stay on one line", []string{"x\n⠋ work", "\x1b[2K\x1b[G⠙ work", "\x1b[2K\x1b[G✓ work\n"}, "x|✓ work"},
		{"erase below after cursor up", []string{"a\nb\nc\n\x1b[2F\x1b[Jz\n"}, "a|z"},
		{"previous line", []string{"a\nb\x1b[1Fc\n"}, "c|b"},
		{"save and restore", []string{"a\n\x1b7one\ntwo\n\x1b8\x1b[Jdone\n"}, "a|done"},
		{"erase line clears", []string{"old\x1b[2Knew\n"}, "new"},
		{"escape split across chunks", []string{"x\x1b[3", "1my\n"}, "x\x1b[31my"},
		{"utf8 split across chunks", []string{"\xe2\x9c", "\x93\n"}, "\u2713"},
		{"osc title dropped", []string{"\x1b]0;title\x07ok\n"}, "ok"},
		{"backspace", []string{"ab\bc\n"}, "ac"},
		{"cursor up keeps column zero", []string{"a\nstatus\n\x1b[1A\x1b[Jdone\n"}, "a|done"},
		{"save mid line restores column", []string{"ab\x1b7cd\x1b8X\n"}, "abX"},
		{"cursor down stops at the last line", []string{"a\nb\x1b[999999999Bc\n"}, "a|b|c"},
		{"column set", []string{"abcdef\x1b[3GX\n"}, "abX"},
		{"colour does not count as width", []string{"\x1b[31mabcd\x1b[0m\x1b[3GX\n"}, "\x1b[31mabX"},
	}
	for _, c := range cases {
		if got := lines(c.chunks...); got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
}

func TestScreenWrappedRedraw(t *testing.T) {
	s := screen{cols: 4}
	s.Write([]byte("keep\nabcdefgh\n\x1b[2A\x1b[Jnew\n"))
	if got := strings.Join(s.Lines(), "|"); got != "keep|new" {
		t.Fatalf("got %q", got)
	}
}

func TestScreenLongLineIsLinear(t *testing.T) {
	var s screen
	chunk := []byte(strings.Repeat("x", 1024))
	for range 4096 {
		s.Write(chunk)
	}
	if got := len(s.Lines()[0]); got != 4096*1024 {
		t.Fatalf("len=%d", got)
	}
}

func TestScreenCapsLines(t *testing.T) {
	var s screen
	for range maxLines + 10 {
		s.Write([]byte("x\n"))
	}
	if n := len(s.Lines()); n != maxLines {
		t.Fatalf("lines=%d", n)
	}
}
