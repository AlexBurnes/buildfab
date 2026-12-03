package tui

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/AlexBurnes/buildfab/pkg/buildfab"
	"github.com/rivo/tview"
)

const (
	stateRunning = "running"
	stateError   = "error"
	stateSkipped = "skipped"
	statePending = "pending"
)

type node struct {
	Label        string  `json:"label"`
	Dependencies string  `json:"deps,omitempty"`
	State        string  `json:"state"`
	Step         bool    `json:"step,omitempty"`
	Started      int64   `json:"started,omitempty"`
	Children     []*node `json:"children,omitempty"`
}
type progress struct {
	sync.Mutex
	roots    []*node
	jobs     map[*buildfab.JobNode]*node
	steps    map[*buildfab.ExecutableStep]*node
	revision uint64
	changed  chan struct{}
}

func newProgress(name string) *progress {
	direct := &node{Label: name, State: statePending, Step: true}
	return &progress{changed: make(chan struct{}, 1), roots: []*node{direct}, steps: map[*buildfab.ExecutableStep]*node{nil: direct}}
}

// Keep a single wakeup pending. Consumers always read the latest complete state.
func (p *progress) notifyLocked() {
	p.revision++
	select {
	case p.changed <- struct{}{}:
	default:
	}
}

func (n *node) setState(state string) {
	if state == stateRunning && n.State != state {
		n.Started = time.Now().UnixNano()
	}
	n.State = state
}

func (p *progress) Plan(d *buildfab.HierarchicalDAG) {
	p.Lock()
	defer p.Unlock()
	p.jobs = make(map[*buildfab.JobNode]*node)
	p.steps = make(map[*buildfab.ExecutableStep]*node)
	var copyJob func(*buildfab.JobNode) *node
	copyJob = func(j *buildfab.JobNode) *node {
		n := &node{Label: j.DisplayName, State: statePending}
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
				leaf := &node{Label: step.DisplayName, State: statePending, Step: true}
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
	p.notifyLocked()
}
func (p *progress) JobProgress(j *buildfab.JobNode, status buildfab.JobExecutionStatus) {
	p.Lock()
	defer p.Unlock()
	if n := p.jobs[j]; n != nil {
		n.setState(status.String())
		if status == buildfab.JobExecutionStatusSkipped || status == buildfab.JobExecutionStatusSkippedCondition || status == buildfab.JobExecutionStatusError {
			n.skipPending()
		}
		p.notifyLocked()
	}
}

// The executor can finish a parent without emitting events for every descendant.
func (n *node) skipPending() {
	for _, child := range n.Children {
		if child.State == statePending {
			child.State = stateSkipped
		}
		child.skipPending()
	}
}
func (n *node) closeUnfinished(parentState string) {
	switch n.State {
	case statePending:
		n.State = stateSkipped
	case stateRunning:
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
		n.setState(status.String())
		if status != buildfab.StepStatusRunning && status != buildfab.StepStatusPending {
			// An interrupted container may never send its final frame.
			for _, child := range n.Children {
				child.closeUnfinished(n.State)
			}
		}
		p.notifyLocked()
	}
}
func (p *progress) finish(failed bool) {
	p.Lock()
	defer p.Unlock()
	// Fail-fast and skipped parent jobs leave descendants without a terminal callback.
	for _, n := range p.jobs {
		if n.State == statePending {
			n.State = stateSkipped
		}
	}
	for key, n := range p.steps {
		if n.State == statePending || n.State == stateRunning {
			n.State = stateSkipped
			if key == nil && failed {
				n.State = stateError
			}
		}
	}
	p.notifyLocked()
}

var marks = map[string]string{
	statePending: "[::d]○", stateRunning: "[::b]▶", "ok": "[green]✓", stateError: "[red::b]✗",
	"warn": "[yellow]!", "partial": "[yellow]◐", stateSkipped: "[::d]↷", "skipped_condition": "[::d]↷",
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
			if n.State != statePending && n.State != stateRunning {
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
	var focus *node
	var draw func(*node, string)
	draw = func(n *node, indent string) {
		leaf := len(n.Children) == 0
		if n.State == stateRunning && (focus == nil ||
			(leaf && len(focus.Children) > 0) ||
			(leaf == (len(focus.Children) == 0) && n.Started > focus.Started)) {

			focus = n
			v.current = n.Label
			v.row = line
		}
		expanded := n.State == stateRunning || n.State == stateError || n.State == "warn" || n.State == "partial"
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
				draw(child, indent+"  ")
			}
		}
	}
	for _, n := range p.roots {
		draw(n, "")
	}
	v.text = out.String()
	return v
}
