# Service connector examples

Set the project in `cocon.json` and create the named credentials in the
review UI. Use `cocon validate` and `cocon test` with a server and CLI
from this checkout. Pinned fixtures accept dummy tokens. Use separate
read-only credentials for live runs. Keep tokens out of workflow files.

## Stripe

Create `stripe-reader` (Stripe restricted key) with a test-mode restricted
key granting read access to PaymentIntents. Run `stripe` manually with
`{"since":1796083200}`, replacing the number with a recent Unix timestamp
in seconds. The workflow [lists PaymentIntents](https://docs.stripe.com/api/payment_intents/list)
and keeps those with status `succeeded`. Filter by `customerId` to narrow
a large list. Use `getPaymentIntent` with `paymentIntentId` for one
[record](https://docs.stripe.com/api/payment_intents/retrieve).
Amounts are in the currency's minor unit. The connector cannot create
charges or issue refunds.

## Notion

Create `notion-reader` (Notion connection) with an internal token
and read content access. Share a test page with that connection.
Run `notion` with `{"pageId":"…"}` to [list its immediate children](https://developers.notion.com/reference/get-block-children)
and keep nonempty rich text as plain text. The workflow skips files
and blocks without rich text. Pass a child ID as `blockId` to explore
a nested level. For the page URL and edit time, use
[`getPage`](https://developers.notion.com/reference/retrieve-a-page)
with `pageId`. Restrict access to stored outputs containing page text.

## Linear

Create `linear-reader` (Linear API key) with a read-only personal key
limited to the teams you need. Run `linear` manually to keep issues whose
workflow state type is `started`. The [GraphQL API](https://linear.app/developers/graphql)
uses the personal key directly in Authorization. Enter just the key.
For an individual issue use `getIssue` with `issueId` such as `ENG-7`.
The [paged query](https://linear.app/developers/pagination) reads at
most 100 pages of 50. Larger result sets fail without returning a partial
inventory. Limit access to the relevant teams.

## GitHub

Create `github-reader` (GitHub personal access token) with a fine-grained
token restricted to a test repository and Issues read access. Run
`github` manually with `{"owner":"…","repo":"…"}`. GitHub's
[repository issues list](https://docs.github.com/en/rest/issues/issues#list-repository-issues)
includes pull requests. The example filters those out using
`isPullRequest`. Set `state` to `all` for closed issues too, or `since`
to an ISO 8601 timestamp to narrow the results. Use `getIssue` with
`owner`, `repo` and a numeric `number` for one record.
