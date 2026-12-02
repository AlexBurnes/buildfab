package tui

import (
	"fmt"
	"strings"
	"sync"

	"github.com/AlexBurnes/buildfab/pkg/buildfab"
	"github.com/rivo/tview"
)

type node struct {
	Label        string  `json:"label"`
	Dependencies string  `json:"deps,omitempty"`
	State        string  `json:"state"`
	Step         bool    `json:"step,omitempty"`
	Children     []*node `json:"children,omitempty"`
}
type progress struct {
	sync.Mutex
	roots    []*node
	jobs     map[*buildfab.JobNode]*node
	steps    map[*buildfab.ExecutableStep]*node
	revision uint64
}

func newProgress(name string) *progress {
	direct := &node{Label: name, State: "pending", Step: true}
	return &progress{roots: []*node{direct}, steps: map[*buildfab.ExecutableStep]*node{nil: direct}}
}
func (p *progress) Plan(d *buildfab.HierarchicalDAG) {
	p.Lock()
	defer p.Unlock()
	p.jobs = make(map[*buildfab.JobNode]*node)
	p.steps = make(map[*buildfab.ExecutableStep]*node)
	var copyJob func(*buildfab.JobNode) *node
	copyJob = func(j *buildfab.JobNode) *node {
		n := &node{Label: j.DisplayName, State: "pending"}
		p.jobs[j] = n
		var deps []string
		for _, id := range j.Dependencies {
			name := id
			if dep := d.GetJob(id); dep != nil {
				name = dep.DisplayName
			}
			deps = append(deps, name)
		}
		n.Dependencies = strings.Join(deps, ", ")
		for _, child := range j.ChildJobs {
			n.Children = append(n.Children, copyJob(child))
		}
		// The executor dispatches child jobs OR the job's own steps.
		if len(n.Children) == 0 {
			for i := range j.Steps {
				step := &j.Steps[i]
				leaf := &node{Label: step.DisplayName, State: "pending", Step: true}
				p.steps[step] = leaf
				n.Children = append(n.Children, leaf)
			}
		}
		return n
	}
	p.roots = nil
	for _, j := range d.RootJobs {
		p.roots = append(p.roots, copyJob(j))
	}
	p.revision++
}
func (p *progress) JobProgress(j *buildfab.JobNode, status buildfab.JobExecutionStatus) {
	p.Lock()
	defer p.Unlock()
	if n := p.jobs[j]; n != nil {
		n.State = status.String()
		if status == buildfab.JobExecutionStatusSkipped || status == buildfab.JobExecutionStatusSkippedCondition || status == buildfab.JobExecutionStatusError {
			n.skipPending()
		}
		p.revision++
	}
}

// The executor can finish a parent without emitting events for every descendant.
func (n *node) skipPending() {
	for _, child := range n.Children {
		if child.State == "pending" {
			child.State = "skipped"
		}
		child.skipPending()
	}
}
func (n *node) closeUnfinished(parentState string) {
	switch n.State {
	case "pending":
		n.State = "skipped"
	case "running":
		n.State = parentState
	}
	for _, child := range n.Children {
		child.closeUnfinished(parentState)
	}
}

func (p *progress) StepProgress(s *buildfab.ExecutableStep, status buildfab.StepStatus) {
	p.Lock()
	defer p.Unlock()
	if n := p.steps[s]; n != nil {
		n.State = status.String()
		if status != buildfab.StepStatusRunning && status != buildfab.StepStatusPending {
			// An interrupted container may never send its final frame.
			for _, child := range n.Children {
				child.closeUnfinished(n.State)
			}
		}
		p.revision++
	}
}
func (p *progress) finish(failed bool) {
	p.Lock()
	defer p.Unlock()
	// Fail-fast and skipped parent jobs leave descendants without a terminal callback.
	for _, n := range p.jobs {
		if n.State == "pending" {
			n.State = "skipped"
		}
	}
	for key, n := range p.steps {
		if n.State == "pending" || n.State == "running" {
			n.State = "skipped"
			if key == nil && failed {
				n.State = "error"
			}
		}
	}
	p.revision++
}

var marks = map[string]string{
	"pending": "[::d]○", "running": "[::b]▶", "ok": "[green]✓", "error": "[red::b]✗",
	"warn": "[yellow]!", "partial": "[yellow]◐", "skipped": "[::d]↷", "skipped_condition": "[::d]↷",
}

type treeView struct {
	text, current    string
	done, total, row int
	revision         uint64
}

func (p *progress) view(previous treeView) treeView {
	p.Lock()
	defer p.Unlock()
	if previous.text != "" && previous.revision == p.revision {
		return previous
	}
	v := treeView{revision: p.revision}
	var count func(*node)
	count = func(n *node) {
		if n.Step {
			v.total++
			if n.State != "pending" && n.State != "running" {
				v.done++
			}
		}
		for _, child := range n.Children {
			count(child)
		}
	}
	for _, root := range p.roots {
		count(root)
	}
	var out strings.Builder
	line := 0
	foundLeaf := false
	var draw func(*node, string, string)
	draw = func(n *node, indent, path string) {
		if path != "" && !strings.HasSuffix(path, " / "+n.Label) && path != n.Label {
			path += " / " + n.Label
		} else if path == "" {
			path = n.Label
		}
		if n.State == "running" && (v.current == "" || (len(n.Children) == 0 && !foundLeaf)) {
			foundLeaf = len(n.Children) == 0
			v.current = path
			v.row = line
		}
		expanded := n.State == "running" || n.State == "error" || n.State == "warn" || n.State == "partial"
		branch := ""
		if len(n.Children) > 0 {
			if expanded {
				branch = "▾ "
			} else {
				branch = "▸ "
			}
		}
		fmt.Fprintf(&out, "%s%s %s%s", indent, marks[n.State], branch, tview.Escape(n.Label))
		if n.Dependencies != "" {
			fmt.Fprintf(&out, " [-::Bd]← %s", tview.Escape(n.Dependencies))
		}
		out.WriteString("[-::-]\n")
		line++
		if expanded {
			for _, child := range n.Children {
				draw(child, indent+"  ", path)
			}
		}
	}
	for _, n := range p.roots {
		draw(n, "", "")
	}
	v.text = out.String()
	return v
}
