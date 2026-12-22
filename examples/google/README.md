# Google Workspace examples

Use a CLI and server built from the same commit, set the project in
`cocon.json`, and create the named [Google credentials](../../docs/guides/oauth2.md#google-workspace).
Run `cocon validate` and `cocon test` from this directory. The server
resolves names before applying pins, so disconnected credentials suffice.
Only connect real grants when ready for a live run.

## Sheets

Use `sheets-reader` with the Sheets read scope. Create a sheet called
Sales with sku and units in columns A and B, headers in row 1 and populated
rows underneath. Run the workflow manually with `{"spreadsheetId":"…"}`.
It [reads](https://developers.google.com/workspace/sheets/api/reference/rest/v4/spreadsheets.values/get)
`Sales!A2:B100` and names the two cells in each row. Empty trailing
cells may be missing, so use complete rows for this example.

To [append](https://developers.google.com/workspace/sheets/api/reference/rest/v4/spreadsheets.values/append),
use the Sheets write scope on a separate credential and parameters
`{"operation":"appendRows","spreadsheetId":"…","range":"Sales!A:B","values":[["A",2],["B",4]]}`.
This inserts literal values after the table in a single request. Inspect
the sheet before retrying an interrupted write to avoid duplicates.

## Drive inventory

Create `google-drive-reader` with the Drive metadata scope. Run `drive`
manually to find Google spreadsheets outside the trash and emit unseen
file IDs with metadata. Deduplication expires after 90 days. No file
contents are downloaded.

[File listing](https://developers.google.com/workspace/drive/api/reference/rest/v3/files/list)
accepts a Drive `query` that replaces the default `trashed = false`.
Keep that clause to exclude trash. Narrow the query when the search is
incomplete or exceeds 100 pages. Use `getMetadata` with `fileId` for one
[file](https://developers.google.com/workspace/drive/api/reference/rest/v3/files/get).
