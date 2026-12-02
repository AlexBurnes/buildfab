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

The footer starts with the absolute working directory, including any override from `--working-dir`. The current step appears as `stage ... step`. The DAG pane shows the full hierarchy. The footer counts steps that reached a terminal state, including skips. RAM is the sampled total for active shell and container workloads in this invocation. On Linux, local shell memory includes the resident memory of child processes. Shared pages can count more than once. Docker and Podman runs use their engine's reported memory usage. Pulls, image builds and built-in actions may have no sample. A dash means no reading is available. Short steps can finish between samples.

The display follows existing runner semantics. In this version a plain nested `stage:` reference without a matrix creates a job with no executable children. Its declared actions therefore do not contribute to the step count.

For `container.run_stage` and `container.run_action`, the mounted child buildfab automatically reports its execution tree to the parent TUI. The target is pending until the child starts. Its expanded matrix jobs and steps then appear under the corresponding container action. The footer includes those steps as their plans arrive. Ordinary shell commands inside a container continue to appear in the log.

## Copying build output

Scroll with the mouse wheel or PgUp/PgDn. Drag over the log or hold Shift while using the arrow keys to select text. Ctrl+C copies the selection. Selection pauses following while the runner keeps recording. End returns to the newest output. With no selection, Ctrl+C cancels the build.

F2 returns to the ordinary terminal at any time and keeps the build running. Buildfab prints the full log once, then streams subsequent output. This also supports native terminal selection when OSC 52 clipboard access is disabled. The terminal's scrollback setting determines how much replayed output it retains.

Successful builds return automatically unless you are browsing history. A failure stays on screen for inspection. Press Enter or q to return to the shell with the build's exit status. Only build output enters scrollback. The TUI retains the session log in memory while it is open.

## Library choice

| Library | Fit for this interface |
| --- | --- |
| tview + tcell | TextArea supports character selection, mouse dragging, keyboard navigation and wrapping. tcell handles input, resize and screen restoration. |
| Bubble Tea | Its viewport handles scrolling. Selecting arbitrary text inside a pane and resolving it against wrapped log lines would require additional implementation. |
| tcell alone | Exposes screen cells and input events. The application would own text layout, scrolling and selection. |

Buildfab uses tview and tcell. It keeps the transcript separate from the screen so selection and replay contain only output text.

[tview TextArea](https://pkg.go.dev/github.com/rivo/tview#TextArea) · [tcell Screen](https://pkg.go.dev/github.com/gdamore/tcell/v2#Screen) · [Bubble Tea viewport](https://pkg.go.dev/github.com/charmbracelet/bubbles/viewport)
