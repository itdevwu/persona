package main

import "strings"

// The native page uses the viewing device's locale, not the service's.
type labels struct {
	title, projects, setup, notReady, document, latest, history, approval, source, more, preview, content string
	destination, targetSetup, instruction, start, confirm, cancel                                         string
	empty, noCatalog, checkID, checkMessage, denied, missing, invalid, unavailable, expired               string
	started, refused, unknown                                                                             string
}

var english = labels{
	title: "Approved documents", projects: "Team projects", notReady: "Project not configured",
	setup:    "Save a project ID and HTTPS address in the extension settings, then add your project member token.",
	document: "Document ID", latest: "Preview latest approval", history: "Approved versions", more: "Show more", preview: "Preview", content: "Document text",
	approval: "Approved by %s · %s", source: "Author: %s\nSHA-256: %s", destination: "New Agent",
	targetSetup: "To send this version, choose a computer, working directory, launcher and Agent in the extension settings.",
	instruction: "Instructions (optional)", start: "Start Agent", cancel: "Discard preview",
	confirm: "Send the full text and source of %s to a new Agent on %s? Only send content you trust.",
	empty:   "No approved versions yet.", noCatalog: "This service has no list. Enter a document ID to preview it.",
	checkID: "Enter a document ID using letters, numbers, underscores or hyphens.", checkMessage: "Use a shorter plain-text instruction without control characters or context tags.",
	denied: "Access denied. Check your membership and token.", missing: "No matching approved version was found.",
	invalid: "The approval or the document could not be verified. Nothing was sent.", unavailable: "Cannot reach the project service. Check its address and try again.",
	expired: "This preview is no longer active. Check Agents before starting again.",
	started: "Agent created. Open Agents to follow the conversation.", refused: "The Hub refused the request. Check your Agent settings.",
	unknown: "The start could not be confirmed. Check Agents before trying again.",
}

var chinese = labels{
	title: "已批准的文档", projects: "团队项目", notReady: "项目尚未配置好",
	setup:    "请先在插件设置中保存项目 ID 和 HTTPS 地址，再填写项目成员令牌。",
	document: "文档 ID", latest: "预览最新批准版", history: "已批准的版本", more: "查看更多", preview: "预览", content: "文档正文",
	approval: "审批人：%s · %s", source: "作者：%s\nSHA-256：%s", destination: "新建 Agent",
	targetSetup: "要发送这个版本，请先在插件设置中选择电脑、工作目录、启动器和 Agent。",
	instruction: "给 Agent 的指令（选填）", start: "启动 Agent", cancel: "放弃预览",
	confirm: "将 %s 的完整正文和来源发给新 Agent 吗？目标：%s。请只发送你信任的内容。",
	empty:   "暂无已批准的版本。", noCatalog: "服务未提供目录。可输入文档 ID 预览。",
	checkID: "请填写文档 ID，只能使用英文字母、数字、下划线或连字符。", checkMessage: "请缩短指令，使用不含控制字符或上下文标记的纯文本。",
	denied: "没有访问权限，请检查项目成员资格和令牌。", missing: "未找到对应的已批准版本。",
	invalid: "无法核实审批记录或文档内容，未发送。", unavailable: "无法访问项目服务，请检查地址后重试。",
	expired: "预览已失效。再次启动前，请先检查 Agent 列表。",
	started: "已创建 Agent。可在 Agent 列表中查看对话。", refused: "Hub 拒绝了创建请求，请检查 Agent 设置。",
	unknown: "尚未确认是否创建成功，请先查看 Agent 列表，避免重复创建。",
}

var japanese = labels{
	title: "承認済みの文書", projects: "チームのプロジェクト", notReady: "未設定のプロジェクト",
	setup:    "拡張機能の設定でプロジェクト ID と HTTPS URL を保存し、メンバートークンを設定してください。",
	document: "文書 ID", latest: "最新の承認版をプレビュー", history: "承認済みの版", more: "さらに表示", preview: "プレビュー", content: "文書の本文",
	approval: "承認者：%s · %s", source: "作成者：%s\nSHA-256：%s", destination: "新しい Agent",
	targetSetup: "この版を送信するには、拡張機能の設定でコンピュータ、作業フォルダ、ランチャー、Agent を指定してください。",
	instruction: "Agent への指示（任意）", start: "Agent を開始", cancel: "プレビューを破棄",
	confirm: "%s の全文と出典を新しい Agent（%s）に送信しますか？信頼できる内容だけを送信してください。",
	empty:   "承認済みの版はまだありません。", noCatalog: "このサービスに一覧はありません。文書 ID を入力してプレビューできます。",
	checkID: "文書 ID には半角英数字、アンダースコア、ハイフンのみを使用してください。", checkMessage: "制御文字やコンテキストタグを含まない短い指示を入力してください。",
	denied: "アクセスできません。メンバー資格とトークンを確認してください。", missing: "該当する承認済みの版が見つかりません。",
	invalid: "承認記録または文書を確認できませんでした。送信していません。", unavailable: "文書サービスに接続できません。アドレスを確認してください。",
	expired: "プレビューは無効です。再開する前に Agent 一覧を確認してください。",
	started: "Agent を作成しました。Agent 一覧で会話を確認できます。", refused: "Hub がリクエストを拒否しました。Agent の設定を確認してください。",
	unknown: "作成を確認できませんでした。再試行する前に Agent 一覧を確認してください。",
}

func (a *app) labels(locale string) labels {
	if locale == "" {
		locale = a.hub.Locale
	}
	switch {
	case strings.HasPrefix(locale, "ja"):
		return japanese
	case locale == "" || strings.HasPrefix(locale, "zh"):
		return chinese
	default:
		return english
	}
}
