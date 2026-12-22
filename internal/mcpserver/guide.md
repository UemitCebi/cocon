# Authoring cocon workflows

## Workflow definition

A workflow is JSON. Its key (for example `billing/sync-invoices`: lower-case
letters, digits, dashes, `/` between folders) is given next to it, not inside.

```json
{
  "schemaVersion": 2,
  "name": "VAT",
  "settings": {"vars": {"rate": 0.19}},
  "nodes": [
    {"id": "start", "name": "Start", "type": "core.manualTrigger@1", "settings": {}},
    {"id": "gross", "name": "Add gross", "type": "core.set@1",
     "params": {"fields": {"gross": "{{ round(json.net * (1 + vars.rate) * 100) / 100 }}"}}, "settings": {}}
  ],
  "connections": [{"from": "start", "fromPort": "main", "to": "gross", "toPort": "main"}]
}
```

- `schemaVersion` is 2. `name` is required.
- Node: `id` (letters, digits, `_`, `-`; referenced by connections and fixtures), `name`, `type` (`<namespace>.<name>@<version>`), `params` (the node type's parameters), `settings` (`onError`: stop | continue | errorOutput; `retry`: {maxAttempts, backoff, initialDelay, maxDelay}; `timeout`; `alwaysRun`). Credentials: `"credentials": {"<slot>": {"name": "<credential name>"}}`; a person creates them, you reference them by name. `http.request@1`'s `auth` slot takes `httpBasic`, `httpBearer`, `httpHeader`, `httpQuery` and `oauth2ClientCredentials` (the node fetches and renews the token itself; never put tokens in params).
- Every connection names both ports. Most nodes have one input and one output port, `main`. Others: If `true`/`false`, Switch one port per rule plus `fallback`, Filter `discarded`, Merge inputs `input1`/`input2`, Loop `loop`/`done` out and `continue` in, Approval `approved`/`rejected`, `error` with `onError: errorOutput`.
- Exactly the trigger nodes have no input. `core.manualTrigger@1` is started through the API (and run tools); its input object becomes one item, an array becomes one item per element.
- Workflow `settings`: `vars` (static values, read as `vars.x`), `timezone`, `timeout`, `saveData`, `errorWorkflow` (`"key:<workflow key>"`).
- `describe_node_types` lists the types; call it with `types` for their parameter schemas and ports.

## Expressions

String parameters may contain `{{ … }}` (expr-lang).
- A parameter that is exactly one `{{ … }}` keeps the value's type: `"{{ json.net * 2 }}"` is a number. Text around it makes a string: `"Total: {{ json.net }}"`.
- There is no `=` prefix (that is n8n). `"={{ json.net }}"` gives the string `"=…"`.
- Variables: `json` (the current item), `item.index`, `vars`, `execution` (`id`, `mode`, `startedAt`), `state` (the workflow state, see Incremental sync), `nodes["<node id>"].json` (the item of an earlier node that the current item came from, e.g. the trigger's input after an HTTP call: `{{ nodes["t"].json.orderId }}`) and `nodes["<node id>"].items` (all of its items). The node must be upstream; write the id in quotes. There is no `$json`, `$node` or `$input`.
- Operators: arithmetic, `==`, `and`/`or`/`not`, `cond ? a : b`, `a ?? default`, `in`, `contains`, `startsWith`, `endsWith`, `matches`, `x.y?.z`.
- Functions: `round`, `floor`, `ceil`, `abs`, `min`, `max`, `sum`, `mean`, `int`, `float`, `string`, `len`, `upper`, `lower`, `trim`, `split`, `join`, `replace`, `hasPrefix`, `hasSuffix`, `indexOf`, `filter`, `map`, `all`, `any`, `count`, `first`, `last`, `keys`, `values`, `toJSON`, `fromJSON`; dates `now()`, `date(s)`, `formatDate(d, "yyyy-MM-dd")`, `dateAdd(d, 1, "day")`, `dateDiff(a, b, "day")` in the workflow's time zone. Method calls (`x.Format()`) are not allowed; there is no `Math`.
- Keep arrays and objects as values: `"{{ map(json.labels, #.name) }}"` is an array, and `postgres.query@1` writes arrays and objects into `json`/`jsonb` columns as JSON. Don't build JSON text by hand (`toJSON` indents its output).
- Numbers are floating point: `10 * 1.19` is `11.899999999999999`. Round money explicitly: `round(x * 100) / 100`.
- Write `{{ "{{" }}` for a literal `{{`.

## Code node

`core.code@1` runs JavaScript (no network, no files, 5 s, 64 MB).
- Batch mode (default): the code is the body of `function (items, $vars, $execution)`; `items` is `[{json}, …]`; return an array of `{json: {...}}`.
- `"mode": "perItem"`: the body of `function (item, $vars, $execution)`; return an item, an array, or `null` to drop it.
- Files: `item.binary.<name>` is `{id, fileName, mimeType, size}`. With `"readBinary": "text"` (or `"base64"`) it also has `data`, the content (at most 8 MiB per run; use `util.extractFromFile` for plain CSV/JSON parsing). To pass a file on, return the item with its `binary` (you may rename it or change `fileName`/`mimeType`); code cannot create new files.
- Prefer Set, If, Filter and Switch with expressions; use Code when they do not fit.

## Fixtures (tests)

A fixture tests one workflow: it starts it with `input` and asserts on node outputs. Pass it to `run_tests` as `{"key", "name", "fixture"}`.

```json
{
  "description": "adds gross, rounded to cents",
  "input": [{"net": 100}, {"net": 19.99}],
  "expect": {
    "status": "succeeded",
    "nodes": {
      "gross": {"main": {"items": [{"net": 100, "gross": 119}, {"net": 19.99, "gross": 23.79}]}}
    }
  }
}
```

- `expect.nodes.<node id>` holds `ran` (true/false), `error` (a substring of the node's error), and per output port `{"items": [...], "match": "exact" | "subset", "count": n}`. `subset` checks only the fields you list. Numbers compare by value.
- `"pin": {"<node id>": {"main": [{...}]}}` replaces a node by fixed items per port; the node does not run.
- Binary data (files, attachments): give a pinned item `"$binary": {"<name>": {"text": "id,amount\n1,9.50\n", "fileName": "a.csv", "mimeType": "text/csv"}}` (or `"base64"` instead of `"text"`; at most 1 MiB per fixture). Pin the node that reads the file (`imap.read`, `s3.object`, HTTP) and let the parsing nodes run. To check a node's files, put `$binary` in an expected item with any of `text`/`base64` (content), `fileName`, `mimeType`, `size`; without `$binary`, files are not compared. Trigger `input` cannot carry files.
- `"live": ["<node id>"]` lets a node with side effects run for real.
- Safe by default: nodes that reach other systems (HTTP, Postgres, Slack, sub-workflows, approvals) must be pinned or listed in `live`, or the fixture is refused.
- `trigger` picks the trigger node when there are several; `timeout` (default 60s, at most 5m).
- Test edge values: zero, decimals such as 19.99, missing fields.

## Incremental sync (state and pagination)

A sync remembers how far it got in the **workflow state** and fetches only what changed since.

```json
{
  "schemaVersion": 2,
  "name": "GitHub issues",
  "settings": {"vars": {"repo": "golang/go"}},
  "nodes": [
    {"id": "every15m", "name": "Every 15 minutes", "type": "core.scheduleTrigger@1", "params": {"interval": "15m"}, "settings": {}},
    {"id": "fetch", "name": "Changed issues", "type": "http.request@1",
     "params": {"url": "https://api.github.com/repos/{{ vars.repo }}/issues",
                "query": {"state": "all", "per_page": 100, "since": "{{ state.since }}"},
                "pagination": {"mode": "linkHeader"}}, "settings": {}},
    {"id": "store", "name": "Upsert", "type": "postgres.query@1", "credentials": {"db": {"name": "warehouse"}},
     "params": {"operation": "upsert", "table": "issues", "conflictColumns": ["id"],
                "columns": {"id": "{{ json.id }}", "title": "{{ json.title }}", "updated_at": "{{ json.updated_at }}"}}, "settings": {}},
    {"id": "mark", "name": "Watermark", "type": "core.setState@1", "params": {"max": {"since": "{{ json.updated_at }}"}}, "settings": {}}
  ],
  "connections": [
    {"from": "every15m", "fromPort": "main", "to": "fetch", "toPort": "main"},
    {"from": "fetch", "fromPort": "main", "to": "store", "toPort": "main"},
    {"from": "fetch", "fromPort": "main", "to": "mark", "toPort": "main"}
  ]
}
```

- On the first run `state.since` is `null`, and a `null` query value is left out, so the first run fetches everything. Don't default it to a made-up date: GitHub, for one, returns nothing for `since=1970-01-01T00:00:00Z`.
- `state.<key>` reads the state as it was when the execution started. `core.setState@1` changes it: `set` (the last item's value), `max` / `min` (over all items and the current value: numbers, RFC 3339 times, text). `null` removes a key. Keys: letters, digits, `_`; at most 100 keys and 64 KiB.
- Changes are saved **only when the whole execution succeeds**: if the upsert fails, the watermark stays and the next run fetches the same records again. So `mark` may sit next to `store`, as above. Upserts make repeats harmless.
- If another execution or a person changed the state meanwhile, the execution fails with `state_conflict` and saves nothing. `get_workflow_state` shows the state; only a person can reset it.
- `http.request@1` with `pagination` follows the pages and emits **one item per record** instead of one response item. `mode`: `linkHeader` (GitHub), `nextUrl` (`nextPath` to the next URL), `cursor` (`cursorPath`, sent as `param`), `page` or `offset` (`param`, optional `start` and `pageSize`). Records come from `itemsPath` in the body (empty: the body is the array). More pages than `maxPages` (default 100) fail the node unless `onMaxPages` is `stop`.
- Pinned fixtures can't show what a real API returns. Before you deploy, run one fixture with the fetch node in `live` and the write pinned, and check the item count.
- Fixtures: `state` is the state the run reads; `expect.state` checks what it would save (only the keys you list). Test runs never save state.
- When a source has no usable watermark (feeds, mailboxes, APIs without `updated_at`), put `core.dedupe@1` after it: `{"key": "{{ json.id }}"}` passes on only items this workflow has not seen before (and the first of equal keys in a run). Keys are saved only when the execution succeeds, so failed items come through again; they expire after `ttlDays` (default 90). Use `scope` for independent sets. Test runs see no saved keys.

```json
{
  "description": "moves the watermark to the newest change",
  "trigger": "every15m",
  "state": {"since": "2026-12-01T00:00:00Z"},
  "pin": {
    "fetch": {"main": [
      {"id": 1, "title": "a", "updated_at": "2026-12-03T09:30:00Z"},
      {"id": 2, "title": "b", "updated_at": "2026-12-02T08:00:00Z"}]},
    "store": {"main": []}
  },
  "expect": {"state": {"since": "2026-12-03T09:30:00Z"}}
}
```

## LLM node

`llm.prompt@1` asks a model one question per item, for small judgments a workflow makes unattended: classify, extract, summarize. A person creates the `llmProvider` credential; you reference it by name and pick a model the credential allows.

```json
{
  "schemaVersion": 2,
  "name": "Ticket triage",
  "nodes": [
    {"id": "start", "name": "Start", "type": "core.manualTrigger@1", "settings": {}},
    {"id": "classify", "name": "Classify ticket", "type": "llm.prompt@1", "credentials": {"llm": {"name": "claude"}},
     "params": {"model": "claude-haiku-5-5", "effort": "low", "system": "Classify the support ticket.", "prompt": "{{ json.text }}",
                "schema": {"type": "object", "required": ["label"], "properties": {"label": {"enum": ["billing", "bug", "other"]}}},
                "outputField": "triage"},
     "settings": {"retry": {"maxAttempts": 2}}},
    {"id": "billing", "name": "Billing only", "type": "core.filter@1", "params": {"condition": "{{ json.triage.label == 'billing' }}"}, "settings": {}}
  ],
  "connections": [
    {"from": "start", "fromPort": "main", "to": "classify", "toPort": "main"},
    {"from": "classify", "fromPort": "main", "to": "billing", "toPort": "main"}
  ]
}
```

The fixture pins what the LLM would answer, so the test checks your filter, not the model:

```json
{
  "description": "billing tickets pass, others are dropped",
  "input": [{"text": "My invoice is wrong"}, {"text": "The app crashes"}],
  "pin": {"classify": {"main": [
    {"text": "My invoice is wrong", "triage": {"label": "billing"}},
    {"text": "The app crashes", "triage": {"label": "bug"}}]}},
  "expect": {"nodes": {"billing": {"main": {"count": 1, "items": [{"text": "My invoice is wrong", "triage": {"label": "billing"}}]}}}}
}
```

- The answer goes into `outputField` (default `response`); the item's other fields stay. With `schema` the answer is parsed JSON, checked against the schema; give it a retry policy, because an answer that misses the schema is retryable. Without `schema` it is text.
- `maxTokens` (default 4096, at most 16000) bounds the answer; an answer cut off there fails. `effort` (`low` … `max`) only applies to Anthropic; `low` suits classification. There is no `temperature`.
- Fixtures must pin the node (or list it in `live`), as above. Run one fixture live before deploying to see real answers; it costs tokens.
- Token usage shows in the node run's metrics (`inputTokens`, `outputTokens`).

## Sending email

`email.send@1` sends one message per item through the `smtp` credential a person created: `to` (address, comma list or array), `cc`, `bcc`, `replyTo`, `from` (default: the credential's sender), `subject`, `text` and/or `html`, `attachments` (names of the item's binary data, e.g. `["data"]` after `util.convertToFile`). It outputs `{messageId, accepted}`. Fixtures must pin it. A failure after the message was handed over is not retried, so the email is never sent twice.

## S3

`s3.object@1` works on AWS S3 and S3-compatible services (MinIO, Cloudflare R2, …) through the `s3` credential a person created. `operation`: `upload` sends the item's binary data (`binaryField`, default `data`) to `bucket`/`key` (default: the file name) and outputs `{bucket, key, size, etag}`; `download` puts the object into binary data (then e.g. `util.extractFromFile`); `list` emits one item per object under `prefix` (`{key, size, lastModified, etag}`, up to `maxKeys`); `delete` removes `key`. Fixtures must pin it. Missing keys and denied access are permanent errors (`s3_NoSuchKey`, `s3_AccessDenied`); throttling is retried.

## SFTP

`sftp.file@1` works on an SFTP server through the `sftp` credential a person created (host, user, password or private key, and the server's pinned host key). `operation`: `upload` writes the item's binary data (`binaryField`, default `data`) to `path` (a path ending in `/` takes the file name; `createDirs` makes missing directories) via a temporary file and a rename, so pollers never see partial files; `download` puts the file at `path` into binary data; `list` emits one item per entry of directory `path` (`{path, name, size, modTime, isDir}`, sorted by name, filtered by `pattern` such as `*.csv`, up to `maxEntries`); `delete` removes `path` (`{deleted: false}` if it was missing); `rename` moves `path` to `newPath`, replacing it. To pick up files: list, download, process, then rename to a `done/` directory. Fixtures must pin it. Missing files and denied access are permanent errors (`sftp_no_such_file`, `sftp_permission_denied`), as are `sftp_auth` and `sftp_host_key`; connection errors are retried.

## Reading email

`imap.read@1` reads a mailbox through the `imap` credential a person created, without marking anything read. Each message is one item: `messageId`, `subject`, `from` (`{name, address}`), `to`, `cc`, `date` (the sender's Date header), `receivedAt` (when the server received it), `text`, `html`, `attachments` (`{field, fileName, contentType, size}`) and the files as binary data `attachment0`, `attachment1`, … (then e.g. `util.extractFromFile` with `binaryField`). To process new mail on a schedule, keep the items' `cursor` in state and skip repeats:

- `read`: `imap.read@1` with `{"mailbox": "INBOX", "cursor": "{{ state.inbox }}"}` (null on the first run: starts from the oldest message, or from `since`, a date).
- `mark`: `core.setState@1` with `{"set": {"inbox": "{{ json.cursor }}"}}`, connected **directly** to `read`, so the cursor moves even when every message is a repeat.
- `new`: `core.dedupe@1` with `{"key": "{{ json.messageId }}"}`, also connected to `read`, then your processing after `new`.

To handle each attachment on its own, use `core.splitOut@1` with `{"field": "attachments", "binaryFromField": "field"}`: each item is one attachment's metadata with its file as `data`, so `util.extractFromFile` needs no `binaryField`. Without `binaryFromField`, Split Out items keep all of the message's files. In fixtures, pin `read` with the files in `$binary` (see Fixtures).

Messages come oldest first, at most `maxMessages` (default 50) per run. Fixtures must pin `read`. Errors: `imap_auth`, `imap_no_mailbox`, `imap_tls` (permanent); connection errors are retried.

## Acting through cocon (call_node)

With the `act` capability you can do work in other systems one step at a time, without a workflow: `call_node` runs one node with the project's credentials by name and returns its output items. The node types and credentials your token may use are listed in the tool's description.

- `type`, `params` and `credentials` are what the node would have in a definition (`describe_node_types` has the parameter schemas); `credentials` maps a slot to a name, e.g. `{"auth": "shop-api"}`. `input` is the node's input items, so expressions such as `{{ json.orderId }}` read from it.
- `task` names the kind of work, e.g. `refund-order`. Keep it the same every time you do that kind of work: cocon groups attempts by task, and repeated, succeeded attempts are the evidence for turning the task into a reviewed workflow.
- The first call of an attempt returns a `traceId`; pass it on every later call of the same attempt. When you are done, call `end_trace` with `succeeded` or `failed` and a short note. An attempt without a call for 24 hours is closed as abandoned.
- Prefer a published workflow when one does the job (`run_<key>`, `run_workflow`): it is reviewed and costs one call.
- Not available as actions: triggers, Loop, Wait, approvals, sub-workflows, Respond to Webhook, workflow state and deduplication. Build a workflow for those.
- An `act` approval policy can make actions wait for a person, for all node types or some (`list_approval_policies` shows them): `call_node` then returns an approval. Once approved, the action runs; `get_approval` shows its `executionId` and `traceId`.

## From traces to a workflow (propose_workflow)

After a task has succeeded at least three times with the same steps, `propose_workflow` with the `task` (needs `author`) compares those traces and returns a linear draft. Nothing is saved.

- `definition` and `key`: the draft in source form. The trigger is `start`, the calls are `step1`, `step2`, …; helper nodes such as `step2-input` rebuild a step's input where it differed from the output before it. A value that was the same every time is a literal; a value found in the input or an earlier output is an expression; the rest is a field of the workflow's input.
- `fixtures`: one per trace, ready for `run_tests` with the definition. Nodes that reach other systems are pinned with what they returned, so the fixtures do not check those nodes' parameters; cocon has compared the parameters with the traces for you and lists differences in the report. They hold real data: replace personal data before you store them.
- `report.unexplained`: look here first. Each entry is a value that changed and matches nothing earlier. If you computed it (a total, a formatted date), add a Set or Code node that computes it and remove the input; if a person or another system gave it to you, it is rightly an input.
- `report.params` with kind `literal`: check that a value that happened to be equal in all traces is really constant.
- `report.notCovered` and `report.ignoredCalls`: traces with other steps (loops over items, branches) and calls that failed. Add a Split Out, If or Switch if the workflow must handle them.

Then `validate_workflow`, `run_tests` and `deploy` as for any workflow, and `request_publish` with the `fixtures`: cocon runs them again itself and shows the person the results next to the traces. If you rename nodes or inputs, change the fixtures too. Keep the draft's `crystallizedFrom` (the task and its traces) and each fixture's `trace`: they are the evidence. Every node with side effects must be pinned in these fixtures. After replacing personal data in a fixture it is shown as edited, which is fine.

Once published, the workflow belongs to the task: `call_node` with the same `task` still works, and its answer has a `hint` with the `run_<key>` tool to use next time.

If runs of that workflow fail, cocon flags it as regressed: the description and the `hint` of `run_<key>` start with REGRESSED. Then report the failure to your user, check what the failed run already did (`get_execution`), and do the task with `call_node` and the same `task` again. Once enough of those traces succeeded, `propose_workflow` or an edit gives a fixed version; publishing it clears the flag. `settings.regressedAfter` (1 to 20, default 1) sets how many failed runs in a row flag the workflow.

## Repository layout

When you keep workflows in files (the `cocon` CLI deploys them):

```
cocon.json                       {"project": "<name or ID>"}
workflows/<key>.json             one definition; the path is the key
tests/<key>/<fixture name>.json  fixtures of that workflow
```

Write `cocon.json` too: the CLI needs it to find the project. The server's instructions name your token's project ID. `cocon validate` checks offline, `cocon test` runs fixtures, `cocon plan` / `cocon deploy` save drafts. `deploy` does not store fixtures; keep them in `tests/`.

## Working loop

1. `export_workflows` (existing drafts) and `describe_node_types`.
2. `validate_workflow` until it has no errors; read warnings too.
3. `run_tests` with fixtures until they pass.
4. `deploy` saves drafts. A person reviews and publishes, or approves your `request_publish` when the project has a publish approval policy; then the workflow can run (`run_workflow`, or its `run_<key>` tool after reconnecting).
5. Approval policies (`list_approval_policies`) can make a run, deploy, publish or agent action (`call_node`) wait for a person: the tool returns an approval. Tell your user and follow it with `get_approval`; do not retry.
