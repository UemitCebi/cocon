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
