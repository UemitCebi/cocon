package sdk

// Usage is what a run consumed from a metered service, such as an LLM's
// tokens. The engine adds up every call of a run and stores the totals with
// the node run's metrics (ADR 0035).
type Usage struct {
	InputTokens  int64 `json:"inputTokens,omitempty"`
	OutputTokens int64 `json:"outputTokens,omitempty"`
}

// UsageRecorder is implemented by the Output of engines that record usage.
type UsageRecorder interface {
	RecordUsage(Usage)
}

// RecordUsage adds u to the run's usage. Record it as soon as the service
// answers, even if the run then fails: the tokens were spent. It returns
// ErrUnsupported if the engine does not record usage.
func RecordUsage(out Output, u Usage) error {
	r, ok := out.(UsageRecorder)
	if !ok {
		return ErrUnsupported
	}
	r.RecordUsage(u)
	return nil
}
