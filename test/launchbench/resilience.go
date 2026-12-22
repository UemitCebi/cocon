package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"time"

	"cocon.xebi.io/internal/workflow"
)

type nodeRun struct {
	NodeID, Status           string
	Attempt, CrashRecoveries int
	FinishedAt               string
}

type execution struct {
	Status   string
	NodeRuns []nodeRun
}

func (e execution) node(id string) nodeRun {
	for _, r := range e.NodeRuns {
		if r.NodeID == id {
			return r
		}
	}
	return nodeRun{}
}

func (a api) start(ctx context.Context, id, marker string) (string, error) {
	var started struct{ ExecutionID string }
	err := a.request(ctx, "/workflows/"+id+"/executions", map[string]any{"input": []map[string]string{{"marker": marker}}}, &started)
	if err != nil {
		return "", err
	}
	if started.ExecutionID == "" {
		return "", errors.New("no execution ID")
	}
	return started.ExecutionID, nil
}

func (a api) read(ctx context.Context, id string) (execution, error) {
	var e execution
	err := a.request(ctx, "/executions/"+id, nil, &e)
	return e, err
}

func (a api) checkOutput(ctx context.Context, id, node, marker string) error {
	var out struct {
		Outputs map[string][]struct{ Marker string }
	}
	if err := a.request(ctx, "/executions/"+id+"/node-runs/"+node, nil, &out); err != nil {
		return err
	}
	items := out.Outputs["main"]
	if len(items) != 1 || items[0].Marker != marker {
		return fmt.Errorf("unexpected output at %s", node)
	}
	return nil
}

func crashDefinition(post bool) workflow.Definition {
	d := workload{name: "resume", nodes: 3}.definition()
	target := &d.Nodes[2]
	target.Type = "core.wait@1"
	target.Params = map[string]any{"seconds": 4}
	if post {
		d.Name = "interrupt"
		target.Type = "http.request@1"
		target.Params = map[string]any{"method": "POST", "url": "http://sink:8080/charge", "body": map[string]int{"amount": 1}}
	}
	return d
}

func verifyRecovery(checkpoint nodeRun, e execution, post bool) error {
	if checkpoint.Status != "succeeded" || checkpoint.FinishedAt == "" || checkpoint != e.node("n1") {
		return errors.New("checkpoint changed")
	}
	target := e.node("n2")
	if target.Attempt != 1 || target.CrashRecoveries != 1 {
		return fmt.Errorf("unexpected lease recovery: %+v", target)
	}
	if post {
		if e.Status != "failed" || target.Status != "interrupted" || e.node("n3").Status == "succeeded" {
			return errors.New("POST was not interrupted")
		}
	} else if e.Status != "succeeded" || target.Status != "succeeded" || e.node("n3").Status != "succeeded" {
		return errors.New("wait did not resume")
	}
	return nil
}

func hits() (int64, error) {
	info, err := os.Stat(os.Getenv("BENCH_HITS"))
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

// Both executions must be in flight on the only worker when SIGKILL is sent.
func (a api) recovery(enc *json.Encoder, project string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	var ids [2]string
	var checkpoints [2]nodeRun
	for i := range ids {
		wid, err := a.publish(project, crashDefinition(i == 1))
		if err != nil {
			return err
		}
		ids[i], err = a.start(ctx, wid, "checkpoint")
		if err != nil {
			return err
		}
	}
	for {
		count, err := hits()
		if err != nil {
			return err
		}
		if count > 1 {
			return errors.New("duplicate POST before kill")
		}
		ready := count == 1
		for i, id := range ids {
			e, err := a.read(ctx, id)
			if err != nil {
				return err
			}
			if e.Status != "running" {
				return fmt.Errorf("execution %d ended before kill: %s", i, e.Status)
			}
			checkpoints[i] = e.node("n1")
			ready = ready && e.node("n2").Status == "running" && checkpoints[i].Status == "succeeded"
		}
		if ready {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	for _, id := range ids {
		if err := a.checkOutput(ctx, id, "n1", "checkpoint"); err != nil {
			return err
		}
	}
	worker := os.Getenv("BENCH_WORKER")
	log.Print("Killing the disposable worker and starting it again")
	start := time.Now()
	for _, action := range []string{"kill", "start"} {
		if err := exec.CommandContext(ctx, "docker", action, worker).Run(); err != nil {
			return fmt.Errorf("docker %s: %w", action, err)
		}
	}
	var elapsed [2]float64
	for elapsed[0] == 0 || elapsed[1] == 0 {
		for i, id := range ids {
			if elapsed[i] != 0 {
				continue
			}
			e, err := a.read(ctx, id)
			if err != nil {
				return err
			}
			if e.Status == "running" {
				continue
			}
			elapsed[i] = time.Since(start).Seconds()
			if err := verifyRecovery(checkpoints[i], e, i == 1); err != nil {
				return err
			}
			if err := a.checkOutput(ctx, id, "n1", "checkpoint"); err != nil {
				return err
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err := a.checkOutput(ctx, ids[0], "n3", "checkpoint"); err != nil {
		return err
	}
	count, err := hits()
	if err != nil {
		return err
	}
	if count != 1 {
		return fmt.Errorf("expected one POST, got %d", count)
	}
	log.Printf("Recovered in %.2fs, interrupted in %.2fs", elapsed[0], elapsed[1])
	return enc.Encode(map[string]any{
		"workload": "recovery", "lease_s": 30, "sweep_s": 10, "wait_s": 4, "poll_ms": 100,
		"kill_to_success_s": elapsed[0], "kill_to_interrupted_s": elapsed[1],
		"post_count": count, "checkpoints_preserved": true,
	})
}

func (a api) probe(ctx context.Context, other api, wid, marker string) error {
	id, err := a.start(ctx, wid, marker)
	if err != nil {
		return err
	}
	for {
		e, err := a.read(ctx, id)
		if err != nil {
			return err
		}
		if e.Status == "succeeded" {
			break
		}
		if e.Status != "running" {
			return fmt.Errorf("probe failed: %s", e.Status)
		}
		time.Sleep(poll)
	}
	if err := a.checkOutput(ctx, id, "n1", marker); err != nil {
		return err
	}
	for _, path := range []string{"/workflows/" + wid, "/executions/" + id, "/executions/" + id + "/node-runs/n1"} {
		if err := other.request(ctx, path, nil, &struct{}{}); !errors.Is(err, errNotFound) {
			if err == nil {
				return fmt.Errorf("cross-tenant read succeeded on %s", path)
			}
			return fmt.Errorf("expected cross-tenant 404 on %s: %w", path, err)
		}
	}
	return nil
}

const (
	busyClients = 12
	noisyCap    = 8
)

func (a api) loadState(ctx context.Context, ids []string) (running, queued, done int, err error) {
	for _, id := range ids {
		e, err := a.read(ctx, id)
		if err != nil {
			return 0, 0, 0, err
		}
		switch e.node("n1").Status {
		case "running":
			running++
		case "queued":
			queued++
		case "succeeded":
			done++
		default:
			return 0, 0, 0, fmt.Errorf("unexpected noisy execution status: %s", e.Status)
		}
	}
	return running, queued, done, nil
}

// Hold the noisy requests until the measurement ends, so slower hosts
// measure the same backlog. Drain all twelve before the next baseline.
func (a api) loadedRound(ctx context.Context, other api, wid, busy, round string, attempts int) (result, error) {
	gate := os.Getenv("BENCH_GATE")
	ids := make([]string, busyClients)
	for i := range ids {
		id, err := other.start(ctx, busy, round)
		if err != nil {
			return result{}, err
		}
		ids[i] = id
	}
	for {
		running, queued, done, err := other.loadState(ctx, ids)
		if err != nil {
			return result{}, err
		}
		if running == noisyCap && queued == busyClients-noisyCap {
			break
		}
		if done > 0 || running > noisyCap {
			return result{}, fmt.Errorf("missed tenant cap: %d running, %d queued", running, queued)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := a.probe(ctx, other, wid, "under-load"); err != nil {
		return result{}, err
	}
	r := a.run(wid, 1, attempts)
	running, queued, _, err := other.loadState(ctx, ids)
	if err != nil {
		return r, err
	}
	if running != noisyCap || queued != busyClients-noisyCap {
		return r, errors.New("noisy load ended before measurement completed")
	}
	if err := os.WriteFile(gate, []byte(round), 0600); err != nil {
		return r, err
	}
	for {
		_, _, done, err := other.loadState(ctx, ids)
		if err != nil {
			return r, err
		}
		if done == len(ids) {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	return r, nil
}

func (a api) resilience(enc *json.Encoder, attempts int) error {
	project := os.Getenv("BENCH_PROJECT")
	if err := a.recovery(enc, project); err != nil {
		return fmt.Errorf("recovery: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	other := a
	other.token = os.Getenv("BENCH_OTHER_TOKEN")
	otherProject := os.Getenv("BENCH_OTHER_PROJECT")
	d := workload{name: "probe", nodes: 1}.definition()
	wid, err := a.publish(project, d)
	if err != nil {
		return err
	}
	peer, err := other.publish(otherProject, d)
	if err != nil {
		return err
	}
	if err := a.probe(ctx, other, wid, "quiet"); err != nil {
		return err
	}
	if err := other.probe(ctx, a, peer, "noisy"); err != nil {
		return err
	}
	log.Print("Tenant output and cross-tenant read checks passed")
	d.Name = "load"
	d.Nodes[1].Type = "http.request@1"
	d.Nodes[1].Params = map[string]any{"method": "GET", "url": "http://sink:8080/hold/{{ json.marker }}", "timeout": "90s"}
	busy, err := other.publish(otherProject, d)
	if err != nil {
		return err
	}
	if a.run(wid, 1, warmup).Succeeded != warmup {
		return errors.New("isolation warm-up failed")
	}
	var alone, loaded []result
	for i := range rounds {
		baseline := a.run(wid, 1, attempts)
		if baseline.Succeeded != attempts {
			return errors.New("baseline failed")
		}
		r, err := a.loadedRound(ctx, other, wid, busy, fmt.Sprintf("round-%d", i+1), attempts)
		if err != nil {
			return err
		}
		if r.Succeeded != attempts {
			return errors.New("loaded round failed")
		}
		log.Printf("Round %d: %.1f alone, %.1f under load (executions/s)", i+1, baseline.Executions, r.Executions)
		alone = append(alone, baseline)
		loaded = append(loaded, r)
	}
	return enc.Encode(map[string]any{
		"workload": "isolation", "cross_tenant_404s": 6 + 3*rounds, "noisy_cap": noisyCap,
		"noisy_clients": busyClients, "quiet_clients": clients, "attempts": attempts,
		"alone": alone, "loaded": loaded, "alone_median": median(alone, attempts), "loaded_median": median(loaded, attempts),
	})
}
