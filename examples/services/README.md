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
