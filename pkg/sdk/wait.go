package sdk

import (
	"encoding/json"
	"time"
)

// Wait asks the engine to suspend the node run instead of completing it
// (ADR 0023). The run holds no worker while it waits; when it wakes, the
// node executes again with the same inputs and Resumed tells it why.
type Wait struct {
	// Until is when the run wakes by itself; zero means only a resume
	// request wakes it (Resumable must then be set).
	Until time.Time
	// Resumable lets a resume request (API or resume URL) wake the run
	// before Until. Until is then a timeout.
	Resumable bool
}

// Suspender is implemented by the Output of engines with durable waits.
// Nodes call Suspend instead of asserting it themselves.
type Suspender interface {
	Suspend(Wait)
}

// Suspend asks the engine to suspend this run when Execute returns nil.
// Items emitted in this run are discarded. It returns ErrUnsupported if the
// engine cannot suspend runs.
func Suspend(out Output, w Wait) error {
	s, ok := out.(Suspender)
	if !ok {
		return ErrUnsupported
	}
	s.Suspend(w)
	return nil
}

// WakeReason says why a suspended run woke.
type WakeReason string

const (
	WakeTimer   WakeReason = "timer"   // Until passed (not resumable)
	WakeResumed WakeReason = "resumed" // a resume request
	WakeTimeout WakeReason = "timeout" // Until passed before a resume request
)

// Resume describes how a suspended run woke.
type Resume struct {
	Reason WakeReason `json:"reason"`
	// Data is the resume request's payload (JSON; null if none).
	Data json.RawMessage `json:"data,omitempty"`
	// By names who resumed: a user id, or "resumeUrl".
	By string    `json:"by,omitempty"`
	At time.Time `json:"at"`
}

// Waker is implemented by the Input of engines with durable waits.
type Waker interface {
	Resumed() (Resume, bool)
}

// Resumed reports whether this run is a suspended run that woke, and how.
// It is false on the first execution and on engines without durable waits.
func Resumed(in Input) (Resume, bool) {
	w, ok := in.(Waker)
	if !ok {
		return Resume{}, false
	}
	return w.Resumed()
}
