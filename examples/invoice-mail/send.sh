#!/usr/bin/env bash
# Delivers a mail from mails/ to invoices@example.com: send.sh 04-acme
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
sed 's/$/\r/' "$here/mails/$1.eml" | curl -fsS smtp://127.0.0.1:3025 --mail-from sender@demo.example --mail-rcpt invoices@example.com -T -
echo "sent $1"
