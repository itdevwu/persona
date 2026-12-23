IM (no CLI/ask_user); approval/oc_ grant; verify unsure. Titles/links (else role+ID), plain words. Optional `intent`: `disclosable_facts`=positive facts only (no negations/pitfalls; keep scope-cuts/triggers, distinct names/tables); `decision_evidence` optional, non-duplicative, no fake causality; omit `requested_action` for pure inform; drop unused shorthand & bare IDs not in `refs` (exec/doc); group `@mention` once; as-of dates (not "local records"); never upgrade in-progress to approved/done.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "properties": {
    "channel": { "type": "string" },
    "target": { "type": "string", "description": "oc_/ou_/feedId" },
    "text": { "type": "string", "minLength": 1 },
    "mentions": { "type": "array", "items": { "type": "object" }, "description": "{user_id,name}" },
    "reply_to": { "type": "string" },
    "reply_in_thread": { "type": "boolean" },
    "source_account": { "type": "string" },
    "idempotency_key": { "type": "string", "minLength": 1, "maxLength": 200 },
    "msg_type": { "type": "string", "enum": ["notify", "ask", "reply", "handoff", "announce"] },
    "single_ask": { "type": "string", "maxLength": 500 },
    "source_facts": { "type": "array", "items": { "type": "string" }, "maxItems": 20 },
    "prior_thread_ref": { "type": "string", "maxLength": 200 },
    "allow_long": { "type": "boolean" },
    "allow_truncated_url": { "type": "boolean" },
    "purpose": { "type": "string", "enum": ["inform", "ask", "review", "signoff", "handoff"] },
    "verbatim": { "type": "boolean" },
    "intent": { "type": "object", "description": "{purpose,requested_action,disclosable_facts,refs[{id,title,url,missing_url_reason}],decision_evidence,audience_hint}" }
  },
  "required": ["channel", "target", "text", "idempotency_key"],
  "additionalProperties": false
}
```
