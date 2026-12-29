// Package refuse marks a request the rules do not allow, with a message a user can read as it is.
// Any other error of a service is a fault and must not reach the user in its raw form.
package refuse

import "fmt"

// Error is a refused request.
type Error struct{ Message string }

func (e *Error) Error() string { return e.Message }

// Because builds a refusal.
func Because(format string, args ...any) error {
	return &Error{Message: fmt.Sprintf(format, args...)}
}
