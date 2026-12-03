package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/AlexBurnes/buildfab/internal/containerprogress"
	"github.com/AlexBurnes/buildfab/internal/lineoutput"
	"github.com/AlexBurnes/buildfab/pkg/buildfab"
)

func TestContainerProgressIsScopedToTheExecutingStep(t *testing.T) {
	p := newProgress("images-build")
	d := buildfab.NewHierarchicalDAG()
	for _, id := range []string{"one", "two"} {
		job := buildfab.NewJobNode(id, id, nil)
		job.AddStep(buildfab.ExecutableStep{DisplayName: "image-build"})
		d.AddRootJob(job)
	}
	p.Plan(d)
	for _, job := range d.RootJobs {
		p.JobProgress(job, buildfab.JobExecutionStatusRunning)
		p.StepProgress(&job.Steps[0], buildfab.StepStatusRunning)
	}
	first, second := &d.RootJobs[0].Steps[0], &d.RootJobs[1].Steps[0]
	receive := p.ContainerProgress(first, "compiler-build")
	p.ContainerProgress(second, "compiler-build")
	child := &node{Label: "compiler-build", State: "running", Children: []*node{{Label: "gcc", State: "running", Children: []*node{{Label: "cmake-build", State: "running", Step: true}, {Label: "upload", State: "pending", Step: true}}}}}
	data, err := json.Marshal(child)
	if err != nil {
		t.Fatal(err)
	}
	receive(string(data))
	v := p.view(treeView{})
	if v.total != 4 || v.done != 0 || v.current != "cmake-build" || strings.Contains(v.text, "buildfab-progress-v1") {
		t.Fatal(v)
	}
	if p.steps[second].Children[0].State != "pending" {
		t.Fatal("crossed matrix branches")
	}
	p.StepProgress(first, buildfab.StepStatusError)
	v = p.view(v)
	if v.done != 3 || !strings.Contains(v.text, "✗ cmake-build") || !strings.Contains(v.text, "↷ upload") {
		t.Fatal(v)
	}
}

func TestChildReporterFiltersFramesButKeepsStderr(t *testing.T) {
	parent := newProgress("image-build")
	parent.StepProgress(nil, buildfab.StepStatusRunning)
	receive := parent.ContainerProgress(nil, "compiler-build")
	live := make(chan struct{}, 1)
	ctx := containerprogress.Listen(context.Background(), func(frame string) {
		receive(frame)
		if parent.view(treeView{}).current == "compile" {
			select {
			case live <- struct{}{}:
			default:
			}
		}
	})
	var buffered strings.Builder
	var lines []string
	sink := lineoutput.Writer{Line: func(line string) { lines = append(lines, line) }}
	opts := buildfab.DefaultSimpleRunOptions()
	// The subprocess and the reporter share stderr, just as in a real container.
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	drained := make(chan error, 1)
	go func() {
		_, copyErr := io.Copy(containerprogress.Stderr(ctx, &buffered, &sink), reader)
		drained <- copyErr
	}()
	opts.ErrorOutput = writer
	err = reportContainer(ctx, containerprogress.Token(ctx), "compiler-build", opts, func(context.Context) error {
		d := buildfab.NewHierarchicalDAG()
		j := buildfab.NewJobNode("0", "gcc", nil)
		j.AddStep(buildfab.ExecutableStep{DisplayName: "compile"})
		d.AddRootJob(j)
		opts.Progress.Plan(d)
		opts.Progress.JobProgress(j, buildfab.JobExecutionStatusRunning)
		opts.Progress.StepProgress(&j.Steps[0], buildfab.StepStatusRunning)
		select {
		case <-live:
		case <-time.After(3 * time.Second):
			t.Error("parent never saw the running container step")
		}
		opts.Progress.StepProgress(&j.Steps[0], buildfab.StepStatusError)
		opts.Progress.JobProgress(j, buildfab.JobExecutionStatusError)
		fmt.Fprint(opts.ErrorOutput, "compiler error")
		return fmt.Errorf("failed")
	})
	writer.Close()
	if copyErr := <-drained; copyErr != nil {
		t.Fatal(copyErr)
	}

	sink.Flush()
	if err == nil || buffered.String() != "compiler error\n" || len(lines) != 1 || lines[0] != "compiler error" {
		t.Fatal(err, buffered.String(), lines)
	}
	if v := parent.view(treeView{}); !strings.Contains(v.text, "✗ compile") || v.done != 1 || v.total != 2 {
		t.Fatal(v)
	}
}
