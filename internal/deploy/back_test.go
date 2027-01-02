package deploy_test

import (
	"context"
	"testing"

	"github.com/umpty/swaplive/internal/ignore"
	"github.com/umpty/swaplive/internal/runner/runnertest"
)

func TestGoingBackNeverDeletesAReleaseBecauseAnOlderOneKeptFewer(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.engine.Keep = 2

	if _, err := w.push(runnertest.Commit("v1", good), "abcdefg"); err != nil {
		t.Fatal(err)
	}

	for _, version := range []string{"v2", "v3", "v4"} {
		if _, err := w.push(runnertest.Commit(version, good, "keep = 10"), "abcdefg"); err != nil {
			t.Fatal(err)
		}
	}

	if err := w.engine.Back(context.Background(), "shop", 1, false, "swaplive", &recorder{}); err != nil {
		t.Fatal(err)
	}

	if got := len(ignore.Val(w.store.Releases("shop"))); got != 4 {
		t.Errorf("%d releases after going back, want all 4", got)
	}
}
