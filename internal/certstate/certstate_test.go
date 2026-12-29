package certstate_test

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umpty/swaplive/internal/certstate"
)

const site = "shop.example.com"

func TestAFailureSetsAGrowingPauseThatSurvivesARestart(t *testing.T) { //nolint:cyclop // a test that walks one flow step by step
	t.Parallel()

	path := filepath.Join(t.TempDir(), "certs.json")
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	book := certstate.Open(path, clock)

	if ok, _ := book.Allowed(site); !ok {
		t.Fatal("a name never tried is refused")
	}

	for i, want := range []time.Duration{15 * time.Minute, 30 * time.Minute, time.Hour} {
		if err := book.Failed(site, "dns problem"); err != nil {
			t.Fatal(err)
		}

		if ok, next := book.Allowed(site); ok || next.Sub(now) != want {
			t.Errorf("failure %d: allowed %v, pause %v, want %v", i+1, ok, next.Sub(now), want)
		}
	}

	reopened := certstate.Open(path, func() time.Time { return now.Add(30 * time.Minute) })
	if ok, _ := reopened.Allowed(site); ok {
		t.Error("after a restart the pause is forgotten")
	}

	later := certstate.Open(path, func() time.Time { return now.Add(61 * time.Minute) })
	if ok, _ := later.Allowed(site); !ok {
		t.Error("the pause does not end")
	}

	entry, _ := later.Entry(site)
	if entry.OK || entry.Failures != 3 || !strings.Contains(entry.Reason, "dns") {
		t.Errorf("entry = %+v", entry)
	}

	if err := later.Obtained(site); err != nil {
		t.Fatal(err)
	}

	if entry, _ := later.Entry(site); !entry.OK || entry.Failures != 0 {
		t.Errorf("after success: %+v", entry)
	}
}

func TestThePauseNeverPassesADay(t *testing.T) {
	t.Parallel()

	now := time.Now()
	book := certstate.Open(filepath.Join(t.TempDir(), "c.json"), func() time.Time { return now })

	for range 20 {
		if err := book.Failed(site, strings.Repeat("x", 1000)); err != nil {
			t.Fatal(err)
		}
	}

	entry, _ := book.Entry(site)
	if entry.Next.Sub(now) > 24*time.Hour || len(entry.Reason) > 300 {
		t.Errorf("pause %v, reason %d bytes", entry.Next.Sub(now), len(entry.Reason))
	}
}
