// Package tui presents the CLI runner in an interactive terminal.
package tui

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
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
	} else if home, err := os.UserHomeDir(); err == nil {
		workingDir = homeRelativePath(workingDir, home)
	}

	log := newTranscript()
	model := newProgress(name)
	console, errorOutput, observer := opts.Output, opts.ErrorOutput, opts.Progress
	defer func() { opts.Output, opts.ErrorOutput, opts.Progress = console, errorOutput, observer }()
	panel := tview.NewTextArea().SetWrap(true).SetWordWrap(false)
	panel.SetTitle(" Output ")
	dag := tview.NewTextView().SetDynamicColors(true).SetWrap(false)
	dag.SetTitle(" DAG ")
	status := tview.NewTextView().SetDynamicColors(true).SetWrap(false)
	var keyHelp []string
	// Leave foreground and background selection to the terminal, including on light themes.
	for _, box := range []*tview.Box{panel.Box, dag.Box, status.Box} {
		box.SetBackgroundColor(tcell.ColorDefault)
	}
	panel.SetTextStyle(tcell.StyleDefault).SetSelectedStyle(tcell.StyleDefault.Reverse(true))
	for _, view := range []*tview.TextView{dag, status} {
		view.SetTextStyle(tcell.StyleDefault)
	}

	layout := tview.NewGrid().SetRows(0, 1).SetColumns(-2, -1).
		SetBorders(true).SetBordersColor(tcell.ColorDefault).
		AddItem(panel, 0, 0, 1, 1, 0, 0, true).
		AddItem(dag, 0, 1, 1, 1, 0, 0, false).
		AddItem(status, 1, 0, 1, 2, 0, 0, false)
	layout.SetBackgroundColor(tcell.ColorDefault)
	// The grid joins the borders. Overlay the pane titles and key hints on its outer edges.
	app.SetAfterDrawFunc(func(screen tcell.Screen) {
		left, top, width, height := layout.GetRect()
		if height < 3 || width < 5 {
			return
		}
		for _, box := range []*tview.Box{panel.Box, dag.Box} {
			x, y, w, _ := box.GetRect()
			if y == top+1 && w >= len(box.GetTitle()) {
				tview.Print(screen, box.GetTitle(), x, top, w, tview.AlignCenter, tcell.ColorDefault)
			}
		}
		drawKeyHints(screen, left+2, top+height-1, width-4, keyHelp)
	})
	app.SetRoot(layout, true).SetFocus(panel).EnableMouse(true)

	var screen tcell.Screen
	var started, finished, paused bool
	var result error
	done := make(chan struct{})
	start := time.Now()
	finalFrame := make(chan struct{})
	var duration time.Duration
	var view treeView
	var refreshQueued atomic.Bool
	consumed := 0
	var hint string
	refresh := func() {
		next := model.view(view)
		if next.text != view.text {
			dag.SetText(next.text)
		}
		if next.current != view.current || next.row != view.row {
			dag.ScrollTo(max(0, next.row-2), 0)
		}
		// Browse live history without moving the reader's caret or viewport.
		// During a selection, keep its direction and mouse anchor intact for copying.
		if !paused || !panel.HasSelection() {
			if delta := log.since(consumed); delta != "" {
				var caret, row, column int
				if paused {
					_, caret, _ = panel.GetSelection()
					row, column = panel.GetOffset()
				}
				panel.Replace(consumed, consumed, delta)
				consumed += len(delta)
				if paused {
					panel.Select(caret, caret)
					panel.SetOffset(row, column)
				}
			}
		}
		if !paused {
			_, _, last, _ := panel.GetCursor()
			_, _, _, height := panel.GetInnerRect()
			panel.SetOffset(max(0, last-height+1), 0)
		}
		view = next
		elapsed := duration
		if !finished {
			elapsed = time.Since(start)
		}
		status.SetText(formatStatus(workingDir, name, view, elapsed, meter.Display()))
		keyHelp = keyHelp[:0]
		if finished {
			state := "Complete"
			if result != nil {
				state = "Failed"
			}
			keyHelp = append(keyHelp, "[::b]Esc[::-] close", state)
		} else {
			keyHelp = append(keyHelp, "[::b]F2[::-] console")
		}
		if hint != "" {
			keyHelp = append(keyHelp, hint)
		}
		if paused {
			keyHelp = append(keyHelp, "[::b]End[::-] follow")
		}
		keyHelp = append(keyHelp, "[::b]Ctrl+C[::-] copy", "[::b]PgUp/PgDn[::-] scroll")
		if !finished && !paused {
			keyHelp = append(keyHelp, "[::b]End[::-] follow")
		}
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
			var final <-chan struct{} = finalFrame
			for {
				select {
				case <-monitorCtx.Done():
					return
				case <-final:
					// A completed build only needs keyboard/mouse events or cancellation.
					select {
					case <-monitorCtx.Done():
						return
					case <-ctx.Done():
						// Retry with the normal timer if the screen input queue is full.
					}
					final = nil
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
					close(finalFrame)
					duration = time.Since(start)
					model.finish(result != nil)
					if result != nil {
						fmt.Fprintf(log, "Error: %v\n", result)
					}
				default:
				}
			}
			refresh()
			if ctx.Err() != nil {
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
						hint = "Copy failed"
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
			dag.ScrollTo(max(0, view.row-2), 0)
		case tcell.KeyPgUp, tcell.KeyPgDn, tcell.KeyHome, tcell.KeyUp, tcell.KeyDown, tcell.KeyLeft, tcell.KeyRight:
			paused = true
			app.SetFocus(panel)
			panel.InputHandler()(e, func(p tview.Primitive) { app.SetFocus(p) })
			if (e.Key() == tcell.KeyDown || e.Key() == tcell.KeyPgDn) && e.Modifiers() == 0 && !panel.HasSelection() {
				_, _, caret := panel.GetSelection()
				paused = caret < consumed
			}
			if finished {
				refresh()
			}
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

func homeRelativePath(dir, home string) string {
	if !filepath.IsAbs(home) || !filepath.IsAbs(dir) {
		return dir
	}
	home = filepath.Clean(home)
	rel, err := filepath.Rel(home, dir)
	if err == nil && filepath.IsLocal(rel) {
		return filepath.Join("~", rel)
	}
	// A physical checkout can include the home path after a mount prefix,
	// e.g. /opt/home/user/projects when ~/projects points there.
	sep := string(filepath.Separator)
	_, suffix, found := strings.Cut(dir+sep, home+sep)
	if found {
		actual, err := os.Stat(dir)
		alias, aliasErr := os.Stat(filepath.Join(home, suffix))
		if err == nil && aliasErr == nil && os.SameFile(actual, alias) {
			return filepath.Join("~", suffix)
		}
	}
	return dir
}

// Use terminal palette colors for measurements and weight for the active step.
func formatStatus(dir, stage string, view treeView, elapsed time.Duration, memory string) string {
	current := tview.Escape(stage)
	if view.current != "" {
		leaf := "[::b]" + tview.Escape(view.current) + "[::-]"
		if view.current == stage {
			current = leaf
		} else {
			current += " [::d]...[::-] " + leaf
		}
	}
	if memory != "—" {
		value, note, _ := strings.Cut(memory, " (")
		memory = "[yellow]" + value + "[-]"
		if note != "" {
			memory += " [::i](" + note + "[::-]"
		}
	}
	return fmt.Sprintf(" [aqua]%s[-]   %d/%d steps   [green]%s[-]   RAM %s   %s",
		tview.Escape(dir), view.done, view.total, elapsed.Truncate(time.Second), memory, current)
}

// Center the shortcuts on the existing border, leaving one line cell between
// labels. The most important shortcut stays visible as the terminal narrows.
func drawKeyHints(screen tcell.Screen, left, y, width int, hints []string) {
	var used, count int
	for _, hint := range hints {
		cells := tview.TaggedStringWidth(hint) + 2 // space on each side
		if count > 0 {
			cells++
		}
		if used+cells > width {
			break
		}
		used += cells
		count++
	}
	x := left + (width-used)/2
	for _, hint := range hints[:count] {
		_, cells := tview.Print(screen, " "+hint+" ", x, y, width, tview.AlignLeft, tcell.ColorDefault)
		x += cells + 1
	}
}
