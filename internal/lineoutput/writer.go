// Package lineoutput adapts subprocess writes to buildfab's line callbacks.
package lineoutput

import (
	"bytes"
	"strings"
)

// Writer is used by one stream. os/exec drains both streams before Wait returns.
type Writer struct {
	Line    func(string)
	pending bytes.Buffer
}

func (w *Writer) Write(p []byte) (int, error) {
	size := len(p)
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			w.pending.Write(p)
			break
		}
		w.pending.Write(p[:i])
		w.emit()
		p = p[i+1:]
	}
	return size, nil
}

func (w *Writer) emit() {
	if w.Line != nil {
		w.Line(strings.TrimSuffix(w.pending.String(), "\r"))
	}
	w.pending.Reset()
}

// Flush delivers the last line even if the command omitted its final newline.
func (w *Writer) Flush() {
	if w.pending.Len() > 0 {
		w.emit()
	}
}
