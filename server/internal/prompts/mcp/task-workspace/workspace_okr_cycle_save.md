{{if eq .Lang "ja"}}方向の OKR 周期と指標・環境系列の定義を作成または更新します。新規作成では expected_revision を 0 にし、更新では現在の revision を指定してください。status を active にするには target_accepted が必要です。指標の baseline、target、definition_version と、系列の env_fingerprint、role を明示します。归因結果や delta を送信しても受け付けられません。{{else if eq .Lang "en"}}Create or update a direction OKR cycle and its metric and environment-series definitions. Use expected_revision 0 to create and the current revision to update. Activating a cycle requires target_accepted. Give each metric its baseline, target and definition_version, and each series its env_fingerprint and role. Producer-supplied attribution state or delta values are not accepted.{{else}}创建或更新方向 OKR 周期及其指标、环境序列定义。新建时 expected_revision 为 0，更新时传入当前 revision。激活周期需要 target_accepted。请明确指标的 baseline、target、definition_version，以及序列的 env_fingerprint 和 role。不接受上报方自报的归因状态或 delta。{{end}}{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["direction_id", "cycle", "metrics"],
  "properties": {
    "direction_id": {"type": "string"},
    "tenure_id": {"type": "string"},
    "expected_revision": {"type": "integer", "minimum": 0},
    "cycle": {
      "type": "object",
      "additionalProperties": false,
      "required": ["id", "title", "phase", "status", "period_start", "period_end"],
      "properties": {
        "id": {"type": "string"},
        "title": {"type": "string"},
        "objective": {"type": "string"},
        "phase": {"type": "string", "enum": ["planning", "tracking", "review", "closed"]},
        "status": {"type": "string", "enum": ["draft", "active", "paused", "completed", "archived"]},
        "period_start": {"type": "string", "format": "date-time"},
        "period_end": {"type": "string", "format": "date-time"},
        "previous_cycle_id": {"type": "string"}
      }
    },
    "metrics": {
      "type": "array",
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["id", "title", "direction", "definition_version"],
        "properties": {
          "id": {"type": "string"},
          "title": {"type": "string"},
          "unit": {"type": "string"},
          "statistic": {"type": "string"},
          "direction": {"type": "string", "enum": ["lower_is_better", "higher_is_better"]},
          "baseline": {"type": "number"},
          "target": {"type": "number"},
          "budget_limit": {"type": "number"},
          "definition_version": {"type": "string"},
          "ratio_scope": {
            "type": "object",
            "additionalProperties": false,
            "required": ["numerator_id", "denominator_id"],
            "properties": {
              "numerator_id": {"type": "string"},
              "denominator_id": {"type": "string"},
              "population_id": {"type": "string"}
            }
          },
          "noise_policy": {
            "type": "object",
            "additionalProperties": false,
            "properties": {
              "absolute_threshold": {"type": "number", "minimum": 0},
              "relative_threshold": {"type": "number", "minimum": 0},
              "min_sample_count": {"type": "integer", "minimum": 0},
              "confirmation_windows": {"type": "integer", "minimum": 0}
            }
          }
        }
      }
    },
    "series": {
      "type": "array",
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["id", "metric_id", "env_fingerprint", "role"],
        "properties": {
          "id": {"type": "string"},
          "metric_id": {"type": "string"},
          "env_fingerprint": {"type": "string"},
          "role": {"type": "string", "enum": ["primary", "control", "history"]},
          "baseline_observation_id": {"type": "string"},
          "expected_cadence": {"type": "integer", "minimum": 0}
        }
      }
    }
  }
}
```
