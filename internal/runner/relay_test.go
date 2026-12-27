package runner

import (
	"bytes"
	"os"
	"testing"
	"time"

	"github.com/charmbracelet/x/term"
	"github.com/creack/pty"
)

// slowTerminal takes 600ms for each 4 KiB, which is one pty read on Linux.
type slowTerminal struct{ bytes.Buffer }

func (w *slowTerminal) Write(p []byte) (int, error) {
	time.Sleep(600 * time.Millisecond * time.Duration(len(p)) / 4096)
	return w.Buffer.Write(p)
}

func TestSlowTerminalLosesNoOutputAfterTheStepEnds(t *testing.T) {
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := term.MakeRaw(slave.Fd()); err != nil {
		t.Fatal(err)
	}
	if master, err = Pollable(master); err != nil {
		t.Fatal(err)
	}
	out, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	got := &slowTerminal{}
	finish := relay(out, master, slave, got)
	want := bytes.Repeat([]byte("0123456789abcdef"), 1250)
	if _, err := slave.Write(want); err != nil {
		t.Fatal(err)
	}
	finish()
	if !bytes.Equal(got.Bytes(), want) {
		t.Fatalf("got %d of %d bytes", got.Len(), len(want))
	}
}
