# Spikes

Time-boxed experiments that answer one design question each. The code here is
**throwaway reference code**: it is not imported by cocon, it is not maintained, and it
does not have to meet production standards. The outcome of each spike is recorded as an
ADR in `docs/decisions/`; production code is written fresh in `internal/`.

Each spike is its own Go module, so its dependencies (e.g. River) do not leak into the
main `go.mod`, and the root `go test ./...` does not run it.

| Spike | Question | Outcome |
|---|---|---|
| [`queue/`](queue/) | Own queue on `node_runs` vs River vs DBOS | [ADR 0014](../docs/decisions/0014-job-queue-implementation.md) |

Running a spike (needs Docker):

```bash
go -C spikes/queue test -v ./...                    # correctness tests
SPIKE_BENCH=1 go -C spikes/queue test -v -run 'Throughput|Latency' ./...   # measurements
```
