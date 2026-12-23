package telemetry

import (
	"encoding/json"
	"fmt"

	"github.com/wangzw/devflow/internal/ledger"
)

const (
	overhead     = "overhead"
	link         = "link"
	unattributed = "unattributed"

	maxAgentDepth = 16
)

type linkKey struct {
	kind string
	ref  string
}

type linkTable map[linkKey]ledger.LinkID

type agentRefs struct {
	parentAgentID string
	workflowRunID string
}

type agentLookup func(runID RunID, agentID string) (agentRefs, bool, error)

type attribution struct {
	attributed string
	linkID     ledger.LinkID
}

type attributionDelta struct {
	attribution attribution
	sign        int64
}

func linkTableFromLinks(links []ledger.AgentLink) linkTable {
	table := make(linkTable, len(links))
	for _, entry := range links {
		if !entry.RemovedAt.IsZero() {
			continue
		}
		table[linkKey{kind: entry.Kind, ref: entry.Ref}] = entry.ID
	}
	return table
}

func applyLinkChange(table linkTable, change ledger.Change) error {
	switch change.Kind {
	case ledger.ChangeAgentLinked, ledger.ChangeAgentUnlinked:
	default:
		return nil
	}
	var data ledger.AgentLinkData
	if err := json.Unmarshal(change.Data, &data); err != nil {
		return fmt.Errorf("telemetry: decoding agent link change %d: %w", change.Seq, err)
	}
	if (data.Kind != ledger.LinkWorkflow && data.Kind != ledger.LinkAgent) || data.Ref == "" {
		return fmt.Errorf("telemetry: agent link change %d has invalid kind %q or empty ref", change.Seq, data.Kind)
	}
	key := linkKey{kind: data.Kind, ref: data.Ref}
	id := ledger.LinkID(change.Ref)
	if change.Kind == ledger.ChangeAgentLinked {
		table[key] = id
		return nil
	}
	if current, ok := table[key]; ok && current == id {
		delete(table, key)
	}
	return nil
}

func resolveAttribution(links linkTable, lookup agentLookup, runID RunID, agentID, workflowRunID string) (attribution, error) {
	workflows := make([]string, 0, 4)
	if workflowRunID != "" {
		workflows = append(workflows, workflowRunID)
	}
	if agentID != "" {
		if id, ok := links[linkKey{kind: ledger.LinkAgent, ref: agentID}]; ok {
			return attribution{attributed: link, linkID: id}, nil
		}
		visited := map[string]struct{}{agentID: {}}
		current := agentID
		depth := 0
		for lookup != nil {
			refs, found, err := lookup(runID, current)
			if err != nil {
				return attribution{}, err
			}
			if !found {
				break
			}
			if refs.workflowRunID != "" {
				workflows = append(workflows, refs.workflowRunID)
			}
			parent := refs.parentAgentID
			if parent == "" || depth >= maxAgentDepth {
				break
			}
			if _, seen := visited[parent]; seen {
				break
			}
			visited[parent] = struct{}{}
			depth++
			if id, ok := links[linkKey{kind: ledger.LinkAgent, ref: parent}]; ok {
				return attribution{attributed: link, linkID: id}, nil
			}
			current = parent
		}
	}
	seenWorkflows := make(map[string]struct{}, len(workflows))
	for _, workflow := range workflows {
		if _, seen := seenWorkflows[workflow]; seen {
			continue
		}
		seenWorkflows[workflow] = struct{}{}
		if id, ok := links[linkKey{kind: ledger.LinkWorkflow, ref: workflow}]; ok {
			return attribution{attributed: link, linkID: id}, nil
		}
	}
	if agentID == "" {
		return attribution{attributed: overhead}, nil
	}
	return attribution{attributed: unattributed}, nil
}

func requestTokens(attrs map[string]any) Tokens {
	return Tokens{
		Input:         attrJSONInt(attrs, "input_tokens"),
		Output:        attrJSONInt(attrs, "output_tokens"),
		CacheRead:     attrJSONInt(attrs, "cache_read_tokens"),
		CacheCreation: attrJSONInt(attrs, "cache_creation_tokens"),
	}
}

func attributionDeltas(old, new attribution) []attributionDelta {
	zero := attribution{}
	if old == new {
		return nil
	}
	out := make([]attributionDelta, 0, 2)
	if old != zero {
		out = append(out, attributionDelta{attribution: old, sign: -1})
	}
	if new != zero {
		out = append(out, attributionDelta{attribution: new, sign: 1})
	}
	return out
}
