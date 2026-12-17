#!/usr/bin/env bash
# Prepares the slice 4d agent session (README.md): starts the stack with a
# mail server and S3, creates the demo tenant, project, ERP table and
# credentials, issues an author token for the agent and delivers the first
# three mails. Run from the repository root: examples/invoice-mail/setup.sh
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
dir=examples/invoice-mail
compose=(docker compose -f compose.yaml -f "$dir/compose.yaml")
url=${COCON_URL:-http://localhost:8080}
password=${DEMO_PASSWORD:-demo4d-owner-pw}

"${compose[@]}" up -d --build --wait mail s3 postgres
"${compose[@]}" up -d --build cocon
for _ in $(seq 60); do curl -fs "$url/healthz" >/dev/null 2>&1 && break; sleep 1; done

# The ERP database and table.
"${compose[@]}" exec -T postgres psql -U cocon -tc "SELECT 1 FROM pg_database WHERE datname = 'erp'" | grep -q 1 ||
  "${compose[@]}" exec -T postgres createdb -U cocon erp
"${compose[@]}" exec -T postgres psql -q -U cocon -d erp < "$dir/schema.sql"

# Tenant, owner token and password (for /ui/).
out=$("${compose[@]}" exec -T cocon cocon admin bootstrap --tenant demo4d --name "Demo 4d" --email owner@demo4d.example)
owner=$(printf '%s\n' "$out" | tail -1)
api() { curl -fsS -H "Authorization: Bearer $owner" -H 'Content-Type: application/json' "$@"; }
api -X PUT "$url/v1/me/password" -d "{\"currentPassword\":\"\",\"newPassword\":\"$password\"}" >/dev/null
pid=$(api -X POST "$url/v1/projects" -d '{"name":"Finance"}' | sed -E 's/.*"id":"([^"]+)".*/\1/')
# Publishing needs a person's approval, so the agent can ask for it (request_publish).
api -X PUT "$url/v1/projects/$pid/approval-policies/publish" -d '{}' >/dev/null

cred() { api -X POST "$url/v1/projects/$pid/credentials" -d "$1" >/dev/null; }
cred '{"name":"invoice-mailbox","type":"imap","data":{"host":"mail","port":"3143","tls":"none","user":"invoices@example.com","password":"imap-demo"}}'
cred '{"name":"erp","type":"postgres","data":{"host":"postgres","port":"5432","database":"erp","user":"cocon","password":"cocon","sslmode":"disable"}}'
cred '{"name":"archive","type":"s3","data":{"accessKeyId":"demo-access","secretAccessKey":"demo-secret-key","endpoint":"http://s3:7070"}}'

agent=$(api -X POST "$url/v1/projects/$pid/agent-tokens" -d '{"name":"4d agent session","capabilities":["author"]}' |
  sed -E 's/.*"token":"([^"]+)".*/\1/')

for m in 01-acme 02-nordlicht 03-newsletter; do "$dir/send.sh" "$m"; done

cat <<MSG

Ready. Project Finance ($pid) in tenant demo4d.
  Review view:  $url/ui/   owner@demo4d.example / $password
  Owner token:  $owner
  Agent:        claude mcp add --transport http cocon-4d "$url/mcp" --header "Authorization: Bearer $agent"
Three mails are in invoices@example.com; send the fourth later with: $dir/send.sh 04-acme
MSG
