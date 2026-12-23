{{if eq .Lang "ja"}}方向任期の四つの権限を個別に更新します。ui_visible、target_accepted、collection_authorized、alerts_subscribed は独立で、一つを変更しても他の値は変わりません。変更しないフィールドは省略してください。expected_revision を指定すると楽観的同時実行制御になります。unmute=true は権限ではなく、ユーザーが明示した永続静默からの復帰コマンドです。{{else if eq .Lang "en"}}Update one or more of a direction tenure's four independent controls. ui_visible, target_accepted, collection_authorized and alerts_subscribed never imply one another. Omit fields that must stay unchanged. Supplying expected_revision enables optimistic concurrency checking. unmute=true is not a fifth control; it is an explicit user-requested recovery from durable guidance mute.{{else}}独立更新方向任期的四项权限。ui_visible、target_accepted、collection_authorized、alerts_subscribed 互不联动；不需要修改的字段请省略。传入 expected_revision 时启用乐观并发校验。unmute=true 不是第五项权限，而是用户明确要求解除持久静默的恢复命令。{{end}}{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["direction_id"],
  "properties": {
    "direction_id": {"type": "string"},
    "tenure_id": {"type": "string"},
    "expected_revision": {"type": "integer", "minimum": 0},
    "ui_visible": {"type": "boolean"},
    "target_accepted": {"type": "boolean"},
    "collection_authorized": {"type": "boolean"},
    "alerts_subscribed": {"type": "boolean"},
    "unmute": {"type": "boolean"}
  }
}
```
