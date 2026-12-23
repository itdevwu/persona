package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
)

// CleanPlan is a dry-run preview of items to be cleaned or archived on a machine.
type CleanPlan struct {
	MachineID    string     `json:"machine_id"`
	MachineName  string     `json:"machine_name"`
	Host         string     `json:"host"`
	DryRun       bool       `json:"dry_run"`
	Categories   []string   `json:"categories"`
	IncludeRev   bool       `json:"include_review"`
	BeforeAvail  uint64     `json:"before_avail"`
	ExpectedFree uint64     `json:"expected_free"`
	Items        []ScanItem `json:"items"`
}

// BuildCleanPlan selects items from a machine's latest scan that match the requested categories and safety policy.
// If categories is empty, all categories are considered. By default only SafetySafe items are selected unless
// includeReview is true or a review category/item was explicitly requested.
func BuildCleanPlan(m *Machine, scan *Scan, categories []string, itemIDs []string, includeReview bool) (*CleanPlan, error) {
	if m == nil {
		return nil, errors.New("没有指定电脑")
	}
	if scan == nil {
		return nil, fmt.Errorf("「%s」还没检查过，请先点「检查」", machineLabel(m))
	}
	wantCat := map[string]bool{}
	for _, c := range categories {
		c = strings.TrimSpace(c)
		if c != "" && c != "all" {
			wantCat[c] = true
		}
	}
	wantID := map[string]bool{}
	for _, id := range itemIDs {
		id = strings.TrimSpace(id)
		if id != "" {
			wantID[id] = true
		}
	}

	// Cold sessions leave the machine (uploaded, then deleted locally), so they are cleaned only
	// when asked for by category or item, never as part of a generic "all safe" cleanup. One
	// `disklessly sessions --apply` run covers every agent, so selecting one session item selects
	// them all and the plan shows what the run really does.
	wantSessions := wantCat[CatColdAgentSession]
	for _, it := range scan.Items {
		if it.Category == CatColdAgentSession && wantID[it.ID] {
			wantSessions = true
		}
	}

	var selected []ScanItem
	var expected uint64
	seenCat := map[string]bool{}
	var cats []string

	for _, it := range scan.Items {
		if it.InUse || (it.Bytes == 0 && it.SessionCnt == 0) {
			continue
		}
		if it.Category == CatColdAgentSession {
			if !wantSessions {
				continue
			}
		} else if len(wantID) > 0 {
			if !wantID[it.ID] {
				continue
			}
		} else {
			if len(wantCat) > 0 && !wantCat[it.Category] {
				continue
			}
			if it.Safety != SafetySafe && !includeReview && len(wantCat) == 0 {
				continue
			}
		}
		if err := CheckSafeCleanTarget(it, scan.RemoteHome); err != nil {
			return nil, err
		}
		selected = append(selected, it)
		expected += it.Bytes
		if !seenCat[it.Category] {
			seenCat[it.Category] = true
			cats = append(cats, it.Category)
		}
	}

	return &CleanPlan{
		MachineID:    m.ID,
		MachineName:  m.Name,
		Host:         m.Host,
		DryRun:       true,
		Categories:   cats,
		IncludeRev:   includeReview,
		BeforeAvail:  scan.Mount.AvailableBytes,
		ExpectedFree: expected,
		Items:        selected,
	}, nil
}

var cachePaths = map[string]string{
	"cache-gobuild":        ".cache/go-build",
	"cache-gomod":          "go/pkg/mod",
	"cache-npm":            ".npm",
	"cache-pnpm":           ".local/share/pnpm/store",
	"cache-pnpm-cache":     ".cache/pnpm",
	"cache-yarn":           ".cache/yarn",
	"cache-pip":            ".cache/pip",
	"cache-uv":             ".cache/uv",
	"cache-cargo-registry": ".cargo/registry",
	"cache-cargo-git":      ".cargo/git",
	"cache-xcode-derived":  "Library/Developer/Xcode/DerivedData",
	"cache-swiftpm":        ".cache/org.swift.swiftpm",
	"cache-clang":          ".cache/clang",
	"cache-gradle":         ".gradle/caches",
	"cache-playwright":     ".cache/ms-playwright",
}

func cachePath(item ScanItem) string {
	if item.ID == "cache-gobuild" && strings.HasSuffix(item.Path, "/Library/Caches/go-build") {
		return "Library/Caches/go-build"
	}
	return cachePaths[item.ID]
}

// CheckSafeCleanTarget binds each action to the exact path the probe can report.
// The machine independently verifies the physical cache directory at execution.
func CheckSafeCleanTarget(item ScanItem, remoteHome string) error {
	var want string
	switch item.ID {
	case "docker-dangling":
		want = "docker://dangling-images"
	case "docker-buildx":
		want = "docker://build-cache"
	case "journalctl-vacuum":
		want = "/var/log/journal"
	case "logs-rotated":
		want = "/var/log"
	case "tmp-stale":
		want = "/tmp"
	default:
		if !validPath(remoteHome) {
			return errors.New("清理前请重新检查这台电脑的主目录")
		}
		switch item.ID {
		case "sessions-cold-claude":
			want = remoteHome + "/.claude/projects"
		case "sessions-cold-codex":
			want = remoteHome + "/.codex/sessions"
		default:
			if rel := cachePath(item); rel != "" {
				if item.CacheID == "" {
					return errors.New("清理前请重新检查这台电脑的缓存目录")
				}
				want = remoteHome + "/" + rel
			}
		}
	}
	if want == "" || item.Path != want {
		return fmt.Errorf("安全红线拦截：清理路径与检查项目不符 (%s)", item.Path)
	}
	return nil
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Only operate relative to the verified directory, including when it is renamed.
const guardedChildDeleteScript = cacheDirectoryScript + `
[ -n "$REL" ] && [ "$P" = "$HOME/$REL" ] && enter_cache "$P" && [ "$cache_id" = "$SCANNED" ] || exit 1
busy=$( { ls -l /proc/[0-9]*/exe; cat /proc/[0-9]*/maps; } 2>/dev/null | awk '{ for (i = 1; i <= NF; i++) if (substr($i, 1, 1) == "/") print $i }' | sort -u )
for c in ./* ./.[!.]* ./..?*; do
  [ -e "$c" ] || [ -L "$c" ] || continue
  r="$PWD/${c#./}"
  if printf '%s\n' "$busy" | awk -v r="$r" 'index($0, r "/") == 1 || $0 == r { f = 1 } END { exit !f }'; then
    printf '@@BUSY %s\n' "$r"
    continue
  fi
  if [ "$REL" = go/pkg/mod ] && [ -d "$c" ] && [ ! -L "$c" ]; then
    (cd -P "$c" && [ "$PWD" = "$r" ] && chmod -R u+w .) || exit 1
  fi
  rm -rf "$c" || exit 1
done`

func toolchainGuardPattern(id string) string {
	switch id {
	case "cache-gomod", "cache-gobuild":
		return "pgrep -x 'go|gopls'"
	case "cache-gradle":
		return "pgrep -f '[G]radleDaemon|[G]radleWrapperMain'"
	case "cache-pnpm", "cache-pnpm-cache":
		return "pgrep -x pnpm"
	case "cache-npm":
		return "pgrep -x 'npm|npx|node-gyp'"
	case "cache-cargo-registry", "cache-cargo-git":
		return "pgrep -x 'cargo|rustc'"
	case "cache-swiftpm", "cache-clang", "cache-xcode-derived":
		return "pgrep -x 'swift|swift-build|swift-test|swift-package|swiftc|clang|xcodebuild'"
	case "cache-pip", "cache-uv":
		return "pgrep -x 'pip|pip3|uv'"
	default:
		return ""
	}
}

// BuildItemCleanScript builds the POSIX shell script that cleans or archives one ScanItem
// while measuring filesystem free bytes before and after via df. sessionExcludes lists transcripts
// (absolute paths or session ids) that cold-session archiving must skip.
func BuildItemCleanScript(item ScanItem, sessionExcludes []string) string {
	var body string
	switch item.ID {
	case "journalctl-vacuum":
		body = "journalctl --vacuum-time=7d"
	case "logs-rotated":
		body = `cd -P /var/log || exit 1
case "$PWD" in /var/log|/private/var/log) ;; *) exit 1 ;; esac
find . -maxdepth 2 -type f \( -name '*.gz' -o -name '*.1' -o -name '*.old' \) -delete`
	case "tmp-stale":
		body = `cd -P /tmp || exit 1
case "$PWD" in /tmp|/private/tmp) ;; *) exit 1 ;; esac
find . -mindepth 1 -maxdepth 1 -user "$(id -u)" \( -name 'go-build*' -o -name 'playwright*' -o -name 'npm-*' -o -name 'pnpm-*' -o -name 'cargo-install*' -o -name 'disklessly-*' -o -mtime +7 \) -exec rm -rf {} +`
	case "docker-dangling":
		body = "docker image prune -f"
	case "docker-buildx":
		body = "docker builder prune -af"
	case "sessions-cold-claude", "sessions-cold-codex":
		// Only the disklessly CLI archives sessions: it uploads first and deletes a transcript
		// only after the upload is committed. There is deliberately no local fallback.
		body = buildSessionArchiveScript(sessionExcludes)
	default:
		qPath := shellQuote(item.Path)
		core := "P=" + qPath + "\nREL=" + shellQuote(cachePath(item)) + "\nSCANNED=" + shellQuote(item.CacheID) + "\n" + guardedChildDeleteScript
		if guard := toolchainGuardPattern(item.ID); guard != "" {
			body = fmt.Sprintf("if %s >/dev/null 2>&1; then printf '@@BUSY %%s\\n' %s; else\n%s\nfi", guard, qPath, core)
		} else {
			body = core
		}
	}

	dfTarget := "/"
	if !strings.HasPrefix(item.Path, "docker://") {
		parent := path.Dir(item.Path)
		if parent != "" && parent != "." {
			dfTarget = parent
		}
	}

	return fmt.Sprintf(`export LC_ALL=C
__dkl_avail() {
  if [ -d "/System/Volumes/Data" ]; then
    df -kP /System/Volumes/Data 2>/dev/null | awk 'NR==2 { printf "%%.0f\n", $4 * 1024 }'
  else
    df -kP "$1" 2>/dev/null | awk 'NR==2 { printf "%%.0f\n", $4 * 1024 }'
  fi
}
__dkl_fs=%s
[ -e "$__dkl_fs" ] || __dkl_fs="/"
__dkl_b=$(__dkl_avail "$__dkl_fs")
(
%s
)
__dkl_rc=$?
__dkl_a=$(__dkl_avail "$__dkl_fs")
echo "@@RC $__dkl_rc"
echo "@@BEFORE_B $__dkl_b"
echo "@@AFTER_B $__dkl_a"
`, shellQuote(dfTarget), body)
}

type cleanScriptOutcome struct {
	beforeBytes uint64
	afterBytes  uint64
	freedBytes  uint64
	busy        []string
	exitCode    int
}

func parseCleanScriptOutput(out string) cleanScriptOutcome {
	res := cleanScriptOutcome{exitCode: -1}
	var beforeOK, afterOK bool
	for _, raw := range strings.Split(out, "\n") {
		line := strings.TrimSpace(raw)
		switch {
		case strings.HasPrefix(line, "@@RC "):
			if code, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, "@@RC "))); err == nil {
				res.exitCode = code
			}
		case strings.HasPrefix(line, "@@BEFORE_B "):
			v, err := strconv.ParseUint(strings.TrimSpace(strings.TrimPrefix(line, "@@BEFORE_B ")), 10, 64)
			if err == nil {
				res.beforeBytes = v
				beforeOK = true
			}
		case strings.HasPrefix(line, "@@AFTER_B "):
			v, err := strconv.ParseUint(strings.TrimSpace(strings.TrimPrefix(line, "@@AFTER_B ")), 10, 64)
			if err == nil {
				res.afterBytes = v
				afterOK = true
			}
		case strings.HasPrefix(line, "@@BUSY "):
			if p := strings.TrimSpace(strings.TrimPrefix(line, "@@BUSY ")); p != "" {
				res.busy = append(res.busy, p)
			}
		}
	}
	if beforeOK && afterOK && res.afterBytes > res.beforeBytes {
		res.freedBytes = res.afterBytes - res.beforeBytes
	}
	return res
}

// ExecuteClean runs a cleanup plan on machine m (or returns the dry-run plan when dryRun is true),
// refreshes the machine's scan afterwards, and appends a CleanRecord to st.History.
func ExecuteClean(
	ctx context.Context,
	runner Runner,
	st *State,
	m *Machine,
	categories []string,
	itemIDs []string,
	includeReview bool,
	dryRun bool,
	sessionExcludes []string,
	now time.Time,
) (*CleanPlan, *CleanRecord, error) {
	if runner == nil {
		runner = DefaultRunner
	}
	if m == nil {
		return nil, nil, errors.New("找不到这台电脑")
	}
	scan := st.Scans[m.ID]
	if scan == nil {
		var err error
		scan, err = ScanMachine(ctx, runner, st, m, now)
		if err != nil {
			return nil, nil, err
		}
	}
	plan, err := BuildCleanPlan(m, scan, categories, itemIDs, includeReview)
	if err != nil {
		return nil, nil, err
	}
	if dryRun {
		return plan, nil, nil
	}
	if len(plan.Items) == 0 {
		return plan, nil, errors.New("现在没有可以删的东西")
	}

	beforeAvail := scan.Mount.AvailableBytes
	var itemResults []CleanItemResult
	var totalFreed uint64
	var firstErr error
	failed := 0
	// One `disklessly sessions --apply` run archives every tool, so it runs once per clean and
	// its report is attributed to each session item by transcript directory.
	var sessionRun *sessionRunOutcome

	for _, it := range plan.Items {
		res := CleanItemResult{
			ID:           it.ID,
			Category:     it.Category,
			Title:        it.Title,
			Path:         it.Path,
			Safety:       it.Safety,
			ScannedBytes: it.Bytes,
		}
		if it.Category == CatColdAgentSession {
			if sessionRun == nil {
				out, err := runner(ctx, m, BuildItemCleanScript(it, sessionExcludes), 30*time.Minute)
				if err != nil {
					return plan, nil, err
				}
				o := parseSessionRun(out)
				sessionRun = &o
			}
			if err := sessionRun.err(); err != nil {
				res.Error = err.Error()
				res.Note = "没有搬：" + err.Error()
				firstErr = cmp.Or(firstErr, err)
				failed++
			} else {
				n, bytes := sessionRun.report.archivedUnder(it.Path, it.RealPath)
				skipped, referenced := sessionRun.report.skippedUnder(it.Path, it.RealPath)
				res.FreedBytes = bytes
				res.Note = fmt.Sprintf("已把 %d 个一周没动的对话搬到网盘（%s）", n, FormatBytes(bytes))
				if skipped > 0 {
					res.Note += fmt.Sprintf("，跳过 %d 个（其中 %d 个还在用）", skipped, referenced)
				}
				totalFreed += bytes
			}
			itemResults = append(itemResults, res)
			continue
		}

		script := BuildItemCleanScript(it, nil)
		out, err := runner(ctx, m, script, 180*time.Second)
		if err != nil {
			return plan, nil, err
		}
		outcome := parseCleanScriptOutput(out)
		if outcome.exitCode != 0 {
			err := fmt.Errorf("%s 清理失败（%d），请重新检查后再试", it.Title, outcome.exitCode)
			res.Error = err.Error()
			firstErr = cmp.Or(firstErr, err)
			failed++
			itemResults = append(itemResults, res)
			continue
		}
		if len(outcome.busy) > 0 {
			res.Note = fmt.Sprintf("跳过 %d 个正在用的", len(outcome.busy))
		}
		res.FreedBytes = outcome.freedBytes
		res.SkippedInUse = outcome.busy
		totalFreed += res.FreedBytes
		itemResults = append(itemResults, res)
	}
	if sessionRun != nil && sessionRun.err() == nil {
		// The run also archives agents without a scan item (pi, Gemini, Qwen, …): record them too.
		var dirs []string
		for _, it := range plan.Items {
			if it.Category == CatColdAgentSession {
				dirs = append(dirs, it.Path, it.RealPath)
			}
		}
		if n, bytes := sessionRun.report.archivedOutside(dirs); n > 0 {
			itemResults = append(itemResults, CleanItemResult{
				ID: "sessions-cold-other", Category: CatColdAgentSession, Title: "其他 AI 助手的旧对话",
				Safety: SafetySafe, FreedBytes: bytes,
				Note: fmt.Sprintf("这一次还顺带搬走了 %d 个其他 AI 助手的旧对话（%s）", n, FormatBytes(bytes)),
			})
			totalFreed += bytes
		}
	}
	if failed == len(itemResults) && firstErr != nil {
		// Nothing was cleaned: surface the refusal instead of recording an empty success.
		return plan, nil, firstErr
	}

	// Keep the new scan intact even when space usage did not decrease.
	afterAvail := beforeAvail
	if postScan, err := ScanMachine(ctx, runner, st, m, now); err == nil {
		afterAvail = postScan.Mount.AvailableBytes
	}

	recID := fmt.Sprintf("clean-%s-%d", m.ID, now.UnixNano()/1e6)
	summary := fmt.Sprintf("%s → %s (+%s)", FormatBytes(beforeAvail), FormatBytes(afterAvail), FormatBytes(totalFreed))
	rec := &CleanRecord{
		ID:          recID,
		MachineID:   m.ID,
		MachineName: cmp.Or(m.Name, m.Host),
		Host:        m.Host,
		Categories:  plan.Categories,
		BeforeAvail: beforeAvail,
		AfterAvail:  afterAvail,
		PlannedFree: plan.ExpectedFree,
		FreedBytes:  totalFreed,
		Items:       itemResults,
		Summary:     summary,
		CreatedAt:   now,
	}
	if sessionRun != nil && sessionRun.ran {
		// Sessions moved to the cloud: the cold index is out of date whatever the scan cadence.
		_, _ = RefreshColdIndex(ctx, runner, st, m, now)
	}
	if sessionRun != nil && sessionRun.err() == nil {
		rec.Referenced = sessionRun.report.referenced()
		rec.RefsFound = sessionRun.refsFound
		rec.Moved = len(sessionRun.report.Archived)
		if rec.Moved > 0 {
			rec.Summary += fmt.Sprintf(" · 搬走 %d 个对话", rec.Moved)
		}
		if rec.Referenced > 0 {
			rec.Summary += fmt.Sprintf(" · 留下 %d 个还在用的对话", rec.Referenced)
		}
	}
	st.History = slices.Insert(st.History, 0, rec)
	if len(st.History) > maxHistoryItems {
		st.History = st.History[:maxHistoryItems]
	}
	plan.DryRun = false
	return plan, rec, nil
}
