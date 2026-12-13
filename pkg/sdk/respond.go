package sdk

import "errors"

// ErrUnsupported is returned by helpers for optional engine features
// (Respond) when the engine running the node does not provide them.
var ErrUnsupported = errors.New("sdk: not supported by this engine")

// Response is the HTTP answer to the request that started a webhook
// execution.
type Response struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    []byte            `json:"body,omitempty"`
}

// Responder is implemented by the Output of engines that answer webhook
// requests. Nodes call Respond instead of asserting it themselves.
type Responder interface {
	Respond(Response)
}

// Respond records the answer to the webhook request that started the
// execution. Only the first answer of an execution is sent; in executions
// not started by a webhook it has no effect. It returns ErrUnsupported if
// the engine cannot answer requests.
//
// Optional engine features are interfaces on Output (and Input) reached
// through helpers like this one, so the Input and Output method sets stay
// stable for implementations outside this module (ADR 0023).
func Respond(out Output, r Response) error {
	rs, ok := out.(Responder)
	if !ok {
		return ErrUnsupported
	}
	rs.Respond(r)
	return nil
}
