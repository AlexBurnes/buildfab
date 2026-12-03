package tui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/AlexBurnes/buildfab/pkg/buildfab"
	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"os"
	"path/filepath"
	"slices"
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

func waitForRow(t *testing.T, app *tview.Application, screen tcell.Screen, word string) int {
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
	awaitRow := func(word string) int { return waitForRow(t, app, screen, word) }
	if y := awaitRow("Esc close ─ Failed"); y != 13 {
		t.Fatalf("key hints on row %d, want bottom edge of 14-row screen", y)
	}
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
		t.Fatal("copy canceled the build")
	case <-time.After(3 * time.Second):
		t.Fatal("copy did not reach clipboard")
	case got := <-screen.copied:
		if got != "history01\nhistory02" {
			t.Fatalf("clipboard %q", got)
		}
	}
	// Inspect the frame, terminal background, and selection style.
	app.QueueUpdate(func() {
		width, height := screen.Size()
		runeAt := func(x, y int) rune {
			r, _, _, _ := screen.GetContent(x, y)
			return r
		}
		var top []rune
		for x := 0; x < width; x++ {
			top = append(top, runeAt(x, 0))
		}
		divider := slices.Index(top, '┬')
		if divider < 0 || runeAt(divider, 1) != '│' || runeAt(divider, height-3) != '┴' ||
			runeAt(0, 0) != '┌' || runeAt(width-1, 0) != '┐' ||
			runeAt(divider-1, 1) == '│' || runeAt(divider+1, 1) == '│' {

			t.Errorf("expected a single thin divider joining both borders, top %q", string(top))
		}
		if runeAt(0, height-3) != '├' || runeAt(width-1, height-3) != '┤' ||
			runeAt(0, height-2) != '│' || runeAt(width-1, height-2) != '│' ||
			runeAt(0, height-1) != '└' || runeAt(width-1, height-1) != '┘' {

			t.Error("status should span the grid inside a joined frame")
		}
		for y := 0; y < height; y++ {
			for x := 0; x < width; x++ {
				_, _, style, _ := screen.GetContent(x, y)
				fg, bg, _ := style.Decompose()
				if bg != tcell.ColorDefault || (y != height-2 && fg != tcell.ColorDefault && fg != tcell.ColorRed) {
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
	screen.InjectKey(tcell.KeyEscape, 0, 0)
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

func TestLiveHistoryAndProgress(t *testing.T) {
	screen := tcell.NewSimulationScreen("UTF-8")
	app := tview.NewApplication().SetScreen(screen)
	screen.SetSize(100, 14)
	opts := buildfab.DefaultSimpleRunOptions()
	var console bytes.Buffer
	opts.Output, opts.ErrorOutput = &console, &console
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- interactive(ctx, "stage", opts, func(ctx context.Context) error {
			for i := 0; i < 50; i++ {
				fmt.Fprintf(opts.Output, "history%02d\n", i)
			}
			<-ctx.Done()
			return ctx.Err()
		}, app)
	}()
	defer func() { cancel(); <-done }()
	waitForRow(t, app, screen, "history49")
	screen.InjectKey(tcell.KeyUp, 0, 0)
	for i := 0; i < 8; i++ {
		screen.InjectKey(tcell.KeyPgUp, 0, 0)
	}
	waitForRow(t, app, screen, "history00")

	// Start a container child with no corresponding log write.
	observer := opts.Progress.(*progress)
	observer.StepProgress(nil, buildfab.StepStatusRunning)
	receive := observer.ContainerProgress(nil, "child")
	receive(`{"label":"child","state":"running","children":[{"label":"silent","state":"running","step":true}]}`)
	waitForRow(t, app, screen, "▶ silent")
	waitForRow(t, app, screen, "history00")

	fmt.Fprintln(opts.Output, "new-during-history")
	// Page forward through output written after scrolling up, without pressing End.
	for i := 0; i < 10; i++ {
		screen.InjectKey(tcell.KeyPgDn, 0, 0)
	}
	waitForRow(t, app, screen, "new-during-history")
	screen.InjectKey(tcell.KeyUp, 0, 0)
	fmt.Fprintln(opts.Output, "before-end")
	screen.InjectKey(tcell.KeyEnd, 0, 0)
	waitForRow(t, app, screen, "before-end")
	fmt.Fprintln(opts.Output, "same-step-tail")
	waitForRow(t, app, screen, "same-step-tail")
}

func TestStatusPaletteAndLiteralNames(t *testing.T) {
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()
	screen.SetSize(120, 1)
	bar := tview.NewTextView().SetWrap(false).SetDynamicColors(true)
	bar.SetBackgroundColor(tcell.ColorDefault)
	bar.SetTextStyle(tcell.StyleDefault)
	bar.SetRect(0, 0, 120, 1)
	bar.SetText(formatStatus("/src/[red]", "build", treeView{current: "compile[blue]", done: 1, total: 3}, 7*time.Second, "12.5 MiB (partial)"))
	bar.Draw(screen)
	var row strings.Builder
	for x := 0; x < 120; x++ {
		r, _, _, _ := screen.GetContent(x, 0)
		row.WriteRune(r)
	}
	for _, tc := range []struct {
		word  string
		fg    tcell.Color
		attrs tcell.AttrMask
	}{
		{"/src/[red]", tcell.ColorAqua, 0}, {"1/3 steps", tcell.ColorDefault, 0},
		{"7s", tcell.ColorGreen, 0}, {"RAM", tcell.ColorDefault, 0}, {"12.5 MiB", tcell.ColorYellow, 0},
		{"(partial)", tcell.ColorDefault, tcell.AttrItalic}, {"build", tcell.ColorDefault, 0}, {"compile[blue]", tcell.ColorDefault, tcell.AttrBold},
	} {
		x := strings.Index(row.String(), tc.word)
		if x < 0 {
			t.Fatalf("missing %q in %q", tc.word, row.String())
		}
		for i := range tc.word {
			_, _, style, _ := screen.GetContent(x+i, 0)
			fg, bg, attrs := style.Decompose()
			if fg != tc.fg || bg != tcell.ColorDefault || attrs != tc.attrs {
				t.Errorf("%s: style %v", tc.word, style)
				break
			}
		}
	}
}

func TestHomeRelativePath(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "home", "user")
	physical := filepath.Join(base, "mnt", home)
	project := filepath.Join(physical, "projects")
	for _, path := range []string{home, project, filepath.Join(physical, "other")} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(project, filepath.Join(home, "projects")); err != nil {
		t.Skip(err)
	}
	for dir, want := range map[string]string{
		home:                                   "~",
		filepath.Join(home, "projects", "app"): filepath.Join("~", "projects", "app"),
		home + "2":                             home + "2",
		project:                                filepath.Join("~", "projects"),
		filepath.Join(physical, "other"):       filepath.Join(physical, "other"),
	} {
		if got := homeRelativePath(dir, home); got != want {
			t.Errorf("homeRelativePath(%q, %q) = %q, want %q", dir, home, got, want)
		}
	}
}
