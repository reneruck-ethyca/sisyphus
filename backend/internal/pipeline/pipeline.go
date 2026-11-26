// Package pipeline runs a static DAG of nodes, independent of what a node does.
package pipeline

import (
	"context"
	"fmt"
)

type Node struct {
	ID       string
	Needs    []string
	MinNeeds int // 0 = len(Needs)
}

type Result struct {
	ID      string
	Err     error
	Skipped bool
}

// levels groups node ids by topological depth (Kahn's algorithm).
func levels(nodes []Node) ([][]string, error) {
	index := make(map[string]Node, len(nodes))
	for _, n := range nodes {
		if n.ID == "" {
			return nil, fmt.Errorf("node with empty id")
		}
		if _, dup := index[n.ID]; dup {
			return nil, fmt.Errorf("duplicate node id %q", n.ID)
		}
		index[n.ID] = n
	}
	indeg := make(map[string]int, len(nodes))
	dependents := map[string][]string{}
	for _, n := range nodes {
		for _, need := range n.Needs {
			if _, ok := index[need]; !ok {
				return nil, fmt.Errorf("node %q needs unknown node %q", n.ID, need)
			}
			indeg[n.ID]++
			dependents[need] = append(dependents[need], n.ID)
		}
	}
	var out [][]string
	var cur []string
	for _, n := range nodes {
		if indeg[n.ID] == 0 {
			cur = append(cur, n.ID)
		}
	}
	seen := 0
	for len(cur) > 0 {
		out = append(out, cur)
		seen += len(cur)
		var next []string
		for _, id := range cur {
			for _, d := range dependents[id] {
				if indeg[d]--; indeg[d] == 0 {
					next = append(next, d)
				}
			}
		}
		cur = next
	}
	if seen != len(nodes) {
		return nil, fmt.Errorf("dependency cycle")
	}
	return out, nil
}

// Validate: ids unique and non-empty, needs resolve, no cycles.
func Validate(nodes []Node) error {
	_, err := levels(nodes)
	return err
}

// Stages is the node ids by topological level: each stage can run at once (nil on invalid input).
func Stages(nodes []Node) [][]string {
	lv, _ := levels(nodes)
	return lv
}

// Width is the largest number of nodes that can run at once (nodes per topological level).
func Width(nodes []Node) int {
	lv, _ := levels(nodes)
	w := 0
	for _, l := range lv {
		w = max(w, len(l))
	}
	return w
}

// Run calls run for each node once its needs are done, ready nodes in parallel.
// run gets the ids of needs that succeeded and those that didn't. A node whose
// succeeded needs < MinNeeds is Skipped. ctx cancelled: running nodes see it, no new ones start.
// A node failure never cancels its siblings. Run assumes the nodes are valid.
func Run(ctx context.Context, nodes []Node, run func(ctx context.Context, n Node, ok, failed []string) error) []Result {
	results := make(map[string]Result, len(nodes))
	started := make(map[string]bool, len(nodes))
	finished := make(chan Result)
	running := 0

	start := func(n Node) {
		started[n.ID] = true
		var ok, failed []string
		for _, need := range n.Needs {
			if results[need].Err == nil && !results[need].Skipped {
				ok = append(ok, need)
			} else {
				failed = append(failed, need)
			}
		}
		min := n.MinNeeds
		if min == 0 {
			min = len(n.Needs)
		}
		if len(ok) < min {
			results[n.ID] = Result{ID: n.ID, Skipped: true}
			return
		}
		running++
		go func() { finished <- Result{ID: n.ID, Err: run(ctx, n, ok, failed)} }()
	}

	for {
		progressed := true
		for progressed && ctx.Err() == nil {
			progressed = false
			for _, n := range nodes {
				if started[n.ID] || !allDone(n, results) {
					continue
				}
				start(n)
				progressed = true
			}
		}
		if running == 0 {
			break
		}
		r := <-finished
		results[r.ID] = r
		running--
	}

	out := make([]Result, 0, len(nodes))
	for _, n := range nodes {
		r, ok := results[n.ID]
		if !ok {
			r = Result{ID: n.ID, Skipped: true, Err: ctx.Err()}
		}
		out = append(out, r)
	}
	return out
}

func allDone(n Node, results map[string]Result) bool {
	for _, need := range n.Needs {
		if _, ok := results[need]; !ok {
			return false
		}
	}
	return true
}
