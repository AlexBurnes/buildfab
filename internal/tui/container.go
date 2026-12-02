package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/AlexBurnes/buildfab/internal/containerprogress"
	"github.com/AlexBurnes/buildfab/pkg/buildfab"
)

// ContainerProgress attaches snapshots to the calling step. Each receiver belongs
// to one invocation, so identical step names in parallel containers stay distinct.
func (p *progress) ContainerProgress(step *buildfab.ExecutableStep, target string) func(string) {
	p.Lock()
	parent := p.steps[step]
	if parent != nil {
		parent.Children = []*node{{Label: target, State: "pending"}}
		p.revision++
	}
	p.Unlock()
	return func(data string) {
		var root node
		if parent == nil || json.Unmarshal([]byte(data), &root) != nil || root.Label != target || !root.valid() {
			return
		}
		p.Lock()
		parent.Children = []*node{&root}
		p.revision++
		p.Unlock()
	}
}

func (n *node) valid() bool {
	if n == nil || marks[n.State] == "" {
		return false
	}
	for _, child := range n.Children {
		if !child.valid() {
			return false
		}
	}
	return true
}

// A reporting child uses its own runner's expanded DAG, variables and statuses.
// Coalesce changes at screen refresh speed and flush a final snapshot before exit.
func reportContainer(ctx context.Context, token, name string, opts *buildfab.SimpleRunOptions, run func(context.Context) error) error {
	model := newProgress(name)
	previous := opts.Progress
	opts.Progress = model
	defer func() { opts.Progress = previous }()
	var revision uint64
	send := func(state string) {
		model.Lock()
		if state == "running" && model.revision == revision {
			model.Unlock()
			return
		}
		revision = model.revision
		root := &node{Label: name, State: state, Children: model.roots}
		if direct := model.steps[nil]; direct != nil {
			root = direct
		}
		data, err := json.Marshal(root)
		model.Unlock()
		if err == nil {
			fmt.Fprintln(opts.ErrorOutput, containerprogress.Prefix(token)+string(data))
		}
	}
	stop, joined := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(joined)
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				send("running")
			case <-stop:
				return
			}
		}
	}()
	err := run(ctx)
	close(stop)
	<-joined
	model.finish(err != nil)
	state := "ok"
	if err != nil {
		state = "error"
	}
	send(state)
	return err
}
