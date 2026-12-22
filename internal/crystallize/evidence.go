package crystallize

import (
	"slices"

	"cocon.xebi.io/internal/testrun"
	"cocon.xebi.io/internal/workflow"
)

// Recorded reports whether a fixture's pins are what the trace recorded:
// every pinned output is the output of one call, and no succeeded call with
// side effects is missing. A fixture whose data was
// edited, for example to remove personal data, is not.
func Recorded(f *testrun.Fixture, t Trace) bool {
	if t.Problem != "" {
		return false
	}
	var pins []string
	for _, ports := range f.Pin {
		if k := outputsKey(ports); k != "{}" {
			pins = append(pins, k)
		}
	}
	var calls []string
	for _, c := range t.Calls {
		if c.Status == "succeeded" && c.SideEffects {
			if k := outputsKey(c.Outputs); k != "{}" {
				calls = append(calls, k)
			}
		}
	}
	slices.Sort(pins)
	slices.Sort(calls)
	return len(calls) > 0 && slices.Equal(pins, calls)
}

func outputsKey(ports map[string][]map[string]any) string {
	out := map[string]any{}
	for port, items := range ports {
		if port != workflow.PortError && len(items) > 0 {
			out[port] = anyItems(items)
		}
	}
	return key(out)
}
