package tui

import (
	"fmt"
	"strings"
	"sync"

	"github.com/AlexBurnes/buildfab/pkg/buildfab"
	"github.com/rivo/tview"
)

type node struct {
	label, dependencies, state string
	steps, jobs                []*node
}
type progress struct {
	sync.Mutex
	roots    []*node
	jobs     map[*buildfab.JobNode]*node
	steps    map[*buildfab.ExecutableStep]*node
	revision uint64
}

func newProgress(name string) *progress {
	direct := &node{label: name, state: "pending"}
	return &progress{roots: []*node{direct}, steps: map[*buildfab.ExecutableStep]*node{nil: direct}}
}
func (p *progress) Plan(d *buildfab.HierarchicalDAG) {
	p.Lock()
	defer p.Unlock()
	p.jobs = make(map[*buildfab.JobNode]*node)
	p.steps = make(map[*buildfab.ExecutableStep]*node)
	var copyJob func(*buildfab.JobNode) *node
	copyJob = func(j *buildfab.JobNode) *node {
		n := &node{label: j.DisplayName, state: "pending"}
		p.jobs[j] = n
		var deps []string
		for _, id := range j.Dependencies {
			name := id
			if dep := d.GetJob(id); dep != nil {
				name = dep.DisplayName
			}
			deps = append(deps, name)
		}
		n.dependencies = strings.Join(deps, ", ")
		for _, child := range j.ChildJobs {
			n.jobs = append(n.jobs, copyJob(child))
		}
		// The executor dispatches child jobs OR the job's own steps.
		if len(n.jobs) == 0 {
			for i := range j.Steps {
				step := &j.Steps[i]
				leaf := &node{label: step.DisplayName, state: "pending"}
				p.steps[step] = leaf
				n.steps = append(n.steps, leaf)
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
		n.state = status.String()
		if status == buildfab.JobExecutionStatusSkipped || status == buildfab.JobExecutionStatusSkippedCondition || status == buildfab.JobExecutionStatusError {
			n.skipPending()
		}
		p.revision++
	}
}

// The executor can finish a parent without emitting events for every descendant.
func (n *node) skipPending() {
	for _, step := range n.steps {
		if step.state == "pending" {
			step.state = "skipped"
		}
	}
	for _, child := range n.jobs {
		if child.state == "pending" {
			child.state = "skipped"
			child.skipPending()
		}
	}
}
func (p *progress) StepProgress(s *buildfab.ExecutableStep, status buildfab.StepStatus) {
	p.Lock()
	defer p.Unlock()
	if n := p.steps[s]; n != nil {
		n.state = status.String()
		p.revision++
	}
}
func (p *progress) finish(failed bool) {
	p.Lock()
	defer p.Unlock()
	// Fail-fast and skipped parent jobs leave descendants without a terminal callback.
	for _, n := range p.jobs {
		if n.state == "pending" {
			n.state = "skipped"
		}
	}
	for key, n := range p.steps {
		if n.state == "pending" || n.state == "running" {
			n.state = "skipped"
			if key == nil && failed {
				n.state = "error"
			}
		}
	}
	p.revision++
}

var marks = map[string]string{
	"pending": "[gray]○", "running": "[aqua::b]▶", "ok": "[green]✓", "error": "[red::b]✗",
	"warn": "[yellow]!", "partial": "[yellow]◐", "skipped": "[gray]↷", "skipped_condition": "[gray]↷",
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
	v := treeView{revision: p.revision, total: len(p.steps)}
	for _, n := range p.steps {
		if n.state != "pending" && n.state != "running" {
			v.done++
		}
	}
	var out strings.Builder
	line := 0
	foundLeaf := false
	var draw func(*node, string, string)
	draw = func(n *node, indent, path string) {
		if path != "" && !strings.HasSuffix(path, " / "+n.label) && path != n.label {
			path += " / " + n.label
		} else if path == "" {
			path = n.label
		}
		if n.state == "running" && (v.current == "" || (len(n.jobs)+len(n.steps) == 0 && !foundLeaf)) {
			foundLeaf = len(n.jobs)+len(n.steps) == 0
			v.current = path
			v.row = line
		}
		expanded := n.state == "running" || n.state == "error" || n.state == "warn" || n.state == "partial"
		branch := ""
		if len(n.jobs)+len(n.steps) > 0 {
			if expanded {
				branch = "▾ "
			} else {
				branch = "▸ "
			}
		}
		fmt.Fprintf(&out, "%s%s %s%s", indent, marks[n.state], branch, tview.Escape(n.label))
		if n.dependencies != "" {
			fmt.Fprintf(&out, " [gray::-]← %s", tview.Escape(n.dependencies))
		}
		out.WriteString("[-::-]\n")
		line++
		if expanded {
			for _, child := range n.jobs {
				draw(child, indent+"  ", path)
			}
			for _, step := range n.steps {
				draw(step, indent+"  ", path)
			}
		}
	}
	for _, n := range p.roots {
		draw(n, "", "")
	}
	v.text = out.String()
	return v
}
