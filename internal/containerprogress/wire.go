// Package containerprogress carries nested buildfab updates alongside ordinary container logs.
package containerprogress

import (
	"context"
	"crypto/rand"
	"io"
	"strings"

	"github.com/AlexBurnes/buildfab/internal/lineoutput"
)

// Env is set only on the mounted child buildfab invocation.
const Env = "BUILDFAB_PARENT_PROGRESS"

type receiver struct {
	token   string
	consume func(string)
}
type key struct{}

// Listen scopes a stream to one container invocation, including concurrent matrix runs.
func Listen(ctx context.Context, consume func(string)) context.Context {
	return context.WithValue(ctx, key{}, receiver{rand.Text(), consume})
}

// Token is empty for ordinary container commands.
func Token(ctx context.Context) string {
	if r, ok := ctx.Value(key{}).(receiver); ok {
		return r.token
	}
	return ""
}

// Prefix identifies a single JSON record written by the child process.
func Prefix(token string) string { return "\x1ebuildfab-progress-v1/" + token + " " }

// Stderr removes progress records before either the transcript or buffered command result sees them.
// The caller flushes lines after Wait, as it does for the normal output path.
func Stderr(ctx context.Context, log *strings.Builder, lines *lineoutput.Writer) io.Writer {
	r, ok := ctx.Value(key{}).(receiver)
	if !ok {
		return io.MultiWriter(log, lines)
	}
	prefix := Prefix(r.token)
	output := lines.Line
	lines.Line = func(line string) {
		if before, data, found := strings.Cut(line, prefix); found {
			r.consume(data)
			if before == "" {
				return
			}
			line = before // Keep user output that ended without a newline before the frame.
		}
		log.WriteString(line)
		log.WriteByte('\n')
		if output != nil {
			output(line)
		}
	}
	return lines
}
