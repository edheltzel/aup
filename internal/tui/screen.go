package tui

import (
	"regexp"
	"strconv"
	"unicode/utf8"
)

const maxLines = 5000

var (
	csiRe = regexp.MustCompile(`^\x1b\[([0-9;?]*)([ -/]*)([@-~])`)
	oscRe = regexp.MustCompile(`^\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
)

type screen struct {
	lines   []string
	row     int
	saved   int
	savedCR bool
	cr      bool
	pending []byte
}

func (s *screen) Write(p []byte) {
	data := append(s.pending, p...)
	s.pending = nil
	for len(data) > 0 {
		switch b := data[0]; {
		case b == 0x1b:
			n, keep, done := escape(data)
			if !done {
				s.pending = append([]byte(nil), data...)
				return
			}
			seq := data[:n]
			data = data[n:]
			switch {
			case keep:
				s.text(string(seq))
			case len(seq) > 2 && seq[1] == '[':
				s.csi(seq)
			case len(seq) == 2 && seq[1] == '7':
				s.save()
			case len(seq) == 2 && seq[1] == '8':
				s.restore()
			}
		case b == '\n':
			s.newline()
			data = data[1:]
		case b == '\r':
			s.cr = true
			data = data[1:]
		case b == '\b':
			line := s.line()
			if _, size := utf8.DecodeLastRuneInString(line); size > 0 {
				s.set(line[:len(line)-size])
			}
			data = data[1:]
		case b == '\t':
			s.text("    ")
			data = data[1:]
		case b < 0x20 || b == 0x7f:
			data = data[1:]
		default:
			r, size := utf8.DecodeRune(data)
			if r == utf8.RuneError && size <= 1 && !utf8.FullRune(data) {
				s.pending = append([]byte(nil), data...)
				return
			}
			s.text(string(data[:size]))
			data = data[size:]
		}
	}
}

func escape(data []byte) (n int, keep, done bool) {
	if len(data) < 2 {
		return 0, false, false
	}
	switch data[1] {
	case '[':
		m := csiRe.Find(data)
		if m == nil {
			if len(data) > 64 {
				return 1, false, true
			}
			return 0, false, false
		}
		return len(m), m[len(m)-1] == 'm', true
	case ']':
		m := oscRe.Find(data)
		if m == nil {
			if len(data) > 512 {
				return 1, false, true
			}
			return 0, false, false
		}
		return len(m), false, true
	default:
		return 2, false, true
	}
}

func (s *screen) csi(seq []byte) {
	final := seq[len(seq)-1]
	param := string(seq[2 : len(seq)-1])
	n, err := strconv.Atoi(param)
	if err != nil || n < 1 {
		n = 1
	}
	switch final {
	case 'K':
		s.set("")
		s.cr = false
	case 'A':
		s.move(-n)
	case 'B':
		s.move(n)
	case 'F':
		s.move(-n)
		s.cr = true
	case 'E':
		s.move(n)
		s.cr = true
	case 'G':
		if n == 1 {
			s.cr = true
		}
	case 'J':
		if param == "" || param == "0" {
			if s.row < len(s.lines) {
				s.lines = s.lines[:s.row+1]
			}
			if s.cr {
				s.set("")
				s.cr = false
			}
		}
	case 's':
		s.save()
	case 'u':
		s.restore()
	}
}

func (s *screen) save() {
	s.saved = s.row
	s.savedCR = s.cr || s.line() == ""
}

func (s *screen) restore() {
	s.move(s.saved - s.row)
	s.cr = s.savedCR
}

func (s *screen) move(d int) {
	s.row = max(0, s.row+d)
}

func (s *screen) line() string {
	if s.row < len(s.lines) {
		return s.lines[s.row]
	}
	return ""
}

func (s *screen) set(t string) {
	for len(s.lines) <= s.row {
		s.lines = append(s.lines, "")
	}
	s.lines[s.row] = t
}

func (s *screen) text(t string) {
	if s.cr {
		s.cr = false
		s.set(t)
		return
	}
	s.set(s.line() + t)
}

func (s *screen) newline() {
	s.cr = false
	s.set(s.line())
	s.row++
	if over := len(s.lines) - maxLines; over > 0 {
		s.lines = s.lines[over:]
		s.row = max(0, s.row-over)
		s.saved = max(0, s.saved-over)
	}
}

func (s *screen) Lines() []string {
	if n := len(s.lines); n > 0 && s.row == n-1 && s.lines[n-1] == "" {
		return s.lines[:n-1]
	}
	return s.lines
}
