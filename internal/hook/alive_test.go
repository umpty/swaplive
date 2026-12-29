package hook_test

import (
	"testing"

	"github.com/umpty/swaplive/internal/hook"
)

const (
	loop     = "::1"
	serverIP = "10.0.0.5"
	clientIP = "203.0.113.9"
)

func TestTheConnectionOfThePusherIsFoundInTheOutputOfSs(t *testing.T) {
	t.Parallel()

	output := "0 0 [::1]:22 [::1]:48928\n0 0 10.0.0.5:22 203.0.113.9:50000\n"

	for name, test := range map[string]struct {
		fields []string
		want   bool
	}{
		"ipv6 there": {[]string{loop, "48928", loop, "22"}, true},
		"ipv4 there": {[]string{clientIP, "50000", serverIP, "22"}, true},
		"other port": {[]string{clientIP, "50001", serverIP, "22"}, false},
		"gone":       {[]string{"198.51.100.1", "50000", serverIP, "22"}, false},
		"swapped":    {[]string{serverIP, "22", clientIP, "50000"}, false},
	} {
		if got := hook.ConnectionIn(output, test.fields); got != test.want {
			t.Errorf("%s: %v, want %v", name, got, test.want)
		}
	}

	if hook.ConnectionIn("", []string{loop, "1", loop, "22"}) {
		t.Error("an empty list has no connection")
	}
}

func TestWithoutAnSshConnectionTheHookTakesThePusherToBeThere(t *testing.T) {
	t.Parallel()

	if !hook.AliveWithout() {
		t.Error("no SSH_CONNECTION is no reason to stop a push")
	}
}
