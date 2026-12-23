package local

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const (
	agySwarmMembersPath     = ".system_generated/swarm/members.json"
	agyParentMaxHops        = 8
	agyHeadReadLimit        = 64 << 10
	agyHeadMaxLines         = 64
	agySwarmMembersMaxBytes = 256 << 10
)

// agyParentCache memoizes per-scan parent resolution and Swarm roster scans for
// one Agy source instance so sibling lookups stay O(N) across a brain directory.
type agyParentCache struct {
	mu           sync.Mutex
	roots        map[string]string            // brainDir + "\x00" + convID -> root convID
	swarmByBrain map[string]map[string]string // brainDir -> lower(workerID) -> coordinatorID
}

func newAgyParentCache() *agyParentCache {
	return &agyParentCache{
		roots:        map[string]string{},
		swarmByBrain: map[string]map[string]string{},
	}
}

func (c *agyParentCache) reset() {
	if c == nil {
		return
	}
	c.mu.Lock()
	clear(c.roots)
	clear(c.swarmByBrain)
	c.mu.Unlock()
}

func (c *agyParentCache) root(brainDir, convID string) (string, bool) {
	if c == nil {
		return "", false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	id, ok := c.roots[brainDir+"\x00"+convID]
	return id, ok
}

func (c *agyParentCache) setRoot(brainDir, convID, rootID string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.roots[brainDir+"\x00"+convID] = rootID
	c.mu.Unlock()
}

func (c *agyParentCache) swarmWorkers(brainDir string, build func() map[string]string) map[string]string {
	if c == nil {
		return build()
	}
	c.mu.Lock()
	if m, ok := c.swarmByBrain[brainDir]; ok {
		c.mu.Unlock()
		return m
	}
	c.mu.Unlock()

	m := build()
	c.mu.Lock()
	if existing, ok := c.swarmByBrain[brainDir]; ok {
		c.mu.Unlock()
		return existing
	}
	c.swarmByBrain[brainDir] = m
	c.mu.Unlock()
	return m
}

func openRegularFile(path string) (*os.File, bool) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, false
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		f.Close()
		return nil, false
	}
	return f, true
}

func agyIsUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := range 36 {
		c := s[i]
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
			continue
		}
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F') {
			return false
		}
	}
	return true
}

func agyIsIdentChar(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || c == '_'
}

// agyIsSubagentHead matches panebind.IsSubagentHead: built-in subagents and Swarm
// workers open with a SYSTEM_MESSAGE step or an explicit non-user/non-system USER_INPUT.
func agyIsSubagentHead(stepType, stepSource string) bool {
	typ := strings.ToUpper(strings.TrimSpace(stepType))
	src := strings.ToUpper(strings.TrimSpace(stepSource))
	if typ == "SYSTEM_MESSAGE" || typ == "CORTEX_STEP_TYPE_SYSTEM_MESSAGE" {
		return true
	}
	return typ == "USER_INPUT" && src != "" && src != "USER_EXPLICIT" && src != "SYSTEM"
}

// agyExtractSenderUUID extracts a canonical UUID from a `sender=<uuid>` token in a
// subagent or Swarm worker opening message, rejecting task senders like `sender=<uuid>/task-1`.
func agyExtractSenderUUID(content string) string {
	lower := strings.ToLower(content)
	const needle = "sender="
	for off := 0; off < len(lower); {
		idx := strings.Index(lower[off:], needle)
		if idx < 0 {
			return ""
		}
		pos := off + idx
		off = pos + len(needle)
		if pos > 0 && agyIsIdentChar(lower[pos-1]) {
			continue
		}
		if off+36 > len(lower) {
			return ""
		}
		cand := lower[off : off+36]
		if !agyIsUUID(cand) {
			continue
		}
		if off+36 < len(lower) {
			next := lower[off+36]
			if next == '/' || agyIsIdentChar(next) {
				continue
			}
		}
		return cand
	}
	return ""
}

// agyOpeningParent reads the opening step of a transcript and returns any parent UUID
// named via `sender=<uuid>` on a subagent/worker head, plus whether any opening step was present.
func agyOpeningParent(r io.Reader) (string, bool) {
	br := bufio.NewReader(io.LimitReader(r, agyHeadReadLimit))
	for range agyHeadMaxLines {
		line, err := br.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", false
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 && trimmed[0] == '{' {
			var head struct {
				Type    string `json:"type"`
				Source  string `json:"source"`
				Content string `json:"content"`
			}
			if json.Unmarshal(trimmed, &head) == nil && (head.Type != "" || head.Source != "") {
				if !agyIsSubagentHead(head.Type, head.Source) {
					return "", true
				}
				return agyExtractSenderUUID(head.Content), true
			}
		}
		if errors.Is(err, io.EOF) {
			return "", false
		}
	}
	return "", false
}

func agyTranscriptParent(convDir string, openFile func(string) (*os.File, bool)) string {
	for _, rel := range [...]string{AgyTranscriptPath, AgyFullTranscriptPath} {
		f, ok := openFile(filepath.Join(convDir, filepath.FromSlash(rel)))
		if !ok {
			continue
		}
		parent, foundStep := agyOpeningParent(f)
		f.Close()
		if parent != "" {
			return parent
		}
		// Only fall back to transcript_full.jsonl when transcript.jsonl is missing or has no opening step.
		if rel == AgyTranscriptPath && foundStep {
			return ""
		}
	}
	return ""
}

func agyReadSwarmWorkers(r io.Reader, coordID string) []string {
	raw, err := io.ReadAll(io.LimitReader(r, agySwarmMembersMaxBytes+1))
	if err != nil || len(raw) == 0 || len(raw) > agySwarmMembersMaxBytes {
		return nil
	}
	var roster struct {
		Members map[string]struct {
			ConversationID string `json:"conversation_id"`
			Role           string `json:"role"`
		} `json:"members"`
	}
	if json.Unmarshal(raw, &roster) != nil {
		return nil
	}
	coordLower := strings.ToLower(coordID)
	var workers []string
	for _, m := range roster.Members {
		cid := strings.ToLower(strings.TrimSpace(m.ConversationID))
		if !agyIsUUID(cid) || cid == coordLower || strings.EqualFold(strings.TrimSpace(m.Role), "coordinator") {
			continue
		}
		workers = append(workers, cid)
	}
	return workers
}

func agyScanSwarmWorkers(brainDir string, openFile func(string) (*os.File, bool)) map[string]string {
	entries, err := os.ReadDir(brainDir)
	if err != nil {
		return nil
	}
	membersRel := filepath.FromSlash(agySwarmMembersPath)
	out := map[string]string{}
	for _, entry := range entries {
		coordID := entry.Name()
		if !entry.IsDir() || strings.HasPrefix(coordID, ".") {
			continue
		}
		f, ok := openFile(filepath.Join(brainDir, coordID, membersRel))
		if !ok {
			continue
		}
		workers := agyReadSwarmWorkers(f, coordID)
		f.Close()
		for _, workerID := range workers {
			if _, exists := out[workerID]; !exists {
				out[workerID] = coordID
			}
		}
	}
	return out
}

// agyResolveRootConvID walks upward from convID inside brainDir to find the owning root
// conversation ID for built-in subagents, nested subagents, Swarm workers (including
// worker-spawned helpers), and forked Swarm workers listed in members.json.
// Cycles and invalid/non-UUID references fail safe by returning convID unchanged.
func agyResolveRootConvID(brainDir, convID string, openFile func(string) (*os.File, bool), cache *agyParentCache) string {
	if brainDir == "" || convID == "" {
		return convID
	}
	if cached, ok := cache.root(brainDir, convID); ok {
		return cached
	}

	cur := convID
	seen := map[string]bool{strings.ToLower(convID): true}
	cycled := false
	for range agyParentMaxHops {
		next := agyTranscriptParent(filepath.Join(brainDir, cur), openFile)
		if next == "" {
			// Forked Swarm workers copy the coordinator's USER_INPUT and have no opening
			// SYSTEM_MESSAGE; fall back to coordinator swarm/members.json lookup.
			workers := cache.swarmWorkers(brainDir, func() map[string]string {
				return agyScanSwarmWorkers(brainDir, openFile)
			})
			next = workers[strings.ToLower(cur)]
		}
		if next == "" || !agyIsUUID(next) {
			break
		}
		nextLower := strings.ToLower(next)
		if seen[nextLower] {
			cycled = true
			break
		}
		seen[nextLower] = true
		cur = next
	}
	if cycled {
		cur = convID
	}
	cache.setRoot(brainDir, convID, cur)
	return cur
}
