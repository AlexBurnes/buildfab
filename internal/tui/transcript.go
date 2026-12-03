package tui

import (
	"errors"
	"io"
	"os"
	"strings"
	"sync"

	"github.com/charmbracelet/x/ansi"
	"golang.org/x/term"
)

// A writer shared by stdout and stderr. Replay and switching to live console output
// hold the same lock as Write, so even a mid-build detach has no gaps or duplicates.
type transcript struct {
	mu      sync.Mutex
	history strings.Builder
	parser  *ansi.Parser
	console io.Writer
}

func newTranscript() *transcript {
	t := &transcript{parser: ansi.NewParser()}
	t.parser.SetHandler(ansi.Handler{
		Print: func(r rune) { t.history.WriteRune(r) },
		Execute: func(b byte) {
			if b == '\n' || b == '\t' {
				t.history.WriteByte(b)
			}
		},
	})
	return t
}
func (t *transcript) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.parser.Parse(p)
	if t.console != nil {
		_, err := io.WriteString(t.console, t.history.String())
		t.history.Reset()
		if err != nil {
			return 0, err
		}
	}
	return len(p), nil
}
func (t *transcript) since(pos int) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.history.String()[pos:]
}
func (t *transcript) detach(console io.Writer) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	history := t.history.String()
	// Write the transcript in one pass. On a terminal, bracket the replay so
	// emulators supporting synchronized output can paint just the final frame.
	var err error
	if f, ok := console.(*os.File); ok && len(history) > 0 && term.IsTerminal(int(f.Fd())) {
		_, beginErr := io.WriteString(console, ansi.SetSynchronizedOutputMode)
		_, writeErr := io.WriteString(console, history)
		_, endErr := io.WriteString(console, ansi.ResetSynchronizedOutputMode)
		err = errors.Join(beginErr, writeErr, endErr)
	} else {
		_, err = io.WriteString(console, history)
	}
	t.history.Reset()
	t.console = console
	return err
}
