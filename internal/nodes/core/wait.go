package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"cocon.xebi.io/pkg/sdk"
)

// Wait pauses the items (ADR 0023). Mode duration (default) waits seconds,
// until waits for a point in time, resume waits for a resume request (API or
// resume URL) with an optional timeout. Short waits (≤ InlineWait) happen
// in-process; longer ones suspend the run durably, holding no worker.
type Wait struct{}

// InlineWait is the longest wait done in-process instead of suspending.
const InlineWait = 5 * time.Second

// maxWait bounds duration and timeout parameters.
const maxWait = 366 * 24 * time.Hour

func (Wait) Describe() sdk.Description {
	return sdk.Description{Type: "core.wait", Version: 1, Mode: sdk.ModeBatch, DisplayName: "Wait", Category: "flow",
		Description: "Waits for a duration, until a time, or until resumed; long waits hold no worker.",
		Inputs:      main, Outputs: main, Idempotent: true,
		Params: schema(`{"type":"object","properties":{
			"mode":{"type":"string","enum":["duration","until","resume"],"default":"duration"},
			"seconds":{"type":"number","minimum":0,"maximum":31622400},
			"until":{"type":"string","description":"RFC 3339 date-time (mode until)"},
			"timeout":{"type":"string","description":"Go duration (mode resume); empty: wait forever"}},
			"additionalProperties":false}`)}
}

func (Wait) Execute(ctx context.Context, in sdk.Input, out sdk.Output) error {
	mode := "duration"
	if err := in.NodeParamInto("mode", &mode); err != nil {
		return sdk.Permanent(err)
	}
	if r, ok := sdk.Resumed(in); ok {
		if mode == "resume" {
			emitResume(in, out, "main", resumeItem(r))
			return nil
		}
		return NoOp{}.Execute(ctx, in, out)
	}
	switch mode {
	case "duration":
		var secs float64
		if err := in.NodeParamInto("seconds", &secs); err != nil {
			return sdk.Permanent(err)
		}
		d := time.Duration(secs * float64(time.Second))
		if d < 0 || d > maxWait {
			return sdk.Permanent(fmt.Errorf("seconds must be between 0 and %d", int(maxWait.Seconds())))
		}
		return waitFor(ctx, in, out, time.Now().Add(d))
	case "until":
		var s string
		if err := in.NodeParamInto("until", &s); err != nil {
			return sdk.Permanent(err)
		}
		t, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			return sdk.Permanent(fmt.Errorf("until must be an RFC 3339 date-time, got %q", s))
		}
		if time.Until(t) > maxWait {
			return sdk.Permanent(fmt.Errorf("until is more than %s ahead", maxWait))
		}
		return waitFor(ctx, in, out, t)
	case "resume":
		timeout, err := timeoutParam(in)
		if err != nil {
			return err
		}
		return suspend(out, timeout, true)
	default:
		return sdk.Permanent(fmt.Errorf("unknown mode %q", mode))
	}
}

// waitFor passes the items on at t: in-process when t is near, otherwise
// by suspending the run.
func waitFor(ctx context.Context, in sdk.Input, out sdk.Output, t time.Time) error {
	if d := time.Until(t); d > InlineWait {
		if err := sdk.Suspend(out, sdk.Wait{Until: t}); err == nil {
			return nil
		} else if !errors.Is(err, sdk.ErrUnsupported) {
			return err
		}
		return sdk.Permanent(fmt.Errorf("this engine cannot wait longer than %s", InlineWait))
	} else if d > 0 {
		timer := time.NewTimer(d)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return NoOp{}.Execute(ctx, in, out)
}

// timeoutParam reads the optional timeout of resumable waits (0: none).
func timeoutParam(in sdk.Input) (time.Duration, error) {
	var s string
	if err := in.NodeParamInto("timeout", &s); err != nil {
		return 0, sdk.Permanent(err)
	}
	if s == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 || d > maxWait {
		return 0, sdk.Permanent(fmt.Errorf("timeout must be a positive duration up to %s, got %q", maxWait, s))
	}
	return d, nil
}

func suspend(out sdk.Output, timeout time.Duration, resumable bool) error {
	w := sdk.Wait{Resumable: resumable}
	if timeout > 0 {
		w.Until = time.Now().Add(timeout)
	}
	if err := sdk.Suspend(out, w); err != nil {
		return sdk.Permanent(fmt.Errorf("waiting for a resume: %w", err))
	}
	return nil
}

// resumeItem describes a wake-up: reason, data, by, at.
func resumeItem(r sdk.Resume) map[string]any {
	item := map[string]any{"reason": string(r.Reason), "at": r.At.UTC().Format(time.RFC3339Nano)}
	if r.Reason == sdk.WakeResumed {
		var data any
		if len(r.Data) > 0 {
			if err := sdk.DecodeJSON(r.Data, &data); err != nil {
				data = string(r.Data)
			}
		}
		item["data"] = data
		item["by"] = r.By
	}
	return item
}

// emitResume emits one item whose lineage covers every input item.
func emitResume(in sdk.Input, out sdk.Output, port string, json map[string]any) {
	var lineage []sdk.ItemRef
	for i := range in.Items("main") {
		lineage = append(lineage, sdk.ItemRef{Port: "main", Index: i})
	}
	out.Emit(port, sdk.Item{JSON: json, Lineage: lineage})
}

// Approval waits for a person's decision, given through a resume request
// with data {"approved": true|false, "comment": "…"}. It emits one item on
// "approved" or "rejected"; anything but approved = true, and a timeout,
// count as rejected (ADR 0023).
type Approval struct{}

func (Approval) Describe() sdk.Description {
	return sdk.Description{Type: "core.approval", Version: 1, Mode: sdk.ModeBatch, DisplayName: "Approval", Category: "flow",
		Description: "Waits until someone approves or rejects (resume with {\"approved\": true|false}); long waits hold no worker.",
		Inputs:      main, Outputs: []sdk.Port{{Name: "approved"}, {Name: "rejected"}}, Idempotent: true,
		Params: schema(`{"type":"object","properties":{
			"timeout":{"type":"string","description":"Go duration; empty: wait forever. A timeout rejects."}},
			"additionalProperties":false}`)}
}

func (Approval) Execute(_ context.Context, in sdk.Input, out sdk.Output) error {
	r, ok := sdk.Resumed(in)
	if !ok {
		timeout, err := timeoutParam(in)
		if err != nil {
			return err
		}
		return suspend(out, timeout, true)
	}
	item := map[string]any{"approved": false, "at": r.At.UTC().Format(time.RFC3339Nano)}
	if r.Reason == sdk.WakeResumed {
		var data map[string]any
		_ = json.Unmarshal(r.Data, &data) // not an object: rejected
		if data["approved"] == true {
			item["approved"] = true
		}
		if c, ok := data["comment"].(string); ok {
			item["comment"] = c
		}
		item["by"] = r.By
	} else {
		item["timedOut"] = true
	}
	port := "rejected"
	if item["approved"] == true {
		port = "approved"
	}
	emitResume(in, out, port, item)
	return nil
}
