package tui

import (
	"io"
	"strings"
	"sync"

	"github.com/charmbracelet/x/ansi"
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
	_, err := io.WriteString(console, t.history.String())
	t.history.Reset()
	t.console = console
	return err
}
