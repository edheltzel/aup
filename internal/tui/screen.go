package tui

import (
	"io"

	"charm.land/cvt"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

const maxLines = 5000

type screen struct {
	head    []string
	term    *cvt.Emulator
	history []string
	view    []string
	stale   bool
}

func (s *screen) Write(p []byte, rows, cols int) {
	if s.term == nil {
		s.term = cvt.NewEmulator(orDefault(cols, 80), orDefault(rows, 24))
		s.term.SetScrollbackSize(maxLines)
		_, _ = s.term.Write([]byte(ansi.ResetModeAutoWrap))
		go io.Copy(io.Discard, s.term)
	}
	_, _ = s.term.Write(p)
	sb := s.term.Scrollback()
	if sb.Len() == 0 {
		return
	}
	for _, line := range sb.Lines() {
		s.history = append(s.history, trim(line).Render())
	}
	sb.Clear()
	if over := len(s.history) - maxLines; over > 0 {
		s.history = s.history[over:]
	}
	s.stale = true
}

func (s *screen) Close() {
	if s.term != nil {
		_ = s.term.Close()
	}
}

func orDefault(v, def int) int {
	if v > 0 {
		return v
	}
	return def
}

func (s *screen) Lines() []string {
	prefix := len(s.head) + len(s.history)
	if s.stale || len(s.view) < prefix {
		s.view = append(append(s.view[:0], s.head...), s.history...)
		s.stale = false
	}
	s.view = s.view[:prefix]
	if s.term == nil {
		return s.view
	}
	b := s.term.Bounds()
	last := s.term.CursorPosition().Y - 1
	for y := b.Min.Y; y < b.Max.Y; y++ {
		line := make(uv.Line, b.Dx())
		for x := range line {
			if c := s.term.CellAt(x, y); c != nil {
				line[x] = *c
			}
		}
		line = trim(line)
		if len(line) > 0 {
			last = max(last, y-b.Min.Y)
		}
		s.view = append(s.view, line.Render())
	}
	s.view = s.view[:prefix+min(last+1, b.Dy())]
	return s.view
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
