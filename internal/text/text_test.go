package text_test

import (
	"strings"
	"testing"

	"github.com/umpty/swaplive/internal/text"
)

func TestCleanWritesControlCodesAsEscapes(t *testing.T) {
	t.Parallel()

	for input, want := range map[string]string{
		"plain\ttext\n":    "plain\ttext\n",
		"red \x1b[31mtext": `red \u{1b}[31mtext`,
		"line\rover":       `line\rover`,
		"bidi \u202e flip": `bidi \u{202e} flip`,
		"zero\u200bwidth":  `zero\u{200b}width`,
		"bad \xff byte":    "bad \uFFFD byte",
		"naïve ünïcode ✓":  "naïve ünïcode ✓",
	} {
		if got := text.Clean(input); got != want {
			t.Errorf("Clean(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestFilterHidesSecretsAndTheirLines(t *testing.T) {
	t.Parallel()

	filter := text.NewFilter([]string{"abc", "s3cret-value", "-----BEGIN KEY-----\nAAAABBBBCCCC\n-----END KEY-----"})

	for input, want := range map[string]string{
		"password is s3cret-value ok": "password is *** ok",
		"abc stays":                   "abc stays",
		"AAAABBBBCCCC":                "***",
		"x\x1b[0m s3cret-value":       `x\u{1b}[0m ***`,
	} {
		if got := filter.Safe(input); got != want {
			t.Errorf("Safe(%q) = %q, want %q", input, got, want)
		}
	}

	if got := text.NewFilter([]string{"s3cret", "s3cret-longer"}).Safe("s3cret-longer"); strings.Contains(got, "longer") {
		t.Errorf("the longer secret left a rest: %q", got)
	}
}
