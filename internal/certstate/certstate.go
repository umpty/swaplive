// Package certstate remembers how getting certificates went, so that failures stay few, are shown, and survive a restart.
package certstate

import (
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/umpty/swaplive/internal/ignore"
)

const (
	firstPause = 15 * time.Minute
	longest    = 24 * time.Hour
	filePerm   = 0o600
	maxReason  = 300
)

// Entry is what is known about the certificate of one name.
type Entry struct {
	OK       bool      `json:"ok"`
	Reason   string    `json:"reason,omitempty"`
	Failures int       `json:"failures"`
	Last     time.Time `json:"last"`
	Next     time.Time `json:"next"`
}

// Book is the list of entries, kept in a file.
type Book struct {
	path string
	now  func() time.Time

	mu      sync.Mutex
	entries map[string]Entry
}

// Open reads the file, when there is one.
func Open(path string, now func() time.Time) *Book {
	book := &Book{path: path, now: now, entries: map[string]Entry{}}

	if data, err := os.ReadFile(path); err == nil { //nolint:gosec // the path is built by swaplive
		ignore.Err(json.Unmarshal(data, &book.entries))
	}

	return book
}

// Allowed says whether the authority may be asked for a name now, and when the next try may be.
func (b *Book) Allowed(name string) (bool, time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()

	entry := b.entries[name]

	return !b.now().Before(entry.Next), entry.Next
}

// Failed notes a failure and sets the pause before the next try: 15 minutes, doubling, at most a day.
func (b *Book) Failed(name, reason string) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	entry := b.entries[name]
	if !entry.OK && entry.Failures > 0 && b.now().Before(entry.Next) {
		// the same attempt reports its failure more than once: it counts once
		entry.Reason = reason[:min(len(reason), maxReason)]
		b.entries[name] = entry

		return b.save()
	}

	entry.OK, entry.Failures, entry.Last = false, entry.Failures+1, b.now()

	pause := firstPause
	for range entry.Failures - 1 {
		pause = min(pause*2, longest) //nolint:mnd // doubling
	}

	entry.Next = entry.Last.Add(pause)
	entry.Reason = reason[:min(len(reason), maxReason)]
	b.entries[name] = entry

	return b.save()
}

// Obtained notes that a certificate was got or renewed.
func (b *Book) Obtained(name string) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.entries[name] = Entry{OK: true, Last: b.now()}

	return b.save()
}

// Entry returns what is known about a name.
func (b *Book) Entry(name string) (Entry, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()

	entry, ok := b.entries[name]

	return entry, ok
}

func (b *Book) save() error {
	data, err := json.Marshal(b.entries)
	if err != nil {
		return fmt.Errorf("encode: %w", err)
	}

	if err := os.WriteFile(b.path+".new", data, filePerm); err != nil {
		return fmt.Errorf("write: %w", err)
	}

	if err := os.Rename(b.path+".new", b.path); err != nil {
		return fmt.Errorf("replace: %w", err)
	}

	return nil
}
