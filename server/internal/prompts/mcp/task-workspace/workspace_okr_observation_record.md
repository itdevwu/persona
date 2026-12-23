{{if eq .Lang "ja"}}検証済みの測定値を一つ記録し、サーバーに対帳と归因を再計算させます。同じ idempotency_key と同じ内容の再送は既存の成功結果を返し、内容が違えば競合します。collection_authorized が必要です。verified_self、verified_external、delta などの归因値は送信せず、測定時刻、系列、値、標本数、証拠参照だけを渡してください。{{else if eq .Lang "en"}}Record one measured fact and let the server recompute reconciliation and attribution. Repeating the same idempotency_key with identical content returns the earlier success; different content conflicts. Collection authorization is required. Do not send verified_self, verified_external, delta or other attribution claims: pass measurement time, series, value, sample count and artifact references only.{{else}}记录一条已核验观测，并由服务端重新计算对账与归因。相同 idempotency_key 和相同内容的重放返回已有成功结果，同键不同内容返回冲突。需要 collection_authorized。不要提交 verified_self、verified_external、delta 等归因声明，只传测量时间、序列、数值、样本数和产物引用。{{end}}{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["direction_id", "tenure_id", "cycle_id", "observation"],
  "properties": {
    "direction_id": {"type": "string"},
    "tenure_id": {"type": "string"},
    "cycle_id": {"type": "string"},
    "observation": {
      "type": "object",
      "additionalProperties": false,
      "required": ["id", "series_id", "value"],
      "properties": {
        "id": {"type": "string"},
        "series_id": {"type": "string"},
        "value": {"type": "number"},
        "measured_at": {"type": "string", "format": "date-time"},
        "env_fingerprint": {"type": "string"},
        "sample_count": {"type": "integer", "minimum": 0},
        "dispersion": {"type": "number", "minimum": 0},
        "main_commit": {"type": "string"},
        "mainline_order": {"type": "integer", "minimum": 0},
        "branch_ref_delta": {"type": "number"},
        "idempotency_key": {"type": "string"},
        "quality": {"type": "string", "enum": ["verified", "provisional", "suspect", "invalid"]},
        "definition_version": {"type": "string"},
        "missing_before": {"type": "boolean"},
        "artifact_ref": {"type": "string"},
        "ratio": {
          "type": "object",
          "additionalProperties": false,
          "required": ["numerator", "denominator"],
          "properties": {
            "numerator": {"type": "number"},
            "denominator": {"type": "number", "exclusiveMinimum": 0},
            "denominator_id": {"type": "string"},
            "population_id": {"type": "string"}
          }
        }
      }
    }
  }
}
```
