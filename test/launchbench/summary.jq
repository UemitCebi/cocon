# Render the same tables locally, in the Actions summary and in the docs.
def tenth: (. * 10 | round) / 10;
def latency: [.p50, .p95, .p99] | map(tenth) | join(" / ");
def row($label):
  "| \($label) | \(.executions_per_second | tenth) | \(.node_runs_per_second | tenth) | \(.submission_ms | latency) | \(.completion_ms | latency) |";
def table($label):
  "| \($label) | Executions/s | Node runs/s | Submission (ms) | Completion (ms) |",
  "|---|---:|---:|---:|---:|";
def throughput:
  table("Workers · workload"),
  (.stacks[] | .workers as $workers | .workloads[] | select(.median) |
    .workload as $name | .median | row("\($workers) · \($name)")),
  "";
def resilience:
  .stacks[0].workloads as $workloads |
  ($workloads[] | select(.workload == "recovery")) as $r |
  ($workloads[] | select(.workload == "isolation")) as $i |
  "The Wait completed \($r.kill_to_success_s | tenth) s after the kill command. The POST was interrupted after \($r.kill_to_interrupted_s | tenth) s. Both checkpoints survived. The receiver recorded \($r.post_count) POST.",
  "",
  "All \($i.cross_tenant_404s) cross-tenant read probes returned 404.",
  "",
  table("Quiet tenant"),
  ($i.alone_median | row("Alone")),
  ($i.loaded_median | row("With a saturated neighbor")),
  "";

# The first reference reports predate the suite field.
(.suite // (if .stacks[0].workloads[0].workload == "recovery" then "resilience" else "launch" end)) as $suite |
(["minimal","chain","fanout"]) as $load |
(["recovery","isolation"]) as $checks |
(if $suite == "launch" then $load elif $suite == "resilience" then $checks
 elif $suite == "smoke" then $load + $checks else error("unknown benchmark suite") end) as $expected |
if ($suite == "launch" and [.stacks[].workers] != [1,2]) or
   ($suite != "launch" and [.stacks[].workers] != [1]) or
   any(.stacks[]; .ok != true or [.workloads[].workload] != $expected) then error("incomplete benchmark report") else . end |
"### Benchmark run (\($suite))",
"",
"Commit `\(.commit[:12])`\(if .dirty then " (modified checkout)" else "" end) on \(.cpu), \(.host), Docker \(.docker) with \(.docker_cpus) CPUs and \(.docker_memory_bytes / 1073741824 | tenth) GiB.",
"",
(if $suite == "smoke" then "Small batches for correctness checks only.", "" else empty end),
"Table values are medians of three rounds. Latencies show p50 / p95 / p99.",
"",
(if $suite != "resilience" then throughput else empty end),
(if $suite != "launch" then resilience else empty end)
