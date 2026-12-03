# Interactive builds

Run `buildfab --tui build`, `buildfab run build --tui`, or `buildfab action test --tui`. A redirected input or output stream selects normal CLI output, including in CI.

The left pane shows the runner's output in its usual order. The right pane follows the jobs and steps in the executor's expanded plan, including matrix jobs. A dependency follows the ← marker. Running branches open recursively and appear in bold. Successful and pending branches fold. Failed branches remain open.

| Mark | State |
| --- | --- |
| ○ | Pending |
| ▶ | Running |
| ✓ | Succeeded |
| ! | Warning |
| ✗ | Failed |
| ↷ | Skipped |
| ◐ | Partially completed |

## Reading the status line

The first field is the working directory, including any override from `--working-dir`. Paths under your home directory start with `~`. The remaining fields show completed/planned steps, elapsed time, RAM and the active step as `stage ... step`. The DAG shows its full path. The directory uses the terminal's cyan, elapsed time uses green, and the RAM value uses yellow. The active step is bold.

The completed count includes skipped steps. The RAM value is a sample across active workloads, so parallel steps can contribute to the same reading. On Linux, local shell actions include resident memory from child processes. Shared pages can count more than once. Container runs use the memory usage reported by Docker or Podman. A dash means no sample is available, which can happen during image pulls, image builds, built-in actions or steps that finish between samples.

### Steps inside containers

The display follows existing runner semantics. In this version a plain nested `stage:` reference without a matrix creates a job with no executable children. Its declared actions therefore do not contribute to the step count.

For `container.run_stage` and `container.run_action`, the mounted child buildfab automatically reports its execution tree to the parent TUI. The target is pending until the child starts. Its expanded matrix jobs and steps then appear under the corresponding container action. The footer includes those steps as their plans arrive. Ordinary shell commands inside a container continue to appear in the log.

## Inspecting a build or copying an error

After success or failure, the final screen stays open. Shortcuts appear along the lower border of the status line.

| Key or gesture | Action |
| --- | --- |
| ↑ / ↓, PgUp / PgDn, mouse wheel | Browse the log. The DAG continues to follow executor events while you read earlier output. |
| Drag in the log, or Shift + arrow keys | Select output text across lines. The selection stays in place as more output arrives. |
| Ctrl+C with a selection | Copy the selected log text to the clipboard. Borders, status and DAG labels are excluded. |
| Ctrl+C without a selection | Cancel a running build. |
| End | Return to live output and bring the active DAG step into view. |
| F2 | Return to the ordinary terminal at any time. A running build continues and subsequent output streams there. |
| Esc, Enter or q after completion | Close the final screen and return the build's exit status to the shell. |

When you leave the interface, buildfab writes the accumulated log to the terminal in one pass. If your terminal blocks clipboard access through OSC 52, use F2 or close the final screen and copy directly from terminal scrollback. The TUI keeps the session log in memory while it is open. Your terminal's scrollback limit determines how much output remains available afterward.

## Library choice

| Library | Fit for this interface |
| --- | --- |
| tview + tcell | TextArea supports character selection, mouse dragging, keyboard navigation and wrapping. tcell handles input, resize and screen restoration. |
| Bubble Tea | Its viewport handles scrolling. Selecting arbitrary text inside a pane and resolving it against wrapped log lines would require additional implementation. |
| tcell alone | Exposes screen cells and input events. The application would own text layout, scrolling and selection. |

Buildfab uses tview and tcell. It keeps the transcript separate from the screen so selection and replay contain only output text.

[tview TextArea](https://pkg.go.dev/github.com/rivo/tview#TextArea) · [tcell Screen](https://pkg.go.dev/github.com/gdamore/tcell/v2#Screen) · [Bubble Tea viewport](https://pkg.go.dev/github.com/charmbracelet/bubbles/viewport)
