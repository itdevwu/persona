# Feishu Docs Read-Only

Read-only Feishu Wiki and cloud documents connector for Persona group-chat visitors (`bot_group`).

## Capabilities

- Exposes three strictly read-only connector tools (`feishudocs_list`, `feishudocs_search`, `feishudocs_read`) with zero write endpoints.
- Uses the public Feishu Open Platform API with the owner's existing Feishu user authorization managed by the hub.
- Enforces per-group whitelists (`wiki_spaces` with optional `root_node_tokens` subtrees, and single `docs`) resolved server-side on every call through the domain-neutral `caller_scope` seam.
- Proves whitelist membership before fetching any document content, refuses cross-space shortcuts and external links with a uniform `not_found`, searches only within cached whitelisted trees (never calling global search APIs), truncates each document to 16,000 runes, caps calls at 6 per turn, and wraps returned content in `<untrusted-doc>` boundaries.
