package tui

import (
	"io"

	"charm.land/cvt"
	uv "github.com/charmbracelet/ultraviolet"
)

const maxLines = 5000

type screen struct {
	rows, cols int
	term       *cvt.Emulator
	history    []string
}

func (s *screen) Write(p []byte) {
	if s.term == nil {
		s.term = cvt.NewEmulator(orDefault(s.cols, 80), orDefault(s.rows, 24))
		s.term.SetScrollbackSize(maxLines)
		go io.Copy(io.Discard, s.term)
	}
	_, _ = s.term.Write(p)
	sb := s.term.Scrollback()
	for _, line := range sb.Lines() {
		s.history = append(s.history, trim(line).Render())
	}
	sb.Clear()
	if over := len(s.history) - maxLines; over > 0 {
		s.history = s.history[over:]
	}
}

func orDefault(v, def int) int {
	if v > 0 {
		return v
	}
	return def
}

func (s *screen) Lines() []string {
	if s.term == nil {
		return s.history
	}
	b := s.term.Bounds()
	var rows []string
	last := -1
	for y := b.Min.Y; y < b.Max.Y; y++ {
		line := make(uv.Line, b.Dx())
		for x := range line {
			if c := s.term.CellAt(x, y); c != nil {
				line[x] = *c
			}
		}
		line = trim(line)
		if len(line) > 0 {
			last = len(rows)
		}
		rows = append(rows, line.Render())
	}
	out := make([]string, 0, len(s.history)+last+1)
	out = append(out, s.history...)
	return append(out, rows[:last+1]...)
}

func trim(line uv.Line) uv.Line {
	n := len(line)
	for n > 0 && blank(&line[n-1]) {
		n--
	}
	return line[:n]
}

func blank(c *uv.Cell) bool {
	return c.IsZero() || (c.Content == " " || c.Content == "") && c.Style.IsZero() && c.Link.IsZero()
}
