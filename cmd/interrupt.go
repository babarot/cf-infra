package cmd

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/babarot/cf-infra/internal/ui"
)

// InterruptError is the cause of the command's context when the run was
// interrupted: by a signal, or by Ctrl+C read as a key at the prompt.
type InterruptError struct {
	Signal os.Signal
}

func (e *InterruptError) Error() string { return e.Signal.String() + " received" }

// ExitCode is 128 plus the signal number, as a shell reports a process the
// signal ended: 130 for SIGINT, 143 for SIGTERM.
func (e *InterruptError) ExitCode() int {
	if s, ok := e.Signal.(syscall.Signal); ok {
		return 128 + int(s)
	}
	return 128 + int(syscall.SIGINT)
}

// NotifyInterrupt returns a context that is canceled on SIGINT or SIGTERM,
// or when interrupt is called, with an *InterruptError as its cause. After
// the first, the default signal handling is back, so a second Ctrl+C ends
// the process at once. Call stop when the command is done.
func NotifyInterrupt(parent context.Context) (ctx context.Context, interrupt func(), stop func()) {
	ctx, cancel := context.WithCancelCause(parent)
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM)

	var once sync.Once
	fire := func(s os.Signal) {
		once.Do(func() {
			signal.Stop(ch)
			cancel(&InterruptError{Signal: s})
		})
	}
	go func() {
		select {
		case s := <-ch:
			fire(s)
		case <-ctx.Done():
			signal.Stop(ch)
		}
	}()
	return ctx, func() { fire(os.Interrupt) }, func() {
		signal.Stop(ch)
		cancel(nil)
	}
}

// interrupted reports whether the command was interrupted.
func interrupted(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, context.Canceled)
}

// interruptedExit prints that the run was interrupted and returns the exit
// status for it: 128 plus the signal number.
func interruptedExit(ctx context.Context, p *ui.Printer) error {
	p.Message("\n" + ui.Dim.Render("Interrupted."))
	code := 128 + int(syscall.SIGINT)
	if e, ok := errors.AsType[*InterruptError](context.Cause(ctx)); ok {
		code = e.ExitCode()
	}
	return &ExitError{Code: code}
}
