// Package write holds what a write's outcome is: the four results apply
// reports for each operation (ADR-005), and how an API error maps to them.
package write

import (
	"errors"

	"github.com/babarot/cf-infra/internal/cf"
)

// Result is the outcome of one write.
type Result int

const (
	// Failed: nothing was applied.
	Failed Result = iota
	// Succeeded: applied as sent, with the changes the plan showed as
	// implied.
	Succeeded
	// Mismatched: applied, but the response differs from what was predicted.
	Mismatched
	// Unknown: whether it was applied is not known.
	Unknown
)

func (r Result) String() string {
	switch r {
	case Succeeded:
		return "succeeded"
	case Mismatched:
		return "applied with a different result"
	case Unknown:
		return "unknown"
	}
	return "failed"
}

// Applied reports whether the write changed something, as far as is known.
func (r Result) Applied() bool { return r == Succeeded || r == Mismatched }

// Outcome is the result of one write.
type Outcome struct {
	Result Result
	Err    error
	// Mismatches says where the response differs from the prediction.
	Mismatches []string
}

// FromError returns the outcome of a write that returned err. Only an
// answer that says nothing was applied is a failure; anything else,
// an interrupt included, is unknown.
func FromError(err error) Outcome {
	if e, ok := errors.AsType[*cf.Error](err); ok && e.Outcome() == cf.OutcomeRejected {
		return Outcome{Result: Failed, Err: err}
	}
	return Outcome{Result: Unknown, Err: err}
}
