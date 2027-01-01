// Package interpolation contains the default-value syntax shared by the
// configuration loader and the buildfab library.
package interpolation

import "strings"

// Literal removes one matching pair of delimiters. YAML block scalars keep
// the backslashes in the \"value\" form used inside quoted shell commands.
func Literal(value string) string {
	for _, quote := range []string{`"`, `'`, `\"`} {
		if inner, ok := strings.CutPrefix(value, quote); ok {
			if inner, ok := strings.CutSuffix(inner, quote); ok {
				return inner
			}
		}
	}
	return value
}
