package node

import "github.com/nwverse/persona/server/internal/node/codexrewrite"

func scanOpenRollouts(processes []codexProcess) (map[int][]string, bool) {
	pids := make([]int, 0, len(processes))
	for _, p := range processes {
		if p.pid > 0 {
			pids = append(pids, p.pid)
		}
	}
	return codexrewrite.ScanOpenRollouts(pids, func() (map[int][]string, bool) { return scanOpenRolloutsOS(processes) })
}

type writerSnapshotDecision struct{ retry, incomplete bool }

func (n *Node) writerSnapshotDecision(pass *codexListPass) writerSnapshotDecision {
	if n.codices == nil {
		return writerSnapshotDecision{}
	}
	n.codices.mu.Lock()
	defer n.codices.mu.Unlock()
	if pass == nil || pass.writers == nil {
		return writerSnapshotDecision{incomplete: n.codices.writers.Incomplete(n.codices.writerScan, nil)}
	}
	current := n.codices.writers
	return writerSnapshotDecision{
		retry:      pass.writers.ReplacedBy(current),
		incomplete: current.Incomplete(n.codices.writerScan, pass.writers),
	}
}
