package tui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/AlexBurnes/buildfab/pkg/buildfab"
	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"strings"
	"testing"
	"time"
)

func TestTranscriptReplaysOnceAndStripsSplitControls(t *testing.T) {
	log := newTranscript()
	input := "prefix\x1b[31mЖ\x1b[0m\x1b]52;c;dGVzdA==\a\n"
	for _, b := range []byte(input) {
		log.Write([]byte{b})
	}
	if got := log.since(0); got != "prefixЖ\n" {
		t.Fatal(got)
	}
	var console bytes.Buffer
	if err := log.detach(&console); err != nil {
		t.Fatal(err)
	}
	fmt.Fprintln(log, "tail")
	if console.String() != "prefixЖ\ntail\n" {
		t.Fatal(console.String())
	}
}

func TestTreeUsesExecutorIdentityAndFoldsRecursively(t *testing.T) {
	d := buildfab.NewHierarchicalDAG()
	parent := buildfab.NewJobNode("0", "matrix", nil)
	a := buildfab.NewJobNode("0.0", "linux", nil)
	b := buildfab.NewJobNode("0.1", "mac", nil)
	a.AddStep(buildfab.ExecutableStep{DisplayName: "compile-linux"})
	b.AddStep(buildfab.ExecutableStep{DisplayName: "compile-mac"})
	parent.AddChildJob(a)
	parent.AddChildJob(b)
	d.AddRootJob(parent)
	p := newProgress("build")
	p.Plan(d)
	if v := p.view(treeView{}); strings.Contains(v.text, "compile") || v.total != 2 {
		t.Fatal(v)
	}
	p.JobProgress(parent, buildfab.JobExecutionStatusRunning)
	p.JobProgress(a, buildfab.JobExecutionStatusRunning)
	p.StepProgress(&a.Steps[0], buildfab.StepStatusRunning)
	v := p.view(treeView{})
	if !strings.Contains(v.text, "compile-linux") || strings.Contains(v.text, "compile-mac") || v.current != "compile-linux" {
		t.Fatal(v)
	}
	p.StepProgress(&a.Steps[0], buildfab.StepStatusOK)
	p.JobProgress(a, buildfab.JobExecutionStatusOK)
	v = p.view(v)
	if strings.Contains(v.text, "compile-linux") || v.done != 1 {
		t.Fatal(v)
	}
	p.finish(true)
	if v = p.view(v); v.done != 2 || p.steps[&b.Steps[0]].State != "skipped" {
		t.Fatal(v)
	}
}

// A long-running parallel branch must not pin the viewport while another
// branch starts a step, even when both leaves have the same display name.
func TestFollowNewParallelStep(t *testing.T) {
	dag := buildfab.NewHierarchicalDAG()
	for _, name := range []string{"gcc", "clang"} {
		job := buildfab.NewJobNode(name, name, nil)
		job.AddStep(buildfab.ExecutableStep{DisplayName: "compile"})
		dag.AddRootJob(job)
	}
	p := newProgress("build")
	p.Plan(dag)
	first, second := dag.RootJobs[0], dag.RootJobs[1]
	p.JobProgress(first, buildfab.JobExecutionStatusRunning)
	p.StepProgress(&first.Steps[0], buildfab.StepStatusRunning)
	firstView := p.view(treeView{})
	p.JobProgress(second, buildfab.JobExecutionStatusRunning)
	p.StepProgress(&second.Steps[0], buildfab.StepStatusRunning)
	next := p.view(firstView)
	if next.current != "compile" || next.row <= firstView.row {
		t.Fatalf("viewport stayed on row %d after the second compiler started: %+v", firstView.row, next)
	}
	p.StepProgress(&second.Steps[0], buildfab.StepStatusOK)
	if got := p.view(next); got.row != firstView.row {
		t.Fatalf("still running first compiler on row %d, focus on %d", firstView.row, got.row)
	}
}

type clipboardScreen struct {
	tcell.SimulationScreen
	copied chan string
}

func (s clipboardScreen) SetClipboard(data []byte) { s.copied <- string(data) }

func TestMouseCopiesMultilineHistoryWithoutTree(t *testing.T) {
	screen := clipboardScreen{tcell.NewSimulationScreen("UTF-8"), make(chan string, 1)}
	app := tview.NewApplication().SetScreen(screen)
	screen.SetSize(100, 14)
	var console bytes.Buffer
	opts := buildfab.DefaultSimpleRunOptions()
	opts.Output, opts.ErrorOutput = &console, &console
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		finished <- interactive(ctx, "target", opts, func(context.Context) error {
			for i := 0; i < 60; i++ {
				fmt.Fprintf(opts.Output, "history%02d\n", i)
			}
			close(ready)
			return errors.New("test failure")
		}, app)
	}()
	<-ready
	// Inspect cells on the UI goroutine so the race detector also covers redraws.
	findRow := func(word string) int {
		row := -1
		app.QueueUpdate(func() {
			w, h := screen.Size()
			for y := 0; y < h; y++ {
				var line strings.Builder
				for x := 0; x < w; x++ {
					r, _, _, _ := screen.GetContent(x, y)
					line.WriteRune(r)
				}
				if strings.Contains(line.String(), word) {
					row = y
					return
				}
			}
		})
		return row
	}
	awaitRow := func(word string) int {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if row := findRow(word); row >= 0 {
				return row
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("missing row %q", word)
		return -1
	}
	awaitRow("Failed ·")
	for i := 0; i < 8; i++ {
		screen.InjectKey(tcell.KeyPgUp, 0, 0)
	}
	// Wait for row zero so pending PageUp events cannot shift the selection.
	row := awaitRow("history00") + 1
	screen.InjectMouse(1, row, tcell.Button1, 0)
	screen.InjectMouse(10, row+1, tcell.Button1, 0)
	screen.InjectMouse(10, row+1, tcell.ButtonNone, 0)
	screen.InjectKey(tcell.KeyCtrlC, 0, 0)
	// If selection failed Ctrl+C cancels. Avoid waiting on a stopped event loop.
	select {
	case <-finished:
		t.Fatal("copy cancelled the build")
	case <-time.After(3 * time.Second):
		t.Fatal("copy did not reach clipboard")
	case got := <-screen.copied:
		if got != "history01\nhistory02" {
			t.Fatalf("clipboard %q", got)
		}
	}
	// Inspect the rendered frame: every cell uses the terminal background. Only
	// the failed job uses a palette foreground, and selection reverses the defaults.
	app.QueueUpdate(func() {
		width, height := screen.Size()
		for y := 0; y < height; y++ {
			for x := 0; x < width; x++ {
				_, _, style, _ := screen.GetContent(x, y)
				fg, bg, _ := style.Decompose()
				if bg != tcell.ColorDefault || (fg != tcell.ColorDefault && fg != tcell.ColorRed) {
					t.Errorf("cell (%d,%d) overrides terminal theme: fg=%v bg=%v", x, y, fg, bg)
					return
				}
			}
		}
		_, _, selected, _ := screen.GetContent(1, row)
		if selected != tcell.StyleDefault.Reverse(true) {
			t.Errorf("selection style = %v, want reverse video", selected)
		}
	})
	screen.InjectKey(tcell.KeyEnter, 0, 0)
	<-finished
	if strings.Contains(console.String(), " DAG ") || !strings.Contains(console.String(), "history59") {
		t.Fatal("incorrect transcript")
	}
}

func TestInteractiveDetachAndExternalCancellation(t *testing.T) {
	for _, detach := range []bool{false, true} {
		screen := tcell.NewSimulationScreen("UTF-8")
		app := tview.NewApplication().SetScreen(screen)
		var console bytes.Buffer
		opts := buildfab.DefaultSimpleRunOptions()
		opts.Output = &console
		opts.ErrorOutput = &console
		started := make(chan struct{})
		release := make(chan struct{})
		finished := make(chan error, 1)
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			finished <- interactive(ctx, "stage", opts, func(ctx context.Context) error {
				fmt.Fprintln(opts.Output, "first")
				close(started)
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-release:
				}
				fmt.Fprintln(opts.Output, "last")
				return nil
			}, app)
		}()
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			cancel()
			t.Fatal("screen failed to initialize")
		}
		if detach {
			screen.InjectKey(tcell.KeyF2, 0, 0)
			close(release)
		} else {
			cancel()
		}
		select {
		case err := <-finished:
			cancel()
			if detach && (err != nil || console.String() != "first\nlast\n") {
				t.Fatal(err, console.String())
			}
			if !detach && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
		case <-time.After(4 * time.Second):
			cancel()
			t.Fatal("terminal did not close")
		}
	}
}
