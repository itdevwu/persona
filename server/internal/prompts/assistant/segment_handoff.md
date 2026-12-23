<persona-context kind="context" title="{{if eq .Language "ja"}}会話の続き{{else if eq .Language "zh-Hans"}}接续对话{{else}}Conversation continuity{{end}}" url="">
{{if eq .Language "ja"}}同じ会話の別の実行セッションです。以下の内容を背景として、今回のメッセージに沿って続けてください。根拠のないユーザー待ちは todo_list と agents_list で確認してから判断してください。{{else if eq .Language "zh-Hans"}}这是同一个对话的新运行会话。以下内容只作背景，请按本次消息继续处理。对缺少依据的等用户事项，先用 todo_list 和 agents_list 核实再判断是否受阻。{{else}}This is a new execution session of the same conversation. Use the following as background and continue with the current message. Verify unsupported user waits with todo_list and agents_list before treating them as blocked.{{end}}
{{if .Partial}}{{if eq .Language "ja"}}一部の履歴は利用できません。{{else if eq .Language "zh-Hans"}}部分历史暂不可用。{{else}}Some history is unavailable.{{end}}{{end}}{{if or .FromLauncher .FromModel}}
{{if eq .Language "ja"}}直前の実行環境：{{if .FromLauncher}}ランチャー {{ctx .FromLauncher}}{{end}}{{if and .FromLauncher .FromModel}}、{{end}}{{if .FromModel}}モデル {{ctx .FromModel}}{{end}}。{{else if eq .Language "zh-Hans"}}此前运行环境：{{if .FromLauncher}}启动器 {{ctx .FromLauncher}}{{end}}{{if and .FromLauncher .FromModel}}，{{end}}{{if .FromModel}}模型 {{ctx .FromModel}}{{end}}。{{else}}Previous execution: {{if .FromLauncher}}launcher {{ctx .FromLauncher}}{{end}}{{if and .FromLauncher .FromModel}}, {{end}}{{if .FromModel}}model {{ctx .FromModel}}{{end}}.{{end}}{{end}}
{{with .Sessions}}{{if eq $.Language "ja"}}以前のセッション（新しい順）。詳細が足りない場合は、記載された記録ファイルを直接読むか、conversation_read で履歴を確認してください。{{else if eq $.Language "zh-Hans"}}历史会话（从新到旧）。缺少细节时，可直接查阅列出的记录文件，或用 conversation_read 读取历史。{{else}}Previous sessions (newest first). For missing details, read the listed transcript files directly or use conversation_read.{{end}}
{{range .}}- {{ctx .Engine}} · {{ctx .Session}}{{if .Path}} · {{ctx .Path}}{{end}}
{{end}}{{end}}{{if .Summary}}{{ctx .Summary}}{{end}}
{{range .Recent}}{{.Role}}: {{ctx .Text}}
{{end}}{{if .OpenTodos}}{{ctx .OpenTodos}}
{{end}}{{if .WorkflowProtocols}}{{ctx .WorkflowProtocols}}
{{end}}</persona-context>
{{.Text}}
