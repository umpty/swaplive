// Package deploy builds, tries and switches releases.
package deploy

import "fmt"

// UserError is a message for the person who pushed.
type UserError struct {
	Msg string
}

func (f *UserError) Error() string { return f.Msg }

func failf(format string, args ...any) error {
	return &UserError{Msg: fmt.Sprintf(format, args...)}
}
