package core

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/UemitCebi/cocon/pkg/sdk"
)

// Loop iterates over its input in batches (ENGINE.md §4.5). Each run emits
// the next batch on "loop"; the final run emits everything the body sent to
// "continue" on "done".
type Loop struct{}

type loopState struct {
	Pending   []sdk.Item `json:"pending"`
	Collected []sdk.Item `json:"collected"`
}

func (Loop) Describe() sdk.Description {
	return sdk.Description{Type: "core.loop", Version: 1, DisplayName: "Loop Over Items", Category: "flow",
		Kind:      sdk.KindLoop,
		Inputs:    []sdk.Port{{Name: "main"}, {Name: "continue"}},
		Outputs:   []sdk.Port{{Name: "loop"}, {Name: "done"}},
		RunAlways: true, Idempotent: true,
		Params: schema(`{"type":"object","properties":{"batchSize":{"type":"integer","minimum":1,"default":1},"maxIterations":{"type":"integer","minimum":1,"default":10000}}}`)}
}

func (Loop) Execute(_ context.Context, in sdk.Input, out sdk.Output) error {
	batch, maxIter := 1, 10000
	if err := in.ParamInto("batchSize", 0, &batch); err != nil || batch < 1 {
		return sdk.Permanent(fmt.Errorf("batchSize must be a positive integer"))
	}
	if err := in.ParamInto("maxIterations", 0, &maxIter); err != nil || maxIter < 1 {
		return sdk.Permanent(fmt.Errorf("maxIterations must be a positive integer"))
	}
	iteration := in.Execution().Iteration
	if iteration > maxIter {
		return sdk.Permanent(fmt.Errorf("loop exceeded maxIterations (%d)", maxIter))
	}

	var st loopState
	if iteration <= 1 {
		for _, it := range in.Items("main") {
			st.Pending = append(st.Pending, sdk.Item{JSON: it.JSON})
		}
	} else {
		if err := sdk.DecodeJSON(in.State(), &st); err != nil {
			return sdk.Permanent(fmt.Errorf("loop state: %w", err))
		}
		for _, it := range in.Items("continue") {
			st.Collected = append(st.Collected, sdk.Item{JSON: it.JSON})
		}
	}

	if len(st.Pending) == 0 {
		for _, it := range st.Collected {
			out.Emit("done", it)
		}
		out.LoopDone()
		return nil
	}
	n := min(batch, len(st.Pending))
	for _, it := range st.Pending[:n] {
		out.Emit("loop", it)
	}
	st.Pending = st.Pending[n:]
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	out.SetState(b)
	return nil
}
