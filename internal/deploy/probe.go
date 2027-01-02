package deploy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"syscall"
	"time"

	"github.com/umpty/swaplive/internal/ignore"
)

const (
	probeEvery   = 150 * time.Millisecond
	probeTimeout = 5 * time.Second
	probeStreak  = 3
	probeBody    = 1 << 20
	exitedLimit  = 2
)

func probe(ctx context.Context, port int, path string, limit time.Duration, active func() bool, own func() (bool, error)) (time.Duration, error) {
	started := time.Now()
	client := &http.Client{
		Timeout:       probeTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	address := "http://127.0.0.1:" + strconv.Itoa(port) + path
	deadline := time.Now().Add(limit)
	good, gone := 0, 0
	last := "no answer yet"

	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return 0, failf("stopped while it was being tried")
		}

		if active() {
			gone = 0
		} else if gone++; gone >= exitedLimit { //nolint:gocritic // the count and the test belong together
			return 0, failf("it stopped by itself before it answered (last try: %s)", last)
		}

		status, err := get(ctx, client, address)
		if why := refused(status, err, own); why == "" {
			if good++; good >= probeStreak { //nolint:gocritic // the count and the test belong together
				return time.Since(started), nil
			}
		} else {
			good = 0
			last = why
		}

		time.Sleep(probeEvery)
	}

	return 0, failf("GET %s did not answer 2xx within %d s (last try: %s)", path, int(limit.Seconds()), last)
}

func describe(status int, err error) string {
	switch {
	case errors.Is(err, syscall.ECONNREFUSED):
		return "nothing listens on the port yet"
	case err != nil:
		return "no answer within " + probeTimeout.String()
	}

	return "status " + strconv.Itoa(status)
}

func get(ctx context.Context, client *http.Client, address string) (int, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, http.NoBody)
	if err != nil {
		return 0, fmt.Errorf("request: %w", err)
	}

	response, err := client.Do(request)
	if err != nil {
		return 0, fmt.Errorf("get: %w", err)
	}

	_ = ignore.Val(io.Copy(io.Discard, io.LimitReader(response.Body, probeBody)))
	ignore.Err(response.Body.Close())

	return response.StatusCode, nil
}

// refused says why an answer does not count, or nothing when it does.
func refused(status int, err error, own func() (bool, error)) string {
	if err != nil || status < 200 || status >= 300 {
		return describe(status, err)
	}

	ours, ownErr := own()
	switch {
	case ownErr != nil:
		return "could not check who listens on the port: " + ownErr.Error()
	case !ours:
		return "another program answers on this port, not the new version"
	}

	return ""
}
