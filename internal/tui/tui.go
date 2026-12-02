// Package tui presents the CLI runner in an interactive terminal.
package tui

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/AlexBurnes/buildfab/internal/containerprogress"
	"github.com/AlexBurnes/buildfab/internal/runusage"
	"github.com/AlexBurnes/buildfab/pkg/buildfab"
	"github.com/charmbracelet/x/ansi"
	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"golang.org/x/term"
)

// Run keeps the regular CLI path for pipes, redirections and dumb terminals.
func Run(ctx context.Context, enabled bool, name string, opts *buildfab.SimpleRunOptions, run func(context.Context) error) error {
	if token := os.Getenv(containerprogress.Env); token != "" {
		os.Unsetenv(containerprogress.Env) // Only the explicitly launched child reports to this parent.
		return reportContainer(ctx, token, name, opts, run)
	}
	if !enabled || os.Getenv("TERM") == "dumb" || !term.IsTerminal(int(os.Stdin.Fd())) ||
		!term.IsTerminal(int(os.Stdout.Fd())) || !term.IsTerminal(int(os.Stderr.Fd())) {
		return run(ctx)
	}
	return interactive(ctx, name, opts, run, tview.NewApplication())
}

func interactive(ctx context.Context, name string, opts *buildfab.SimpleRunOptions, run func(context.Context) error, app *tview.Application) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	workerCtx, meter := runusage.WithMeter(ctx)
	monitorCtx, stopMonitor := context.WithCancel(context.Background())
	defer stopMonitor()

	workingDir, err := filepath.Abs(opts.WorkingDir)
	if err != nil {
		workingDir = opts.WorkingDir
	}

	log := newTranscript()
	model := newProgress(name)
	console, errorOutput, observer := opts.Output, opts.ErrorOutput, opts.Progress
	defer func() { opts.Output, opts.ErrorOutput, opts.Progress = console, errorOutput, observer }()
	panel := tview.NewTextArea().SetWrap(true).SetWordWrap(false)
	panel.SetBorder(true).SetTitle(" Output ")
	dag := tview.NewTextView().SetDynamicColors(true).SetWrap(false)
	dag.SetBorder(true).SetTitle(" DAG ")
	status := tview.NewTextView().SetWrap(false)
	help := tview.NewTextView().SetWrap(false)
	// Leave foreground and background selection to the terminal, including on light themes.
	for _, box := range []*tview.Box{panel.Box, dag.Box, status.Box, help.Box} {
		box.SetBackgroundColor(tcell.ColorDefault).SetBorderColor(tcell.ColorDefault).SetTitleColor(tcell.ColorDefault)
	}
	panel.SetTextStyle(tcell.StyleDefault).SetSelectedStyle(tcell.StyleDefault.Reverse(true))
	for _, view := range []*tview.TextView{dag, status, help} {
		view.SetTextStyle(tcell.StyleDefault)
	}

	panes := tview.NewFlex().AddItem(panel, 0, 2, true).AddItem(dag, 0, 1, false)
	layout := tview.NewFlex().SetDirection(tview.FlexRow).AddItem(panes, 0, 1, true).AddItem(status, 1, 0, false).AddItem(help, 1, 0, false)
	app.SetRoot(layout, true).SetFocus(panel).EnableMouse(true)

	var screen tcell.Screen
	var started, finished, paused bool
	var result error
	done := make(chan struct{})
	start := time.Now()
	var duration time.Duration
	var view treeView
	var refreshQueued atomic.Bool
	consumed := 0
	var hint string
	refresh := func() {
		if !paused {
			if s := log.since(consumed); s != "" {
				panel.Replace(consumed, consumed, s)
				consumed += len(s)
			}
			_, _, last, _ := panel.GetCursor()
			_, _, _, height := panel.GetInnerRect()
			panel.SetOffset(max(0, last-height+1), 0)
		}
		next := model.view(view)
		if next.text != view.text {
			dag.SetText(next.text)
			if next.current != view.current || next.row != view.row {
				dag.ScrollTo(max(0, next.row-2), 0)
			}
		}
		view = next
		current := name
		if view.current != "" && view.current != name {
			current += " ... " + view.current
		}
		elapsed := duration
		if !finished {
			elapsed = time.Since(start)
		}
		status.SetText(fmt.Sprintf(" %s   %d/%d steps   %s   RAM %s   %s", workingDir, view.done, view.total, elapsed.Truncate(time.Second), meter.Display(), current))
		keys := "PgUp/PgDn history · End follow · drag + Ctrl+C copy · F2 console"
		if finished && result == nil {
			keys = "Complete · Enter or q: exit to console · Ctrl+C copy"
		}
		if finished && result != nil {
			keys = "Failed · Enter or q: exit to console · PgUp history · Ctrl+C copy"
		}
		if hint != "" {
			keys = hint + " · " + keys
		}
		help.SetText(keys)
	}
	// Start exactly once, after terminal initialization succeeds.
	app.SetBeforeDrawFunc(func(s tcell.Screen) bool {
		if started {
			return false
		}
		started = true
		screen = s
		opts.Output, opts.ErrorOutput, opts.Progress = log, log, model
		go meter.Poll(monitorCtx)
		go func() { result = run(workerCtx); close(done) }()
		go func() {
			tick := time.NewTicker(120 * time.Millisecond)
			defer tick.Stop()
			for {
				select {
				case <-monitorCtx.Done():
					return
				case <-tick.C: // Output, elapsed time and RAM can change between step events.
				case <-model.changed:
				}
				if refreshQueued.CompareAndSwap(false, true) {
					if err := s.PostEvent(tcell.NewEventKey(tcell.KeyF64, 0, 0)); err != nil {
						refreshQueued.Store(false)
					}
				}
			}
		}()
		refresh()
		return false
	})
	app.SetMouseCapture(func(e *tcell.EventMouse, a tview.MouseAction) (*tcell.EventMouse, tview.MouseAction) {
		x, y := e.Position()
		if panel.InRect(x, y) && (a == tview.MouseLeftDown || a == tview.MouseScrollUp || a == tview.MouseScrollDown) {
			paused = true
		}
		return e, a
	})
	app.SetInputCapture(func(e *tcell.EventKey) *tcell.EventKey {
		switch e.Key() {
		case tcell.KeyF64:
			refreshQueued.Store(false)
			if !finished {
				select {
				case <-done:
					finished = true
					duration = time.Since(start)
					model.finish(result != nil)
					if result != nil {
						fmt.Fprintf(log, "Error: %v\n", result)
					}
				default:
				}
			}
			refresh()
			if ctx.Err() != nil || (finished && result == nil && !paused) {
				app.Stop()
			}
		case tcell.KeyF2:
			app.Stop()
		case tcell.KeyCtrlC:
			if selected, _, _ := panel.GetSelection(); selected != "" {
				hint = "Copy requested"
				// Some tmux/screen terminfo entries omit the clipboard capability.
				if tty, ok := screen.Tty(); ok {
					if _, err := io.WriteString(tty, ansi.SetSystemClipboard(selected)); err != nil {
						hint = "Copy failed · F2 console"
					}
				} else {
					screen.SetClipboard([]byte(selected))
				}
				refresh()
			} else {
				cancel()
				app.Stop()
			}
		case tcell.KeyEnter, tcell.KeyEscape, tcell.KeyRune:
			if finished && (e.Key() == tcell.KeyEnter || e.Key() == tcell.KeyEscape || e.Rune() == 'q') {
				app.Stop()
			}
		case tcell.KeyEnd:
			if e.Modifiers()&tcell.ModShift != 0 {
				paused = true
				return e
			}
			paused = false
			panel.Select(consumed, consumed)
			refresh()
		case tcell.KeyPgUp, tcell.KeyPgDn, tcell.KeyHome, tcell.KeyUp, tcell.KeyDown, tcell.KeyLeft, tcell.KeyRight:
			paused = true
			app.SetFocus(panel)
			return e
		}
		return nil // The log is read-only.
	})
	uiErr := app.Run()
	stopMonitor()
	if !started {
		fmt.Fprintf(opts.ErrorOutput, "TUI unavailable: %v\n", uiErr)
		return run(ctx)
	}
	replayErr := log.detach(console)
	<-done
	if result != nil {
		return result
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if uiErr != nil {
		return uiErr
	}
	return replayErr
}
