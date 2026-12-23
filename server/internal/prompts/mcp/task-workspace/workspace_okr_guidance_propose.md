{{if eq .Lang "ja"}}証拠に裏付けられた方向 OKR の草案、調整提案、または次期提案を作成またはその場で更新します。fingerprint が同じ証拠は再提案されず、無応答のユーザーへの追送もありません。snooze 中または mute 中は提案が抑制されます。校正では、ユーザーが調整を明示的に求めた場合を除き、目標の引き下げ、予算の緩和、基準値の再設定はできません。{{else if eq .Lang "en"}}Create or update in place one evidence-backed initial target draft, calibration or next-cycle proposal. The same evidence fingerprint is never proposed twice, ignored proposals are not chased, and snoozed or muted directions suppress proactive suggestions. Calibration may not lower targets, relax budgets or reset baselines unless the user explicitly requested an adjustment.{{else}}创建或就地更新一份有证据支撑的初始目标草案、校准建议或换期提案。同一证据指纹不会重复主动提出，用户未回应时不会追发；冷却或静默期间会抑制主动建议。除非用户明确要求调整，校准不得降低目标、放宽预算或重设基线。{{end}}{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["direction_id", "kind"],
  "properties": {
    "direction_id": {"type": "string"},
    "tenure_id": {"type": "string"},
    "proposal_id": {"type": "string"},
    "kind": {"type": "string", "enum": ["initial_draft", "calibration", "next_cycle"]},
    "expected_revision": {"type": "integer", "minimum": 0},
    "expected_version": {"type": "integer", "minimum": 0},
    "expected_cycle_revision": {"type": "integer", "minimum": 0},
    "evidence_fingerprint": {"type": "string"},
    "evidence_refs": {"type": "array", "items": {"type": "string"}},
    "evidence_summary": {"type": "string"},
    "source_cycle_id": {"type": "string"},
    "expires_at": {"type": "string", "format": "date-time"},
    "draft_only": {"type": "boolean"},
    "draft": {"type": "object"},
    "cycle": {"type": "object"},
    "metrics": {"type": "array", "items": {"type": "object"}},
    "series": {"type": "array", "items": {"type": "object"}}
  }
}
```
