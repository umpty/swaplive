package hook_test

import (
	"testing"

	"github.com/umpty/swaplive/internal/hook"
)

func TestTheConnectionOfThePusherIsFoundInTheOutputOfSs(t *testing.T) {
	t.Parallel()

	output := "0 0 [::1]:22 [::1]:48928\n0 0 10.0.0.5:22 203.0.113.9:50000\n"

	for name, test := range map[string]struct {
		fields []string
		want   bool
	}{
		"ipv6 there": {[]string{"::1", "48928", "::1", "22"}, true},
		"ipv4 there": {[]string{"203.0.113.9", "50000", "10.0.0.5", "22"}, true},
		"other port": {[]string{"203.0.113.9", "50001", "10.0.0.5", "22"}, false},
		"gone":       {[]string{"198.51.100.1", "50000", "10.0.0.5", "22"}, false},
		"swapped":    {[]string{"10.0.0.5", "22", "203.0.113.9", "50000"}, false},
	} {
		if got := hook.HasConnection(output, test.fields); got != test.want {
			t.Errorf("%s: %v, want %v", name, got, test.want)
		}
	}

	if hook.HasConnection("", []string{"::1", "1", "::1", "22"}) {
		t.Error("an empty list has no connection")
	}
}
