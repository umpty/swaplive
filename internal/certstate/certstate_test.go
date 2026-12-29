package certstate_test

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umpty/swaplive/internal/certstate"
	"github.com/umpty/swaplive/internal/ignore"
)

const site = "shop.example.com"

func TestAFailureSetsAGrowingPauseThatSurvivesARestart(t *testing.T) { //nolint:cyclop // a test that walks one flow step by step
	t.Parallel()

	path := filepath.Join(t.TempDir(), "certs.json")
	start := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	now := start
	book := certstate.Open(path, func() time.Time { return now })

	if ok, _ := book.Allowed(site); !ok {
		t.Fatal("a name never tried is refused")
	}

	for i, want := range []time.Duration{15 * time.Minute, 30 * time.Minute, time.Hour} {
		ignore.Err(book.Failed(site, "dns problem"))
		ignore.Err(book.Failed(site, "the same attempt says it again"))

		entry, _ := book.Entry(site)
		if entry.Failures != i+1 || entry.Next.Sub(now) != want {
			t.Errorf("failure %d: counted %d, pause %v, want %v", i+1, entry.Failures, entry.Next.Sub(now), want)
		}

		now = entry.Next
	}

	reopened := certstate.Open(path, func() time.Time { return now.Add(-30 * time.Minute) })
	if ok, _ := reopened.Allowed(site); ok {
		t.Error("after a restart the pause is forgotten")
	}

	later := certstate.Open(path, func() time.Time { return now.Add(time.Second) })
	if ok, _ := later.Allowed(site); !ok {
		t.Error("the pause does not end")
	}

	if entry, _ := later.Entry(site); entry.OK || entry.Failures != 3 || !strings.Contains(entry.Reason, "again") {
		t.Errorf("entry = %+v", entry)
	}

	ignore.Err(later.Obtained(site))

	if entry, _ := later.Entry(site); !entry.OK || entry.Failures != 0 {
		t.Errorf("after success: %+v", entry)
	}
}

func TestThePauseNeverPassesADay(t *testing.T) {
	t.Parallel()

	now := time.Now()
	book := certstate.Open(filepath.Join(t.TempDir(), "c.json"), func() time.Time { return now })

	var entry certstate.Entry

	for range 20 {
		ignore.Err(book.Failed(site, strings.Repeat("x", 1000)))

		entry, _ = book.Entry(site)
		now = entry.Next
	}

	if entry.Next.Sub(entry.Last) > 24*time.Hour || entry.Failures != 20 || len(entry.Reason) > 300 {
		t.Errorf("pause %v, reason %d bytes, failures %d", entry.Next.Sub(entry.Last), len(entry.Reason), entry.Failures)
	}
}
