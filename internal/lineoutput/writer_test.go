package lineoutput

import (
	"reflect"
	"strings"
	"testing"
)

func TestLongAndUnterminatedLines(t *testing.T) {
	long := strings.Repeat("x", 130000)
	var lines []string
	w := Writer{Line: func(s string) { lines = append(lines, s) }}
	w.Write([]byte(long[:100000]))
	w.Write([]byte(long[100000:] + "\r\n\nlast"))
	w.Flush()
	if !reflect.DeepEqual(lines, []string{long, "", "last"}) {
		t.Fatal("lost output")
	}
}
