# CTS-Lite
A lightweight Chemical Translation Service using the PubChem database. Allows for quick and easy matching of Compound Names, InChIs, InChIKeys, SMILES, Molecular Formulas, PubChem CIDs, HMDB IDs, ChEBI IDs, and CAS IDs.

### Project Status
[![CI/CD](https://github.com/metabolomics-us/cts-lite/actions/workflows/cicd.yml/badge.svg)](https://github.com/metabolomics-us/cts-lite/actions/workflows/cicd.yml)
[![Website](https://img.shields.io/website?url=https%3A%2F%2Fcts-lite.metabolomics.us&label=Website)](https://cts-lite.metabolomics.us)
[![Last Commit](https://img.shields.io/github/last-commit/metabolomics-us/cts-lite?label=Last%20Commit)](https://github.com/metabolomics-us/cts-lite/commits/main)

### Website
- https://cts-lite.metabolomics.us/

### API Usage
- Please refer to the [documentation](https://cts-lite.metabolomics.us/docs#rest-api) for information regarding the API

### MCP Server
- CTS-Lite also serves the [Model Context Protocol](https://modelcontextprotocol.io) at `https://cts-lite.metabolomics.us/mcp` (Streamable HTTP, public, no key) - see the [MCP documentation](https://cts-lite.metabolomics.us/docs#mcp-server)

### Credits
- [**PubChem**](https://pubchem.ncbi.nlm.nih.gov/) - database used for compound data
- [**RDKit**](https://rdkit.org/) - library used for SMILES to InChIKey conversion
- [**Wishart Research Group**](https://wishartlab.com/) - Chemical Taxonomy using ClassyFire

<br>

## Development

### Stack
- Go
- SQLite
- JavaScript/HTML/CSS
- Docker
- Playwright
- Locust (load testing)

### Testing
- Run unit tests with `go test ./...`
- Run E2E playwright tests with `cd playwright && npm test`

### Docker
- CTS-Lite is containerized with Docker
- The GitHub Actions workflow will automatically build and deploy the complete application image upon any push or merge to the main branch
- Note: to build the docker image locally, you must have the database built and stored as `dataset/compounds.db`
    - `cd dataset && go run cmd/build-db/build-db.go cts-lite.csv compounds.db`

### Dataset Creation
- To create the csv dataset, simply run the `create_csv_dataset.sh` script found under `cmd/`
- To update the dataset used by production, make sure you elect to push to S3 at the end of the script
    - Then, the next time the app is deployed via GitHub Actions (push/merge to main), the latest dataset will be downloaded from S3 and the database will be rebuilt
- To create a local instance of compounds.db (SQLite database used by the app), run the build-db module like so:
    - `cd dataset && go run cmd/build-db/build-db.go cts-lite.csv compounds.db`

