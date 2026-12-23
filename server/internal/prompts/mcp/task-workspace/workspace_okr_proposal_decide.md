{{if eq .Lang "ja"}}提案に対するユーザーの明示的な判断を記録します。accept、adjust、snooze（既定 14 日）、mute を指定できます。unmute はユーザーが手動で行う復帰だけに使用し、照会や自動処理で呼び出してはいけません。expected_version は提案の現在の revision と一致する必要があります。同じ確認の再試行は冪等で、別の判断や古い version は拒否されます。{{else if eq .Lang "en"}}Record the user's explicit decision on a proposal: accept, adjust, snooze (14 days by default) or mute. Use unmute only for a manual user recovery, never because of a read or automatic check. expected_version must equal the proposal's current revision. Retrying the same confirmation is idempotent; a different decision or a stale version is rejected.{{else}}记录用户对提案的明确选择：accept、adjust、snooze（默认 14 天）或 mute。unmute 只能用于用户手动恢复，不得因查询或自动检查而调用。expected_version 必须等于提案当前版本；重复同一确认幂等返回，不同决定或过期版本会被拒绝。{{end}}{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["direction_id", "decision"],
  "properties": {
    "direction_id": {"type": "string"},
    "tenure_id": {"type": "string"},
    "proposal_id": {"type": "string"},
    "expected_version": {"type": "integer", "minimum": 1},
    "expected_revision": {"type": "integer", "minimum": 1},
    "decision": {"type": "string", "enum": ["accept", "adjust", "snooze", "mute", "unmute"]},
    "action": {"type": "string", "enum": ["accept", "adjust", "snooze", "mute", "unmute"]},
    "feedback": {"type": "string"},
    "snooze_days": {"type": "integer", "minimum": 0},
    "snooze_until": {"type": "string", "format": "date-time"},
    "idempotency_key": {"type": "string"},
    "unmute": {"type": "boolean"}
  }
}
```
