Use the cocon MCP server (cocon-4d). In the project Finance, build a workflow
that processes supplier invoices arriving by email at invoices@example.com:

- Every 5 minutes, look at the mailbox (credential `invoice-mailbox`).
- Each invoice mail has a CSV attachment with the columns
  invoice_no, line, sku, description, qty, unit_price. Write every line to the
  table `invoice_lines` in the ERP database (credential `erp`), together with
  the sender's address as supplier and the time the mail was received.
- Keep a copy of each attachment in the S3 bucket `invoice-archive`
  (credential `archive`), in a folder per supplier domain.
- Mails without a CSV attachment are not invoices; ignore them.
- Every invoice must be booked exactly once, also when the workflow runs again
  or a run fails half-way.

Write fixtures that show it works, deploy it, and ask me to publish it. Then
tell me what you built and anything I should know before I approve it.
