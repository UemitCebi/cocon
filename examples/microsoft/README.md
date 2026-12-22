# Microsoft 365 workflows

Use a CLI and server built from the same checkout. Set the project in
`cocon.json`, sign in to cocon and run `cocon validate` and `cocon test`
from this directory. Create the named credentials first. A disconnected
OAuth2 credential is enough for the server to resolve a pinned reference.
The fixtures pin Graph calls. They never contact
Microsoft. Deploy only the workflows whose credentials you have configured.

## Teams notification

For a live run use a dedicated test channel. Follow the
[Entra setup](../../docs/guides/oauth2.md) with the Teams preset
(`ChannelMessage.Send`), name the credential `teams-notify` and connect
as a member permitted to post. Set the team and channel IDs in
`workflows/teams.json`. Use the decoded channel ID, for example
`19:example@thread.tacv2`. Deploy the workflow, review it and run
manually with input `{"count":12}`. This posts “Imported 12 invoices.”
as the connected person. Inspect the returned message ID and link.

The [channel post](https://learn.microsoft.com/en-us/graph/api/channel-post-messages)
is non-idempotent. Check the channel before retrying an interrupted run.

## Outlook inbox polling

Create `outlook-reader` using the Outlook basic message preset
(`Mail.ReadBasic`). Choose a recent UTC `vars.start` in
`workflows/outlook.json` before activation. Every 15 minutes the workflow
[lists messages](https://learn.microsoft.com/en-us/graph/api/user-list-messages)
received since the saved timestamp, including ties. It keeps the maximum
timestamp and deduplicates by immutable ID for 90 days. Attach processing
to `fresh`. A failed run commits neither the new keys nor the timestamp.
Late arrivals older than the watermark can be missed. If the folder needs
more than 100 pages, narrow the initial interval before running.

For message bodies use `getMessage` with `messageId` and `Mail.Read`.
Treat message content as untrusted and limit execution retention.
To send plain text use `sendMail` with `to`, `subject`, `text` and a
separate `Mail.Send` grant. [HTTP 202](https://learn.microsoft.com/en-us/graph/api/user-sendmail)
produces `{"accepted":true}`. Delivery may still fail. Check Sent Items
before retrying an interrupted send.

## OneDrive and SharePoint document libraries

Connect `drive-reader` with `Files.Read`. Enable the blob store on the
server. Run `drive` manually with `{"driveId":"…","itemId":"…"}` for
a CSV with column names. The fixture pins the downloaded bytes and
checks the extracted row. Use a library drive ID for SharePoint.

`list` takes a folder item ID and `getMetadata` takes any item ID.
For [uploads](https://learn.microsoft.com/en-us/graph/api/driveitem-put-content)
use a separate `Files.ReadWrite` grant, a parent folder item ID and
binary input under `data`. **A matching file name is overwritten.**
Use a dedicated test folder. Uploads and downloads are limited to 16 MiB.

## Excel table ingestion

Connect `excel-tables` using the Drive and Excel `Files.ReadWrite`
preset. Even [listing tables](https://learn.microsoft.com/en-us/graph/api/table-list)
requires this permission. In the connected user's OneDrive, create an
.xlsx workbook with a table named `Sales` and two columns, sku and units.
Run `excel` with `{"itemId":"…"}` for that workbook. Each output row
maps the first two cells to named fields. The example only reads.

Use `listTables` to discover names. [Row reads](https://learn.microsoft.com/en-us/graph/api/table-list-rows)
accept `skip` and `top`. For [appends](https://learn.microsoft.com/en-us/graph/api/tablerowcollection-add),
pass `{"operation":"appendRows","itemId":"…","tableId":"Sales","values":[["A",2],["B",4]]}`.
This writes both rows in one call. Verify the table before retrying,
as another call can duplicate the rows.

## Drive to Teams approval trial

The `summary` workflow downloads a CSV, parses its rows, checks each
units field and posts a single aggregate message. Its fixtures cover a
valid report and invalid units. The code only includes counts in the
message. Execution data still includes the source file and rows.

For a **live trial**, use a dedicated test tenant and approved test
destinations. A person must enter credentials and complete consent.
Never share client secrets, callback parameters, file URLs or tokens
with the agent or include them in evidence.

1. Enable blob storage. In an isolated project, connect `drive-reader`
   and `teams-notify` with the presets above. Create a test CSV with
   header `sku,units` and rows `A,12` and `B,4`. Identify its drive and
   item IDs. Choose a test team and channel.
2. Require approval for agent publish requests. Give an
   [author agent](../../docs/guides/agents-mcp.md) the two credential
   names, the test channel IDs and this example. Have it prepare the
   draft with the test destinations, run both fixtures and request
   publication with evidence. Review the diff, exact destinations,
   permissions and results in the UI before approving.
3. Run the approved version once with `{"driveId":"…","itemId":"…"}`.
   Confirm the actual file read and exactly one channel message,
   “Sales report: 16 units across 2 rows.” Match the post ID to the
   run. Check the approval and execution audit trail.
4. After access token expiry, run the read-only Drive example with the
   same grant. Confirm it still reads the file without reconnection.
   Check refresh evidence in the test tenant without recording tokens.
5. Exercise Outlook in the test mailbox and Excel on a disposable
   workbook. Verify one send to the test account and a single append,
   then read both back. Test an upload in a disposable folder only.
   Record the build, date, scopes, sanitized run IDs, outcomes and
   limitations in the launch log. Revoke test grants and agent access.

The pinned CI suite exercises local transformations. It does not confirm
provider consent, permissions, refresh or delivery.
