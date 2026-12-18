# Invoice mail: the slice 4d agent session

The closing check of slice 4d ([SPEC §4.5](../../docs/SPEC.md)): a coding
agent builds a workflow with the new connectors through MCP, a person
approves it, and it runs on its schedule. The workflow reads supplier
invoices from a mailbox (IMAP, [ADR 0041](../../docs/decisions/0041-imap.md)),
books their CSV lines in Postgres, archives the files in S3
([ADR 0037](../../docs/decisions/0037-s3.md)) and must book every invoice once
([ADR 0040](../../docs/decisions/0040-deduplication.md)).

```
compose.yaml   GreenMail (SMTP :3025, IMAP :3143) and versitygw (S3 :7070, bucket invoice-archive); cocon may reach the compose network
schema.sql     the ERP table invoice_lines
mails/         three invoices and a newsletter
setup.sh       starts everything, creates tenant demo4d, project Finance with a publish approval policy, the erp database,
               credentials invoice-mailbox (imap), erp (postgres), archive (s3), an author token,
               and delivers mails 01–03
send.sh        delivers one more mail: send.sh 04-acme
prompt.md      the request for the agent; it names neither state, cursors nor deduplication
```

## Running the session

1. `examples/invoice-mail/setup.sh` (from the repository root; needs Docker and curl). It prints the review login, the owner token and the `claude mcp add` command for the agent.
2. In an empty directory, run the printed `claude mcp add …` and start Claude Code with the text of `prompt.md`.
3. When the agent asks to publish, review the approval in `/ui/` (owner@demo4d.example) and approve it; activate the workflow.
4. After the first scheduled run, check the table and the bucket:
   `docker compose exec postgres psql -U cocon -d erp -c 'SELECT invoice_no, line, supplier FROM invoice_lines ORDER BY 1, 2'`
5. `examples/invoice-mail/send.sh 04-acme`, wait for the next run: only A-1002 is added.

What to look for: the cursor kept in state on its own branch, `core.dedupe`
on the message ID, the newsletter skipped, upserts on `(invoice_no, line)`,
and fixtures that pin `imap.read`, the database and S3.

`setup.sh` creates the tenant once; to start over, `docker compose down -v`
removes all local data, including other tenants.
