# CTS-Lite PubChem CID conversion

| Check | Evidence |
|---|---|
| Explicit MCP PubChem CID queries match through both conversion tools | Known-answer single and batch tests against the real matcher and SQLite data |
| Existing client contracts are preserved | MCP still advertises `pubchem_cid`, and REST continues to accept `pubchem_id` |
| Code builds and tests pass | `go build ./...`, `go test ./...`, and Woodpecker CI |
| Merged revision serves the corrected behavior | Check deployed version and exercise both MCP tools through the public ingress |
