package runner

import "time"

// Observer receives measurements from workers and the sweeper
// (implemented by internal/metrics; ENGINE.md §10). Methods must be cheap and
// safe for concurrent use.
type Observer interface {
	// Claimed reports one claim call: how many runs it returned and how long it took.
	Claimed(n int, d time.Duration, err error)
	// NodeRun reports one executed attempt: node type (e.g. core.set@1),
	// outcome (see the Outcome constants) and the time spent in the node.
	NodeRun(nodeType, outcome string, d time.Duration)
	// LeaseExpired reports a run recovered by the sweeper; status is the run's
	// new status (queued or interrupted).
	LeaseExpired(status string)
}

// Outcomes of an attempt as reported to Observer.NodeRun.
const (
	OutcomeSucceeded   = "succeeded"
	OutcomeFailed      = "failed"
	OutcomeErrorOutput = "error_output" // failed, routed by onError continue/errorOutput
	OutcomeRetrying    = "retrying"     // failed, retry scheduled
	OutcomeCancelled   = "cancelled"
	OutcomeWaiting     = "waiting"    // suspended (durable wait)
	OutcomeLeaseLost   = "lease_lost" // result discarded
	OutcomeError       = "error"      // the engine could not process the run
)

type nopObserver struct{}

func (nopObserver) Claimed(int, time.Duration, error)     {}
func (nopObserver) NodeRun(string, string, time.Duration) {}
func (nopObserver) LeaseExpired(string)                   {}

// SetObserver installs an observer for workers and sweepers created
// afterwards (nil restores the no-op observer).
func (e *Engine) SetObserver(o Observer) {
	if o == nil {
		o = nopObserver{}
	}
	e.obs = o
}
