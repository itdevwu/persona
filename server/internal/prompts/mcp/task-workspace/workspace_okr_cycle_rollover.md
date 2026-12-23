{{if eq .Lang "ja"}}達成レビュー後の周期を遷移します。archive_and_start_next、archive_only、keep_observing から選べます。archive_and_start_next では、旧周期の归档、有効ポインタの切り替え、新周期の保存を一つの原子コミットで行い、新周期の準備に失敗した場合は旧周期を変更しません。expected_revision には旧周期の現在の revision を指定します。{{else if eq .Lang "en"}}Transition a cycle after its achievement review using archive_and_start_next, archive_only or keep_observing. archive_and_start_next commits archival of the old cycle, the active-pointer switch and the new cycle together; if the next cycle cannot be prepared, the old cycle remains unchanged. expected_revision is the old cycle's current revision.{{else}}在达成复核后执行周期迁移：archive_and_start_next、archive_only 或 keep_observing。archive_and_start_next 在单次原子提交中完成旧周期归档、活跃指针切换和新周期写入；新周期准备失败时旧周期保持原状。expected_revision 为旧周期当前版本。{{end}}{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["direction_id", "cycle_id", "expected_revision", "action"],
  "properties": {
    "direction_id": {"type": "string"},
    "tenure_id": {"type": "string"},
    "cycle_id": {"type": "string"},
    "expected_revision": {"type": "integer", "minimum": 1},
    "action": {"type": "string", "enum": ["archive_and_start_next", "archive_only", "keep_observing"]},
    "review_confirmed": {"type": "boolean"},
    "idempotency_key": {"type": "string"},
    "next_cycle": {"type": "object"},
    "next": {"type": "object"},
    "cycle": {"type": "object"},
    "metrics": {"type": "array", "items": {"type": "object"}},
    "series": {"type": "array", "items": {"type": "object"}}
  }
}
```
