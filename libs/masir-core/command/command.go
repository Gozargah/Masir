// Package command runs helper programs that ask nobody anything, with a limit on how long
// each may take. At the limit it ends the program and what that started.
//
// What can ask a person for something (sudo and doas, pkexec, osascript with administrator
// privileges, an editor) never runs through it: nobody's answer has a limit.
package command

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os/exec"
	"time"
)

// ErrNoAnswer is why a command that was ended at its limit failed. It is no answer to what
// the command was asked: a caller must not read it as a "no".
var ErrNoAnswer = errors.New("the command didn't finish in time")

// A variable each, so tests don't wait.
var (
	// endGrace is how long a command has to leave once it is asked to, before it is killed.
	endGrace = 2 * time.Second
	// reapWait is how long the system has to take a killed command away. One that sleeps
	// in the kernel can't be killed, and is left behind.
	reapWait = time.Second
)

// Run runs cmd, which was made with exec.Command, for at most limit. The command gets no
// terminal to read from, so its Stdin must not be one. Ending ctx ends it as the limit does,
// and then the error is ctx's.
func Run(ctx context.Context, limit time.Duration, cmd *exec.Cmd) error {
	_, err := run(ctx, limit, cmd)
	return err
}

// run also reports whether the command is gone, so that what it wrote may be read.
func run(ctx context.Context, limit time.Duration, cmd *exec.Cmd) (gone bool, err error) {
	bounded, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	group(cmd)
	if cmd.WaitDelay == 0 {
		cmd.WaitDelay = time.Second // what the command leaves running may keep its pipes
	}
	if err := bounded.Err(); err != nil {
		return true, why(ctx)
	}
	if err := cmd.Start(); err != nil {
		return true, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if errors.Is(err, exec.ErrWaitDelay) { // it ended well; something it started goes on
			err = nil
		}
		return true, err
	case <-bounded.Done():
	}
	terminate(cmd)
	select {
	case <-done:
		kill(cmd) // what it started and left
		return true, why(ctx)
	case <-time.After(endGrace):
	}
	kill(cmd)
	select {
	case <-done:
		return true, why(ctx)
	case <-time.After(reapWait):
		return false, why(ctx)
	}
}

// why a command was ended: by the caller, or by its limit.
func why(caller context.Context) error {
	if err := caller.Err(); errors.Is(err, context.Canceled) {
		return err
	}
	return ErrNoAnswer
}

// Output is Run that returns what the command wrote to stdout. Like exec.Cmd.Output, it puts
// what the command wrote to stderr in an ExitError, unless cmd.Stderr is set.
func Output(ctx context.Context, limit time.Duration, cmd *exec.Cmd) ([]byte, error) {
	var out, said bytes.Buffer
	cmd.Stdout = &out
	keep := cmd.Stderr == nil
	if keep {
		cmd.Stderr = &said
	}
	gone, err := run(ctx, limit, cmd)
	if !gone {
		return nil, err
	}
	var exit *exec.ExitError
	if keep && errors.As(err, &exit) {
		exit.Stderr = said.Bytes()
	}
	return out.Bytes(), err
}

// CombinedOutput is Run that returns what the command wrote.
func CombinedOutput(ctx context.Context, limit time.Duration, cmd *exec.Cmd) ([]byte, error) {
	var out bytes.Buffer
	var w io.Writer = &out
	cmd.Stdout, cmd.Stderr = w, w
	gone, err := run(ctx, limit, cmd)
	if !gone {
		return nil, err
	}
	return out.Bytes(), err
}
