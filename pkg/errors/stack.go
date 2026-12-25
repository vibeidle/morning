package errors

import (
	"fmt"
	"runtime"
	"strings"
)

// WithStack records the current call location if no stack exists, preserving error identity without modifying shared objects.
// It traces only the current goroutine and cannot reconstruct returned calls or other goroutines. Nil returns nil.
// It captures at most 32 frames; if any cause has a stack saved by this package, it returns the input unchanged. Third-party stack formats are not recognized.
func WithStack(err error) error {
	if err == nil || len(stackPCs(err)) != 0 {
		return err
	}
	return &Error{cause: err, stack: callers(3)}
}

func (e *Error) capture(skip int) {
	switch Describe(e).Kind {
	case Internal, Upstream, Unavailable, DeadlineExceeded, UpstreamTimeout:
		if len(stackPCs(e.cause)) == 0 {
			e.stack = callers(skip + 1)
		}
	}
}

func callers(skip int) []uintptr {
	var pcs [32]uintptr
	n := runtime.Callers(skip, pcs[:])
	return append([]uintptr(nil), pcs[:n]...)
}

func stackPCs(err error) []uintptr {
	for err != nil {
		if e, ok := err.(*Error); ok && e != nil && len(e.stack) != 0 {
			return e.stack
		}
		switch e := err.(type) {
		case interface{ Unwrap() []error }:
			for _, child := range e.Unwrap() {
				if pcs := stackPCs(child); len(pcs) != 0 {
					return pcs
				}
			}
			return nil
		case interface{ Unwrap() error }:
			err = e.Unwrap()
		default:
			return nil
		}
	}
	return nil
}

// Stack returns the first nonempty stack in depth-first error tree order, as an independent copy on each call.
// One stack does not represent every Join cause; paths and functions are for internal diagnostics and never enter a public Report.
// Only stacks saved by this package are extracted, with standard runtime frames filtered out; nil or an uncaptured stack returns nil.
func Stack(err error) []string {
	pcs := stackPCs(err)
	if len(pcs) == 0 {
		return nil
	}
	frames := runtime.CallersFrames(pcs)
	var out []string
	for {
		frame, more := frames.Next()
		if !strings.HasPrefix(frame.Function, "runtime.") {
			out = append(out, fmt.Sprintf("%s:%d %s", frame.File, frame.Line, frame.Function))
		}
		if !more {
			break
		}
	}
	return out
}
