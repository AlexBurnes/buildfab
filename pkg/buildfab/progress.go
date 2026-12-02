package buildfab

import "context"

// ProgressObserver receives the expanded plan before execution and synchronous status changes.
// The pointers identify nodes. Copy display data during Plan to avoid reading live execution state.
// Direct action and single-step commands report StepProgress with a nil step.
type ProgressObserver interface {
	Plan(*HierarchicalDAG)
	JobProgress(*JobNode, JobExecutionStatus)
	StepProgress(*ExecutableStep, StepStatus)
}

// Optional extension used by the CLI to attach the mounted child runner's JSON updates.
type containerProgressObserver interface {
	ContainerProgress(*ExecutableStep, string) func(string)
}

type progressCallback struct {
	JobExecutionCallback
	observer ProgressObserver
}

func (p progressCallback) OnJobStart(ctx context.Context, j *JobNode) {
	p.observer.JobProgress(j, JobExecutionStatusRunning)
	p.JobExecutionCallback.OnJobStart(ctx, j)
}
func (p progressCallback) OnJobComplete(ctx context.Context, j *JobNode) {
	p.observer.JobProgress(j, j.Status)
	p.JobExecutionCallback.OnJobComplete(ctx, j)
}
func (p progressCallback) OnStepStart(ctx context.Context, j *JobNode, s *ExecutableStep) {
	p.observer.StepProgress(s, StepStatusRunning)
	p.JobExecutionCallback.OnStepStart(ctx, j, s)
}
func (p progressCallback) OnStepComplete(ctx context.Context, j *JobNode, s *ExecutableStep, r StepResult) {
	p.observer.StepProgress(s, r.Status)
	p.JobExecutionCallback.OnStepComplete(ctx, j, s, r)
}
