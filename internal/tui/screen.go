package tui

import (
	"regexp"
	"strconv"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
)

const maxLines = 5000

var (
	csiRe = regexp.MustCompile(`^\x1b\[([0-9;?]*)([ -/]*)([@-~])`)
	oscRe = regexp.MustCompile(`^\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
)

type screen struct {
	lines    [][]byte
	row, col int
	savedRow int
	savedCol int
	cols     int
	view     []string
	clean    int
	pending  []byte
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
				s.text(seq)
			case len(seq) > 2 && seq[1] == '[':
				s.csi(seq)
			case len(seq) == 2 && seq[1] == '7':
				s.savedRow, s.savedCol = s.row, s.col
			case len(seq) == 2 && seq[1] == '8':
				s.row, s.col = min(s.savedRow, len(s.lines)), s.savedCol
			}
		case b == '\n':
			s.newline()
			data = data[1:]
		case b == '\r':
			s.col = 0
			data = data[1:]
		case b == '\b':
			line := s.line()
			if _, size := utf8.DecodeLastRune(line[:min(s.col, len(line))]); size > 0 {
				s.col = min(s.col, len(line)) - size
			}
			data = data[1:]
		case b == '\t':
			s.text([]byte("    "))
			data = data[1:]
		case b < 0x20 || b == 0x7f:
			data = data[1:]
		default:
			n := 1
			for n < len(data) && data[n] >= 0x20 && data[n] != 0x7f && data[n] != 0x1b {
				n++
			}
			if n == len(data) {
				start := n - 1
				for start > 0 && n-start < utf8.UTFMax && !utf8.RuneStart(data[start]) {
					start--
				}
				if !utf8.FullRune(data[start:n]) {
					s.text(data[:start])
					s.pending = append([]byte(nil), data[start:]...)
					return
				}
			}
			s.text(data[:n])
			data = data[n:]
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
	param := string(seq[2 : len(seq)-1])
	n, err := strconv.Atoi(param)
	if err != nil || n < 1 {
		n = 1
	}
	switch seq[len(seq)-1] {
	case 'K':
		if s.row < len(s.lines) {
			line := s.lines[s.row]
			if param == "" || param == "0" {
				line = line[:min(s.col, len(line))]
			} else {
				line = line[:0]
			}
			s.put(line)
		}
	case 'A':
		s.up(n)
	case 'B':
		s.down(n)
	case 'F':
		s.up(n)
		s.col = 0
	case 'E':
		s.down(n)
		s.col = 0
	case 'G':
		s.col = offset(s.line(), n-1)
	case 'J':
		if (param == "" || param == "0") && s.row < len(s.lines) {
			s.lines = s.lines[:s.row+1]
			s.put(s.lines[s.row][:min(s.col, len(s.lines[s.row]))])
		}
	case 's':
		s.savedRow, s.savedCol = s.row, s.col
	case 'u':
		s.row, s.col = min(s.savedRow, len(s.lines)), s.savedCol
	}
}

func (s *screen) rows(line []byte) int {
	if s.cols <= 0 {
		return 1
	}
	return max(1, (ansi.StringWidth(string(line))+s.cols-1)/s.cols)
}

func (s *screen) cursor() (sub, x int) {
	line := s.line()
	w := ansi.StringWidth(string(line[:min(s.col, len(line))]))
	if s.cols <= 0 {
		return 0, w
	}
	sub, x = w/s.cols, w%s.cols
	if sub > 0 && x == 0 && s.col >= len(line) {
		sub, x = sub-1, s.cols
	}
	return sub, x
}

func (s *screen) land(sub, x int) {
	s.col = offset(s.line(), sub*max(s.cols, 0)+x)
}

func (s *screen) up(n int) {
	sub, x := s.cursor()
	for n > sub {
		if s.row == 0 {
			s.land(0, x)
			return
		}
		n -= sub + 1
		s.row--
		sub = s.rows(s.lines[s.row]) - 1
	}
	s.land(sub-n, x)
}

func (s *screen) down(n int) {
	sub, x := s.cursor()
	for s.row < len(s.lines) {
		last := s.rows(s.lines[s.row]) - 1
		if sub+n <= last {
			s.land(sub+n, x)
			return
		}
		n -= last - sub + 1
		s.row++
		sub = 0
		if n == 0 {
			break
		}
	}
	s.land(0, x)
}

func offset(line []byte, width int) int {
	var state byte
	at, w := 0, 0
	for at < len(line) && w < width {
		_, cw, n, next := ansi.DecodeSequence(line[at:], state, nil)
		if cw > 0 && w+cw > width {
			break
		}
		at, w, state = at+n, w+cw, next
	}
	return at
}

func (s *screen) line() []byte {
	if s.row < len(s.lines) {
		return s.lines[s.row]
	}
	return nil
}

func (s *screen) put(line []byte) {
	for len(s.lines) <= s.row {
		s.lines = append(s.lines, nil)
	}
	s.lines[s.row] = line
	s.clean = min(s.clean, s.row)
}

func (s *screen) text(t []byte) {
	line := s.line()
	line = append(line[:min(s.col, len(line))], t...)
	s.put(line)
	s.col = len(line)
}

func (s *screen) newline() {
	s.put(s.line())
	s.row++
	s.col = 0
	if over := len(s.lines) - maxLines; over > 0 {
		s.lines = s.lines[over:]
		s.view = s.view[min(over, len(s.view)):]
		s.clean = max(0, s.clean-over)
		s.row = max(0, s.row-over)
		s.savedRow = max(0, s.savedRow-over)
	}
}

func (s *screen) Lines() []string {
	s.view = s.view[:min(s.clean, len(s.view), len(s.lines))]
	for i := len(s.view); i < len(s.lines); i++ {
		s.view = append(s.view, string(s.lines[i]))
	}
	s.clean = len(s.lines)
	return s.view
}
