# Agent demo: five minutes from an empty machine to a governed agent

One script, about 40 seconds after the image is built: a cocon server
starts, an AI agent builds and ships a workflow over MCP, a person
approves it, **every worker is killed mid-run**, and the run still
finishes with its side effect done exactly once. The agent never sees the
API key it uses.

```sh
examples/agent-demo/demo.sh          # you approve in the browser at https://localhost/ui/
examples/agent-demo/demo.sh --yes    # approves through the API (CI, recordings)
examples/agent-demo/demo.sh --image ghcr.io/uemitcebi/cocon:0.3.0   # a release: no Go, no build
```

Needs Docker with Compose v2.24 or later, `curl`, `jq` and free ports 80 and 443 on 127.0.0.1. By
default it builds the image from this checkout; `--image
ghcr.io/uemitcebi/cocon:<tag>` uses a release instead (0.2.0 or later shows
crash recoveries). `--keep` leaves the stack running.

## What happens

| Step | Who | What | What it shows |
|---|---|---|---|
| 1 | operator | the production [Compose bundle](../../deploy/compose/README.md) (Caddy TLS, api, 2 workers, scheduler, Postgres, backups) plus a fake shop API, `admin bootstrap` | the real install, not a dev setup |
| 2 | operator | stores the shop's API key as credential `shop-api`, a publish approval policy, an agent token with `author` + `invoke` | the rules are set by people |
| 3 | agent | over MCP: `validate_workflow`, `run_tests` (the shop is pinned), `deploy` a draft, `run_workflow` is refused, `request_publish` | agents author and test; they cannot ship alone |
| 4 | person | approves in `/ui/` | a person decides |
| 5 | agent, operator | `run_workflow`; while the run waits, `docker compose kill worker` kills **both** workers, new ones start | durable execution: the waiting step is taken over (`crashRecoveries: 1`), finished steps do not run again; the shop sees 2 page requests and **1** report |
| 6 | — | the agent tries to approve its own request (403); every MCP answer and the audit log are searched for the API key (absent); the audit log lists every agent call, the refused one included | credentials stay in cocon; everything is on record |

The agent here is a script (`mcp` in [lib.sh](lib.sh)): plain JSON-RPC
`tools/call` requests over Streamable HTTP, exactly what Claude Code, Cursor
or Codex send, so the demo is reproducible and needs no LLM key. Connect
your own agent with [docs/guides/agents-mcp.md](../../docs/guides/agents-mcp.md).

## Second scenario: repeated work becomes a workflow

```sh
examples/agent-demo/crystallize.sh         # you approve in the browser
examples/agent-demo/crystallize.sh --yes   # approves through the API (CI)
```

Same server, same shop, about 35 seconds after the image is built. It needs
cocon 0.3.0 or later (`--image ghcr.io/uemitcebi/cocon:0.3.0`).

| Step | Who | What | What it shows |
|---|---|---|---|
| 3 | agent | refunds three orders with `call_node` (look up, refund) and `end_trace`: 3 tool calls each | agents work through cocon, and every attempt is recorded |
| 4 | agent | `propose_workflow` returns a draft with one input and 3 fixtures; `deploy`, `request_publish` with the fixtures | cocon finds what is constant, what is input and what comes from an earlier step; nothing is deployed by the proposal |
| 5 | person | sees the 3 traces and the fixture results in the approval, approves | promotion on evidence |
| 6 | agent | `run_refund-order`: 1 tool call, one refund; `call_node` for the same task hints at it | the agent stops planning the steps again |
| 7 | shop, agent | the shop now wants a `reason`: the run fails, the workflow is flagged as regressed, the agent refunds by steps again | cocon says when a workflow stops working and never unpublishes on its own |

How it works: [From repeated work to a workflow](../../docs/guides/agents-mcp.md#from-repeated-work-to-a-workflow).

## Files

| File | Purpose |
|---|---|
| `demo.sh` | the story, with the checks that make it fail if any claim stops being true |
| `crystallize.sh` | the second scenario, checked the same way |
| `lib.sh` | shared by both: options, output, REST and MCP calls, starting the server |
| `compose.demo.yaml` | adds the shop to the bundle at a fixed address (the only internal address nodes may reach) and shortens worker leases to 3 s so a takeover happens within seconds (production: 30 s) |
| `shop/shop.py` | the fake shop API: paginated orders behind a bearer token, `POST /reports`, `POST /refunds`, request counts |
| `demo.tape`, `crystallize.tape` | the [VHS](https://github.com/charmbracelet/vhs) recordings of both scripts that become the README GIFs |
| `repo/` | what the agent writes: `workflows/shop/daily-revenue.json` and its fixture, a normal [workflows-as-code](../../docs/guides/workflows-as-code.md) repository (`cocon validate examples/agent-demo/repo`) |

CI runs both on every change (`.github/workflows/demo.yml`).

## Recording the GIFs

`docs/assets/agent-demo.gif` and `docs/assets/crystallize-demo.gif` are
generated, never edited by hand. After a change to a demo, re-record them and commit the result:

```sh
go install charm.land/vhs/v2@latest   # VHS 2; Homebrew's vhs 0.12 writes no GIF with ffmpeg 9
task demo:gif                          # builds ghcr.io/uemitcebi/cocon:demo, runs both tapes
```

The tapes run the scripts with `--yes` against that image (`COCON_DEMO_IMAGE`), so
the image build is not part of the recording.
