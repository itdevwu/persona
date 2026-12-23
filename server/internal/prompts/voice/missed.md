{{- /* What the voice model does next when its search found nothing (after the tool's own answer), when it searched past its
one more look (.Skipped: this search was not made), or when it called a tool there is not (.Unsupported) (#38335): one
more look or one handover, then what came of it. Data: VoiceMissed. */ -}}
{{- if .Unsupported -}}
There is no tool {{.Unsupported}} here, so nothing was done. Do not call it again. If the user asked for it and you have not handed it over yet, hand it over once with {{.Hand}}; if you have, wait for its result.
{{- else if .Skipped -}}
Not searched: two searches for this request already found nothing. Do not search again for it. If you have not handed it over yet, hand it over once with {{.Hand}}; if you have, wait for its result.
{{- else if .Last -}}
Nothing found again. Do not search again for this request. If you have not handed it over yet and the conversation could find it (it reaches the user's phone, calendar, mail and the web), hand it over once with {{.Hand}}; if it could not, tell the user that nothing was found.
{{- else -}}
Nothing found is not the answer yet. Either search once more in other words, or, when it is not something the knowledge base would hold (a place, the calendar, the phone, the web), hand it over once with {{.Hand}}.
{{- end}} Until a result comes back, do not say that it was found or done; then tell the user what came back, or what is in the way.
