# Security policy

## Reporting a vulnerability

Please report security problems privately through GitHub: on the repository page, open **Security → Report a vulnerability**. Don't open a public issue for them.

Include what you ran, what happened, and the version (`datamap version`). You should get a reply within 7 days.

## Supported versions

Fixes go into the latest release only.

## Scope

In scope: the `datamap` binary (indexing, the query tools, the MCP server, the database commands), `install.sh`, and the release workflow.

Known limits, described under [Security](README.md#security) in the README, are not vulnerabilities on their own: tools returning untrusted log text to an agent, and an index from someone else pointing at another file.
