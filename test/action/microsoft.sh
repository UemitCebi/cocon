#!/usr/bin/env bash
# Only for the disposable server created by start-server.sh.
set -euo pipefail
[[ "$COCON_URL" == "http://127.0.0.1:${ACTION_TEST_PORT:-18090}" ]]
auth="Authorization: Bearer $COCON_TOKEN"
pid=$(curl -fsS -H "$auth" "$COCON_URL/v1/projects" | jq -er '.items[] | select(.name == "data") | .id')
for name in teams-notify outlook-reader drive-reader excel-tables; do
  # The server resolves names before pinning. Never connect these grants.
  data=$(jq -nc --arg name "$name" '{
    name:$name, type:"oauth2AuthorizationCode", data:{
      authorizationUrl:"https://example.invalid/authorize",tokenUrl:"https://example.invalid/token",
      resourceOrigin:"https://graph.microsoft.com",scope:"offline_access",clientId:"fake",clientSecret:"fake"
    }}')
  curl -fsS -o /dev/null -H "$auth" -H 'Content-Type: application/json' \
    "$COCON_URL/v1/projects/$pid/credentials" -d "$data"
done
"$COCON_BIN" validate examples/microsoft
"$COCON_BIN" test examples/microsoft
