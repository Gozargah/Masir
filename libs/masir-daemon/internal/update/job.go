package update

import (
	"context"
	"errors"
	"os"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

var (
	ErrBusy       = errors.New("an update is already running; pause or stop it first")
	ErrNotRunning = errors.New("no update is running")
	ErrNotPaused  = errors.New("the update isn't paused")
	ErrCritical   = errors.New("the update is installing and can't be interrupted now")
	ErrNotStopped = errors.New("the update finished before it could be stopped")

	errPaused  = errors.New("paused")
	errStopped = errors.New("stopped")
)

// requestKind is the terminal control action currently requested for the running
// attempt. Stop supersedes Pause, so it cannot be lost to the first cancellation
// cause recorded by context.WithCancelCause.
type requestKind uint8

const (
	requestNone requestKind = iota
	requestPause
	requestStop
)

// runAttempt is one worker goroutine. done closes after final holds the job as it
// was when this attempt ended, so controls that waited for it don't read a newer job.
type runAttempt struct {
	done  chan struct{}
	final *pb.UpdateJob
}

// Task does a whole job. It must be safe to run again after a pause: downloads resume
// from the partial files in the work directory. It reports through the Reporter.
type Task func(ctx context.Context, r *Reporter) error

// Runner runs one target's job at a time and tells watchers about every change.
type Runner struct {
	target  pb.UpdateTarget
	workDir string // partial downloads; deleted when a job is stopped

	mu       sync.Mutex
	job      *pb.UpdateJob
	task     Task
	cancel   context.CancelCauseFunc
	attempt  *runAttempt
	request  requestKind
	watchers map[chan struct{}]struct{}
}

func NewRunner(target pb.UpdateTarget, workDir string) *Runner {
	return &Runner{
		target:   target,
		workDir:  workDir,
		job:      &pb.UpdateJob{Target: target},
		watchers: map[chan struct{}]struct{}{},
	}
}

// Snapshot is the job as it is now.
func (r *Runner) Snapshot() *pb.UpdateJob {
	r.mu.Lock()
	defer r.mu.Unlock()
	return proto.Clone(r.job).(*pb.UpdateJob)
}

// Active reports whether a job is running or paused.
func (r *Runner) Active() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.task != nil
}

// Start runs task as a new job.
func (r *Runner) Start(task Task) (*pb.UpdateJob, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.task != nil {
		return nil, ErrBusy
	}
	r.task = task
	r.job = &pb.UpdateJob{Target: r.target, State: pb.UpdateState_UPDATE_STATE_CHECKING, StartedAtMs: time.Now().UnixMilli()}
	r.runLocked()
	return proto.Clone(r.job).(*pb.UpdateJob), nil
}

// Pause stops the download and keeps what arrived. Only a download can pause.
func (r *Runner) Pause() (*pb.UpdateJob, error) {
	r.mu.Lock()
	switch {
	case r.task == nil:
		r.mu.Unlock()
		return nil, ErrNotRunning
	case r.job.State == pb.UpdateState_UPDATE_STATE_PAUSED:
		job := proto.Clone(r.job).(*pb.UpdateJob)
		r.mu.Unlock()
		return job, nil
	case r.request == requestStop:
		r.mu.Unlock()
		return nil, ErrNotPaused
	case r.job.State != pb.UpdateState_UPDATE_STATE_DOWNLOADING && r.job.State != pb.UpdateState_UPDATE_STATE_CHECKING:
		r.mu.Unlock()
		return nil, ErrCritical
	}
	if r.request == requestNone {
		r.request = requestPause
		r.cancel(errPaused)
	}
	at := r.attempt
	r.mu.Unlock()
	<-at.done
	job := proto.Clone(at.final).(*pb.UpdateJob)
	if job.State != pb.UpdateState_UPDATE_STATE_PAUSED {
		// A concurrent Stop superseded this pause (or the job finished first).
		return nil, ErrNotPaused
	}
	return job, nil
}

// Resume continues a paused job.
func (r *Runner) Resume() (*pb.UpdateJob, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.task == nil || r.job.State != pb.UpdateState_UPDATE_STATE_PAUSED {
		return nil, ErrNotPaused
	}
	r.job.Error = ""
	r.setLocked(pb.UpdateState_UPDATE_STATE_DOWNLOADING)
	r.runLocked()
	return proto.Clone(r.job).(*pb.UpdateJob), nil
}

// Stop ends a running or paused job and deletes its partial downloads.
func (r *Runner) Stop() (*pb.UpdateJob, error) {
	r.mu.Lock()
	if r.task == nil {
		r.mu.Unlock()
		return nil, ErrNotRunning
	}
	state := r.job.State
	switch {
	case state == pb.UpdateState_UPDATE_STATE_INSTALLING || state == pb.UpdateState_UPDATE_STATE_RESTARTING:
		r.mu.Unlock()
		return nil, ErrCritical
	case state == pb.UpdateState_UPDATE_STATE_PAUSED: // nothing running
		r.finishLocked(pb.UpdateState_UPDATE_STATE_STOPPED, "")
		// Keep the reservation while deleting: a new job must not recreate files
		// in this directory until cleanup has finished.
		os.RemoveAll(r.workDir)
		job := proto.Clone(r.job).(*pb.UpdateJob)
		r.mu.Unlock()
		return job, nil
	case Finished(state):
		// The task already published a terminal state; finalization will keep it.
		r.mu.Unlock()
		return nil, ErrNotStopped
	}
	// Stop supersedes a pending pause, even though the context's first cause stays
	// errPaused. Finalization, the install gate and the error return all consult
	// this request under r.mu.
	r.request = requestStop
	r.cancel(errStopped)
	at := r.attempt
	r.mu.Unlock()
	<-at.done
	job := proto.Clone(at.final).(*pb.UpdateJob)
	if job.State != pb.UpdateState_UPDATE_STATE_STOPPED {
		return nil, ErrNotStopped
	}
	return job, nil
}

// Watch returns a channel that receives after every change, and a function to stop.
func (r *Runner) Watch() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	r.mu.Lock()
	r.watchers[ch] = struct{}{}
	r.mu.Unlock()
	return ch, func() {
		r.mu.Lock()
		delete(r.watchers, ch)
		r.mu.Unlock()
	}
}

// Finished reports whether a job state is final.
func Finished(s pb.UpdateState) bool {
	switch s {
	case pb.UpdateState_UPDATE_STATE_DONE, pb.UpdateState_UPDATE_STATE_UP_TO_DATE,
		pb.UpdateState_UPDATE_STATE_FAILED, pb.UpdateState_UPDATE_STATE_STOPPED,
		pb.UpdateState_UPDATE_STATE_RESTARTING, pb.UpdateState_UPDATE_STATE_BLOCKED:
		return true
	}
	return false
}

// runLocked starts the task's goroutine. Expects r.mu held.
func (r *Runner) runLocked() {
	ctx, cancel := context.WithCancelCause(context.Background())
	r.cancel = cancel
	r.request = requestNone
	at := &runAttempt{done: make(chan struct{})}
	r.attempt = at
	task := r.task
	rep := &Reporter{r: r}
	go func() {
		defer close(at.done)
		err := task(ctx, rep)
		r.mu.Lock()
		switch r.request {
		case requestStop:
			r.finishLocked(pb.UpdateState_UPDATE_STATE_STOPPED, "")
			// Cleanup under r.mu so a new job cannot prepare in workDir while
			// an old stop is still deleting it.
			os.RemoveAll(r.workDir)
		case requestPause:
			r.setLocked(pb.UpdateState_UPDATE_STATE_PAUSED)
		default:
			switch {
			case err != nil:
				r.finishLocked(pb.UpdateState_UPDATE_STATE_FAILED, err.Error())
			case !Finished(r.job.State):
				r.finishLocked(pb.UpdateState_UPDATE_STATE_DONE, "")
			default: // the task set its own final state (up to date, restarting)
				r.finishLocked(r.job.State, "")
			}
		}
		r.request = requestNone
		at.final = proto.Clone(r.job).(*pb.UpdateJob)
		r.mu.Unlock()
		cancel(nil)
	}()
}

// finishLocked ends the job in state. Expects r.mu held.
func (r *Runner) finishLocked(state pb.UpdateState, msg string) {
	r.task = nil
	r.job.Error = msg
	r.job.FinishedAtMs = time.Now().UnixMilli()
	r.setLocked(state)
}

func (r *Runner) setLocked(state pb.UpdateState) {
	r.job.State = state
	r.notifyLocked()
}

func (r *Runner) notifyLocked() {
	for ch := range r.watchers {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// Reporter is how a task describes its progress.
type Reporter struct{ r *Runner }

func (p *Reporter) update(fn func(j *pb.UpdateJob)) {
	p.r.mu.Lock()
	defer p.r.mu.Unlock()
	fn(p.r.job)
	p.r.notifyLocked()
}

// Snapshot is the job as it is now, for analytics at the end of a task.
func (p *Reporter) Snapshot() *pb.UpdateJob { return p.r.Snapshot() }

// BeginInstall atomically checks that the attempt hasn't been paused or stopped and
// publishes INSTALLING. Tasks must call it before their first irreversible write.
func (p *Reporter) BeginInstall() error {
	r := p.r
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.request != requestNone {
		return context.Canceled
	}
	if r.job.State == pb.UpdateState_UPDATE_STATE_INSTALLING {
		return nil
	}
	r.setLocked(pb.UpdateState_UPDATE_STATE_INSTALLING)
	return nil
}

func (p *Reporter) State(s pb.UpdateState) { p.update(func(j *pb.UpdateJob) { j.State = s }) }
func (p *Reporter) Version(v string)       { p.update(func(j *pb.UpdateJob) { j.Version = v }) }
func (p *Reporter) File(name string)       { p.update(func(j *pb.UpdateJob) { j.File = name }) }
func (p *Reporter) StagedDir(d string)     { p.update(func(j *pb.UpdateJob) { j.StagedDir = d }) }

// Rules records the enabled rules that stopped the job, without changing its state.
func (p *Reporter) Rules(problems []*pb.RuleProblem) {
	p.update(func(j *pb.UpdateJob) { j.BlockedRules = problems })
}

// Blocked ends the job without installing: the new data can't build these enabled rules.
func (p *Reporter) Blocked(problems []*pb.RuleProblem) {
	p.update(func(j *pb.UpdateJob) {
		j.BlockedRules = problems
		j.State = pb.UpdateState_UPDATE_STATE_BLOCKED
	})
}

// Bytes sets the progress: done so far (including partial files from before a pause)
// and the total.
func (p *Reporter) Bytes(done, total int64) {
	p.update(func(j *pb.UpdateJob) { j.BytesDone, j.BytesTotal = done, total })
}

// Add counts n more bytes downloaded (negative when a download starts over).
func (p *Reporter) Add(n int64) {
	p.update(func(j *pb.UpdateJob) { j.BytesDone = max(j.BytesDone+n, 0) })
}
