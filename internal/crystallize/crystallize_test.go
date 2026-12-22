package crystallize_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"cocon.xebi.io/internal/crystallize"
	"cocon.xebi.io/internal/workflow"
)

type obj = map[string]any

// num is a number as the store decodes it.
func num(v any) json.Number { return json.Number(fmt.Sprint(v)) }

func action(typ string, params obj, input []map[string]any, out ...map[string]any) crystallize.Call {
	if input == nil {
		input = []map[string]any{{}}
	}
	return crystallize.Call{ExecutionID: uuid.Must(uuid.NewV7()), Status: "succeeded", Type: typ, Params: params, Input: input,
		Outputs: map[string][]map[string]any{"main": out}, SideEffects: strings.HasPrefix(typ, "http.") || strings.HasPrefix(typ, "email.") || strings.HasPrefix(typ, "postgres.")}
}

func trace(calls ...crystallize.Call) crystallize.Trace {
	return crystallize.Trace{ID: uuid.Must(uuid.NewV7()), Calls: calls}
}

func propose(t *testing.T, traces ...crystallize.Trace) *crystallize.Proposal {
	t.Helper()
	p, err := crystallize.Propose("refund-order", "refund-order", traces)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func node(t *testing.T, p *crystallize.Proposal, id string) workflow.Node {
	t.Helper()
	for _, n := range p.Definition.Nodes {
		if n.ID == id {
			return n
		}
	}
	t.Fatalf("no node %s in %s", id, js(p.Definition))
	return workflow.Node{}
}

func js(v any) string { b, _ := json.Marshal(v); return string(b) }

func wantJSON(t *testing.T, what string, got any, want string) {
	t.Helper()
	var a, b any
	_ = json.Unmarshal([]byte(js(got)), &a)
	if err := json.Unmarshal([]byte(want), &b); err != nil {
		t.Fatal(err)
	}
	if js(a) != js(b) {
		t.Errorf("%s:\n got %s\nwant %s", what, js(a), js(b))
	}
}

func refund(id int, amount, mail, reason string) crystallize.Trace {
	return trace(
		action("http.request@1", obj{"url": fmt.Sprintf("https://shop/orders/%d", id), "method": "GET"}, nil,
			obj{"status": num(200), "headers": obj{"x-order": fmt.Sprint(id)}, "body": obj{"id": num(id), "total": num(amount), "customer": obj{"email": mail}}}),
		action("http.request@1", obj{"url": fmt.Sprintf("https://shop/orders/%d/refund", id), "method": "POST",
			"body": obj{"amount": num(amount), "currency": "EUR", "reason": reason}}, nil,
			obj{"status": num(201), "body": obj{"refund": fmt.Sprintf("R-%d", id*7)}}),
		action("email.send@1", obj{"to": []any{mail}, "subject": fmt.Sprintf("Refund R-%d for order %d.", id*7, id), "text": "Done."}, nil,
			obj{"accepted": true}),
	)
}

func TestProposeRefund(t *testing.T) {
	traces := []crystallize.Trace{refund(4711, "19.90", "a@example.com", "broken"), refund(4712, "5", "b@example.com", "late"),
		refund(4720, "7.5", "c@example.com", "wrong size")}
	// A failed call inside a succeeded trace does not change its shape.
	bad := action("http.request@1", obj{"url": "https://shop/order/4711"}, nil)
	bad.Status, bad.Error = "failed", "HTTP 404"
	traces[0].Calls = slices.Insert(traces[0].Calls, 0, bad)
	p := propose(t, traces...)

	wantJSON(t, "step1", node(t, p, "step1").Params, `{"method":"GET","url":"https://shop/orders/{{ json.orderId }}"}`)
	wantJSON(t, "step2", node(t, p, "step2").Params, `{"method":"POST","url":"https://shop/orders/{{ nodes[\"start\"].json.orderId }}/refund",
		"body":{"amount":"{{ json.body.total }}","currency":"EUR","reason":"{{ nodes[\"start\"].json.reason }}"}}`)
	wantJSON(t, "step3", node(t, p, "step3").Params, `{"to":["{{ nodes[\"step1\"].json.body.customer.email }}"],
		"subject":"Refund {{ json.body.refund }} for order {{ nodes[\"start\"].json.orderId }}.","text":"Done."}`)
	if len(p.Definition.Nodes) != 4 || len(p.Definition.Connections) != 3 {
		t.Errorf("not linear: %s", js(p.Definition))
	}
	if !slices.Equal(p.Report.Inputs, []string{"orderId", "reason"}) || len(p.Report.Used) != 3 {
		t.Errorf("report %s", js(p.Report))
	}
	// Only the reason is unexplained: the agent decided it after step 1.
	if u := p.Report.Unexplained; len(u) != 1 || u[0].NodeID != "step2" || u[0].Path != "body.reason" {
		t.Errorf("unexplained %s", js(u))
	}
	if ig := p.Report.IgnoredCalls; len(ig) != 1 || ig[0].Error != "HTTP 404" {
		t.Errorf("ignored %s", js(ig))
	}
	if len(p.Fixtures) != 3 {
		t.Fatalf("fixtures %s", js(p.Fixtures))
	}
	f := p.Fixtures[0]
	wantJSON(t, "input", f.Fixture.Input, `{"orderId":"4711","reason":"broken"}`)
	if len(f.Fixture.Pin) != 3 || f.Name != crystallize.FixtureName(traces[0].ID) || f.Key != "refund-order" {
		t.Errorf("fixture %s", js(f))
	}
	wantJSON(t, "expect", f.Fixture.Expect, `{"status":"succeeded","nodes":{"step1":{"ran":true},"step2":{"ran":true},
		"step3":{"ran":true,"main":{"items":[{"accepted":true}]}}}}`)
}

func TestProposeInputsAndItems(t *testing.T) {
	// Step 1 returns a varying number of rows, step 2 runs once, step 3 gets
	// items the agent picked out of step 2's answer, step 4 its own item.
	mk := func(day string, rows, n int) crystallize.Trace {
		var out, orders []map[string]any
		var list []any
		for i := range rows {
			out = append(out, obj{"id": num(i + n)})
		}
		for i := range n {
			orders = append(orders, obj{"order": num(n*100 + i)})
			list = append(list, obj{"order": num(n*100 + i)})
		}
		return trace(
			action("postgres.query@1", obj{"query": "select id from t where day = $1", "params": []any{"{{ json.day }}"}}, []map[string]any{{"day": day}}, out...),
			action("http.request@1", obj{"url": "https://shop/report"}, nil, obj{"body": obj{"orders": list}}),
			action("http.request@1", obj{"url": "https://shop/orders/{{ json.order }}"}, orders, orders...),
			action("core.set@1", obj{"fields": obj{"n": "{{ json.count + 1 }}"}}, []map[string]any{{"count": num(n), "note": "{{ raw }}"}}, obj{"count": num(n), "note": "{{ raw }}", "n": num(n + 1)}),
		)
	}
	p := propose(t, mk("2026-01-01", 2, 1), mk("2026-01-02", 0, 3), mk("2026-01-03", 1, 2))
	var ids []string
	for _, n := range p.Definition.Nodes {
		ids = append(ids, n.ID+":"+n.Type)
	}
	want := []string{"start:core.manualTrigger@1", "step1:postgres.query@1", "step2-once:core.aggregate@1", "step2:http.request@1",
		"step3-input:core.set@1", "step3-items:core.splitOut@1", "step3:http.request@1", "step4-once:core.aggregate@1", "step4-input:core.set@1", "step4:core.set@1"}
	if !slices.Equal(ids, want) {
		t.Fatalf("nodes\n got %v\nwant %v", ids, want)
	}
	wantJSON(t, "step3 items", node(t, p, "step3-input").Params, `{"fields":{"items":"{{ json.body.orders }}"},"keepOtherFields":false}`)
	// Recorded data with "{{" stays text.
	wantJSON(t, "step4 input", node(t, p, "step4-input").Params, `{"fields":{"count":"{{ nodes[\"start\"].json.count }}","note":"{{ \"{{\" }} raw }}"},"keepOtherFields":false}`)
	wantJSON(t, "input", p.Fixtures[0].Fixture.Input, `{"day":"2026-01-01","count":1}`)
	if u := p.Report.Unexplained; len(u) != 1 || u[0].NodeID != "step4-input" {
		t.Errorf("unexplained %s", js(u))
	}
}

func TestProposeNotCovered(t *testing.T) {
	get := func(i int) crystallize.Call {
		return action("http.request@1", obj{"url": fmt.Sprintf("https://shop/orders/%d", i)}, nil, obj{"body": num(i)})
	}
	mail := action("email.send@1", obj{"to": "x@example.com"}, nil, obj{"ok": true})
	loop := trace(get(1), get(2), get(3), mail)
	other := trace(mail, get(1))
	pruned := crystallize.Trace{ID: uuid.Must(uuid.NewV7()), Problem: "its data was removed"}
	p := propose(t, loop, other, trace(get(4), mail), trace(get(5), mail), pruned, trace(get(6), mail))
	if p.Definition == nil || len(p.Report.Used) != 3 {
		t.Fatalf("report %s", js(p.Report))
	}
	reasons := map[uuid.UUID]string{}
	for _, n := range p.Report.NotCovered {
		reasons[n.Traces[0]] = n.Reason
	}
	if !strings.Contains(reasons[loop.ID], "http.request@1 runs 3 times in a row here and 1 times") ||
		!strings.Contains(reasons[other.ID], "a branch") || reasons[pruned.ID] != "its data was removed" {
		t.Errorf("reasons %v", reasons)
	}

	// Too few alike: a report without a draft.
	p = propose(t, loop, other, trace(get(4), mail))
	if p.Definition != nil || len(p.Fixtures) != 0 || len(p.Report.NotCovered) != 3 || len(p.Report.Warnings) == 0 {
		t.Errorf("proposal %s", js(p))
	}
}

func TestSuggestKey(t *testing.T) {
	for task, want := range map[string]string{"refund-order": "refund-order", "billing/sync_leads.v2": "billing/sync-leads-v2", "a//b/": "a/b"} {
		if got := crystallize.SuggestKey(task); got != want {
			t.Errorf("%s: %s, want %s", task, got, want)
		}
	}
}
