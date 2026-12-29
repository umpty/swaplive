// Package ignore marks the few places where a failure is deliberately of no interest, such as cleaning up after an error.
package ignore

// Err drops an error.
func Err(error) {}

// Val keeps a value and drops the error that came with it.
func Val[T any](value T, _ error) T { return value } //nolint:ireturn // a helper for any type
