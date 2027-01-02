package deploy_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/umpty/swaplive/internal/ignore"
	"github.com/umpty/swaplive/internal/runner"
	"github.com/umpty/swaplive/internal/runner/runnertest"
	"github.com/umpty/swaplive/internal/state"
)

var errMute = errors.New("the system does not answer")

// supervised is a system that starts a unit again that ended by itself. The test says when.
type supervised struct {
	*runnertest.Local

	mu   sync.Mutex
	jobs map[string]runner.Job
	mute bool
}

func newSupervised(t *testing.T) (*world, *supervised) {
	t.Helper()

	w := newWorld(t)
	s := &supervised{Local: w.run, jobs: map[string]runner.Job{}}
	w.engine.Run = s

	return w, s
}

func (s *supervised) Start(ctx context.Context, job runner.Job) error { //nolint:gocritic // the signature of the interface
	if err := s.Local.Start(ctx, job); err != nil {
		return err //nolint:wrapcheck // the test wants the error as it is
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.jobs[job.Unit] = job

	return nil
}

func (s *supervised) Stop(ctx context.Context, unit string) error {
	s.mu.Lock()
	delete(s.jobs, unit)
	s.mu.Unlock()

	return s.Local.Stop(ctx, unit) //nolint:wrapcheck // the test wants the error as it is
}

func (s *supervised) job(unit string) (runner.Job, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	job, known := s.jobs[unit]

	return job, known
}

func (s *supervised) silent() bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.mute
}

func (s *supervised) setMute(mute bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.mute = mute
}

func (s *supervised) Active(ctx context.Context, unit string) bool {
	return !s.silent() && s.Local.Active(ctx, unit)
}

func (s *supervised) State(ctx context.Context, unit string) (runner.Condition, error) {
	_, known := s.job(unit)

	switch {
	case s.silent():
		return 0, errMute
	case s.Local.Active(ctx, unit):
		return runner.Up, nil
	case known:
		return runner.Coming, nil
	default:
		return runner.Gone, nil
	}
}

func (s *supervised) Units(ctx context.Context, prefix string) ([]string, error) {
	units, err := s.Local.Units(ctx, prefix)

	s.mu.Lock()
	defer s.mu.Unlock()

	for unit := range s.jobs {
		if strings.HasPrefix(unit, prefix) && !slices.Contains(units, unit) {
			units = append(units, unit)
		}
	}

	return units, err //nolint:wrapcheck // the test wants the error as it is
}

// crash ends the process of a unit and leaves the unit to be started again.
func (s *supervised) crash(unit string) {
	ignore.Err(s.Local.Stop(context.Background(), unit))
}

// again does what the system does after its pause: it starts every unit again that ended.
func (s *supervised) again(t *testing.T) {
	t.Helper()

	s.mu.Lock()
	defer s.mu.Unlock()

	for unit := range s.jobs {
		if s.Local.Active(context.Background(), unit) {
			continue
		}

		ignore.Err(s.Local.Stop(context.Background(), unit))

		if err := s.Local.Start(context.Background(), s.jobs[unit]); err != nil {
			t.Fatalf("start %s again: %v", unit, err)
		}
	}
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()

	for deadline := time.Now().Add(30 * time.Second); !done(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("waited in vain for %s", what)
		}
	}
}

func (w *world) live() state.Instance {
	w.t.Helper()

	return ignore.Val(w.store.App("shop")).Live
}

func (w *world) listening(s *supervised) {
	w.t.Helper()

	live := w.live()
	waitFor(w.t, "the application", func() bool { return ignore.Val(s.Listens(context.Background(), live.Unit, live.Port)) })
}

func (w *world) oneUnit(s *supervised) {
	w.t.Helper()

	if units := ignore.Val(s.Units(context.Background(), "swaplive-shop.")); len(units) != 1 || units[0] != w.live().Unit {
		w.t.Errorf("units of shop = %v, want only %s", units, w.live().Unit)
	}
}

func (w *world) down() {
	w.t.Helper()

	if code, _ := w.get(shopHost, "/"); code != http.StatusServiceUnavailable {
		w.t.Errorf("a release that is down answers %d, not 503", code)
	}
}

func (w *world) pushed(s *supervised, version string) {
	w.t.Helper()

	if _, err := w.push(runnertest.Commit(version, good), "abcdefg"); err != nil {
		w.t.Fatal(err)
	}

	w.listening(s)
}

// blocked is a request whose answer is not taken, so it stays in flight until the returned function lets it go.
type blocked struct {
	*httptest.ResponseRecorder

	reached chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *blocked) Write(p []byte) (int, error) {
	b.once.Do(func() { close(b.reached) })
	<-b.release

	return b.ResponseRecorder.Write(p) //nolint:wrapcheck // the test wants the error as it is
}

func (w *world) hold(ctx context.Context) func() {
	w.t.Helper()

	answer := &blocked{ResponseRecorder: httptest.NewRecorder(), reached: make(chan struct{}), release: make(chan struct{})}
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/", http.NoBody)
	request.Host = shopHost

	var wg sync.WaitGroup

	wg.Go(func() { w.router.ServeHTTP(answer, request) })
	<-answer.reached

	return func() {
		close(answer.release)
		wg.Wait()
	}
}

func TestAUnitThatTheSystemStartsAgainIsNotStartedASecondTime(t *testing.T) {
	t.Parallel()

	w, s := newSupervised(t)
	w.pushed(s, "v1")
	first := w.live()

	s.crash(first.Unit)
	w.engine.Revive(context.Background())
	w.down()
	w.oneUnit(s)

	s.again(t)
	w.listening(s)
	w.engine.Revive(context.Background())
	w.serves("v1")
	w.oneUnit(s)

	if w.live() != first {
		t.Errorf("the release was moved from %v to %v", first, w.live())
	}
}

func TestTheSiteComesBackWhenWhatTheApplicationNeedsReturns(t *testing.T) {
	t.Parallel()

	w, s := newSupervised(t)
	w.pushed(s, "v1")
	mode := filepath.Join(w.store.SrcDir("shop", w.live().N), "mode.txt")
	ignore.Err(os.WriteFile(mode, []byte("exit\n"), 0o600))
	s.crash(w.live().Unit)

	for range 3 {
		w.engine.Revive(context.Background())
		w.down()
		s.again(t)
		waitFor(t, "the application to end", func() bool { return !s.Local.Active(context.Background(), w.live().Unit) })
	}

	ignore.Err(os.WriteFile(mode, []byte(good+"\n"), 0o600))
	s.again(t)
	w.listening(s)
	w.engine.Revive(context.Background())
	w.serves("v1")
	w.oneUnit(s)
}

func TestNothingChangesWhileTheSystemDoesNotAnswer(t *testing.T) {
	t.Parallel()

	w, s := newSupervised(t)
	w.pushed(s, "v1")

	s.setMute(true)
	w.engine.Revive(context.Background())
	w.engine.Reconcile(context.Background())
	w.serves("v1")
	s.setMute(false)
	w.oneUnit(s)
}

func TestAStartLeavesAUnitAloneThatTheSystemStartsAgain(t *testing.T) {
	t.Parallel()

	w, s := newSupervised(t)
	w.pushed(s, "v1")
	first := w.live()

	s.crash(first.Unit)
	w.router.Switch("shop", 0)
	w.engine.Reconcile(context.Background())
	w.oneUnit(s)

	s.again(t)
	w.listening(s)
	w.engine.Revive(context.Background())
	w.serves("v1")
	w.oneUnit(s)
}

func TestAReleaseWhosePortAnotherProgramTookGetsAnotherOne(t *testing.T) {
	t.Parallel()

	w, s := newSupervised(t)
	w.pushed(s, "v1")
	first := w.live()
	s.crash(first.Unit)

	other, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(first.Port)))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { ignore.Err(other.Close()) })

	w.engine.Revive(context.Background())
	w.serves("v1")
	w.oneUnit(s)

	if w.live().Port == first.Port {
		t.Error("the release stays on a port that another program has")
	}
}

func TestACrashedReleaseAnswersAgainWhileAPushIsRunning(t *testing.T) {
	t.Parallel()

	w, s := newSupervised(t)
	w.pushed(s, "v1")

	gate := filepath.Join(t.TempDir(), "gate")
	done := make(chan error, 1)

	go func() {
		_, err := w.push(runnertest.Commit("v2", good, `build = "while [ ! -f `+gate+` ]; do sleep 0.05; done"`), "bcdefgh")
		done <- err
	}()

	defer func() {
		ignore.Err(os.WriteFile(gate, nil, 0o600))

		if err := <-done; err != nil {
			t.Error(err)
		}
	}()

	waitFor(t, "the build", func() bool { return len(ignore.Val(w.store.Releases("shop"))) > 1 })

	s.crash(w.live().Unit)
	w.engine.Revive(context.Background())
	s.again(t)
	w.listening(s)
	w.engine.Revive(context.Background())
	w.serves("v1")
}

func TestAfterTheOldProcessHasLeftWhatItLeftRunningIsEnded(t *testing.T) {
	t.Parallel()

	w, s := newSupervised(t)
	w.pushed(s, "v1")

	left := runner.Job{Unit: "swaplive-shop.0-1", Dir: t.TempDir(), Command: sleeper}
	if err := s.Start(context.Background(), left); err != nil {
		t.Fatal(err)
	}

	there := true
	w.engine.Heir = func() bool { return there }
	w.engine.Reconcile(context.Background())
	w.engine.Revive(context.Background())

	if !s.Local.Active(context.Background(), left.Unit) {
		t.Fatal("a release that the old process was still finishing was stopped")
	}

	there = false
	w.engine.Revive(context.Background())
	w.oneUnit(s)
	w.serves("v1")
}

func TestAReleaseThatIsStillFinishingIsNotTakenForALeftOver(t *testing.T) {
	t.Parallel()

	w, s := newSupervised(t)
	w.pushed(s, "v1")
	w.engine.Heir = func() bool { return false }
	old := w.live()

	// A request that does not end keeps the old release draining.
	ctx, cancel := context.WithCancel(context.Background())
	release := w.hold(ctx)

	w.pushed(s, "v2")
	w.engine.Revive(context.Background())

	if !s.Local.Active(context.Background(), old.Unit) {
		t.Error("the old release was stopped before its requests were done")
	}

	cancel()
	release()
	w.engine.Wait()
	w.oneUnit(s)
}
