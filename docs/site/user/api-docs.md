# API Docs

`/jabali-panel/api-docs`. A browsable reference of the panel's API. The same reference is in the **Automation API** tab of [API Tokens](./api-tokens.md).

## What it shows

The page loads the panel's OpenAPI description (`/api/v1/_meta/openapi.json`). If the server doesn't provide it, the page says "Could not load /_meta/openapi.json".

At the top, a box shows the API's title and version, with links to the raw OpenAPI YAML and JSON. Open the box to read the API's introduction. Below it, the page shows the number of endpoints and sections.

- **Sections**: endpoints are grouped by section, in alphabetical order, and one section shows at a time. Pick one from the list on the left, which has a **Filter sections** box. On a narrow screen the list is a **Go to a section** drop-down.
- **Search all endpoints**: type words to search the method, path, summary and section name of every endpoint. All the words must match. The results are grouped by section, and **Open section** jumps to one.
- **Endpoints**: each row shows the method, the path, a summary and a lock icon when the endpoint needs authentication. Open a row to see its parameters, request body, responses and an example `curl` command.

The address keeps the section you picked, for example `#tag-automation`, so you can link to it.

## Using a token

The example commands use `Authorization: Bearer jat_REPLACE_ME` and the example host `panel.example.com`. Replace them with a token from [API Tokens](./api-tokens.md) and your panel's hostname.
