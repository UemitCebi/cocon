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

google_grant() {
  local data
  data=$(jq -nc --arg name "$1" --arg origin "$2" --arg scope "$3" '{
    name:$name, type:"oauth2AuthorizationCode", data:{
      authorizationUrl:"https://accounts.google.com/o/oauth2/v2/auth",tokenUrl:"https://oauth2.googleapis.com/token",
      resourceOrigin:$origin,scope:("https://www.googleapis.com/auth/"+$scope),clientId:"fake",clientSecret:"fake"
    }}')
  curl -fsS -o /dev/null -H "$auth" -H 'Content-Type: application/json' \
    "$COCON_URL/v1/projects/$pid/credentials" -d "$data"
}
google_grant sheets-reader https://sheets.googleapis.com spreadsheets.readonly
google_grant google-drive-reader https://www.googleapis.com drive.metadata.readonly
google_grant gmail-reader https://gmail.googleapis.com gmail.readonly
"$COCON_BIN" validate examples/google
"$COCON_BIN" test examples/google

service_token() {
  local data
  data=$(jq -nc --arg name "$1" --arg type "$2" '{name:$name,type:$type,data:{token:"fixture-only"}}')
  curl -fsS -o /dev/null -H "$auth" -H 'Content-Type: application/json' \
    "$COCON_URL/v1/projects/$pid/credentials" -d "$data"
}
service_token stripe-reader stripeApi
service_token notion-reader notionApi
service_token linear-reader linearApi
service_token github-reader githubApi
"$COCON_BIN" validate examples/services
"$COCON_BIN" test examples/services
