# Security Controls

This document records the Phase 1 controls intended to support SOC 2, PCI DSS, and similar governance programs. It is not a certification claim.

## Implemented Controls

- Least privilege RBAC is enforced before ledger, note, snapshot, and audit operations.
- All business mutations are immutable events in content-addressed nodes.
- Node hashes are verified on read, and tampering fails state reconstruction.
- Node payloads are encrypted at rest with AES-256-GCM.
- Default store directories, node files, refs, and key files use restrictive filesystem permissions.
- Financial journal entries must balance before they can be persisted.
- External source references are structured and encrypted with the account payload.
- Agent-mapped external journal entries are idempotent by source key to reduce duplicate financial records.
- Audit history is reconstructed from the same immutable DAG used as source of truth.
- Events erased in the event store are accepted only with its `erased` mark. Their records leave the book, stay listed in `state`, and never revert to an older version.
- The Phase 1 CLI and MCP server have no SQL, graph-query, vector-query, or raw mutation escape hatch.
- Hosted Jaybase access requires a bearer token and HTTPS outside loopback development.
- New Magpie writes fit one JayBase namespace (`magpie.*`) and the `magpie-*` ref prefix, so a writer token can be scoped to that catalog. `WriterCatalog()` lists the exact types and commands for a host to install. Magpie does not configure `JAYBASE_CATALOG_FILE` or turn enforcement on.
- Remote MCP (`magpie mcp --http`) requires `MAGPIE_MCP_TOKEN` in the environment. That token is not the Jaybase token. The Magpie actor is bound at process start.
- Hosted appends use optimistic root preconditions and stable idempotency keys, so concurrent changes and ambiguous retries cannot silently duplicate or overwrite events.
- Hosted replay follows the authenticated, payload-explicit, paginated `/v1/events` API rather than reading Jaybase data files directly.
- Pull requests and tagged releases run tests, race detection, vet, module verification, and pinned `govulncheck` scanning with Go 1.26.12.

## Production Requirements Before External Deployment

- Provide `JAYBASE_DATA_KEY` from a managed KMS or secret manager.
- Bind authenticated Jaybase principals to allowed Magpie actor identities instead of trusting unrestricted local CLI actor flags.
- Add signed command envelopes for non-interactive agents.
- Add centralized audit export with retention policies.
- Add backup and restore drills for store roots, objects, refs, and keys.
- Add SBOM generation to the release workflow.
- Add formal data classification rules for PCI/cardholder data and other regulated records.
