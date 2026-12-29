// Package text makes strings safe to print: no control codes, no secrets.
package text

import (
	"fmt"
	"io"
	"strings"
	"unicode"

	"github.com/umpty/swaplive/internal/ignore"
)

const (
	mask      = "***"
	minSecret = 4
	minPart   = 8
)

// Clean writes control characters and invisible formatting characters as visible escapes.
func Clean(s string) string {
	var b strings.Builder

	for _, r := range strings.ToValidUTF8(s, "\uFFFD") {
		switch {
		case r == '\n' || r == '\t':
			b.WriteRune(r)
		case r == '\r':
			b.WriteString(`\r`)
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r):
			fmt.Fprintf(&b, `\u{%x}`, r)
		default:
			b.WriteRune(r)
		}
	}

	return b.String()
}

// Filter hides known secret values in everything that passes through it.
type Filter struct {
	secrets []string
}

// NewFilter returns a filter for values. A value is hidden as a whole and, when it has several lines, line by line.
func NewFilter(values []string) *Filter {
	filter := &Filter{}

	for _, value := range values {
		if len(value) >= minSecret {
			filter.secrets = append(filter.secrets, value)
		}

		if strings.Contains(value, "\n") {
			for part := range strings.SplitSeq(value, "\n") {
				if part = strings.TrimSpace(part); len(part) >= minPart {
					filter.secrets = append(filter.secrets, part)
				}
			}
		}
	}

	longestFirst(filter.secrets)

	return filter
}

func longestFirst(values []string) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && len(values[j]) > len(values[j-1]); j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}

// Safe hides secrets and then makes the text printable.
func (f *Filter) Safe(s string) string {
	for _, secret := range f.secrets {
		s = strings.ReplaceAll(s, secret, mask)
	}

	return Clean(s)
}

// Printf writes formatted text to a stream and leaves a failed write to the reader of the stream to notice.
func Printf(w io.Writer, format string, args ...any) {
	_ = ignore.Val(fmt.Fprintf(w, format, args...))
}

// Println writes a line like fmt.Fprintln, without a result to check.
func Println(w io.Writer, args ...any) {
	_ = ignore.Val(fmt.Fprintln(w, args...))
}

// Print writes text like fmt.Fprint, without a result to check.
func Print(w io.Writer, args ...any) {
	_ = ignore.Val(fmt.Fprint(w, args...))
}
