package ignore_test

import (
	"errors"
	"testing"

	"github.com/umpty/swaplive/internal/ignore"
)

func TestIgnoreDropsErrorsAndKeepsValues(t *testing.T) {
	t.Parallel()

	ignore.Err(errors.New("nobody wants to hear about this")) //nolint:err113 // a throwaway error

	if got := ignore.Val(7, errors.New("nor this")); got != 7 { //nolint:err113 // a throwaway error
		t.Errorf("Val = %d", got)
	}
}
