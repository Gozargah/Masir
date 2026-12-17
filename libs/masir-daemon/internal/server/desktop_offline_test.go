package server

import (
	"errors"
	"testing"
)

func TestOfflineCleanupFailedStopDoesNotPublishOrResume(t *testing.T) {
	publishes, resumes := 0, 0
	cleanup := &offlineCleanup{
		control: offlineServiceControl{publish: func() error {
			publishes++
			return nil
		}},
		resume: func() error {
			resumes++
			return nil
		},
	}
	stopErr := errors.New("service state is still changing")
	if err := cleanup.stop(func() error { return stopErr }); !errors.Is(err, stopErr) {
		t.Fatalf("stop error = %v, want %v", err, stopErr)
	}
	if cleanup.stopped {
		t.Fatal("failed stop marked the service stopped")
	}
	preflightErr := errors.New("preflight failed")
	if err := cleanup.finish(preflightErr); !errors.Is(err, preflightErr) {
		t.Fatalf("finish error = %v, want %v", err, preflightErr)
	}
	if publishes != 0 || resumes != 0 {
		t.Fatalf("failed stop published=%d resumed=%d, want 0/0", publishes, resumes)
	}
}

func TestOfflineCleanupSuccessfulStopPublishesThenResumes(t *testing.T) {
	var order []string
	cleanup := &offlineCleanup{
		control: offlineServiceControl{publish: func() error {
			order = append(order, "publish")
			return nil
		}},
		resume: func() error {
			order = append(order, "resume")
			return nil
		},
	}
	if err := cleanup.stop(func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if !cleanup.stopped {
		t.Fatal("successful stop did not mark the service stopped")
	}
	if err := cleanup.finish(nil); err != nil {
		t.Fatal(err)
	}
	if len(order) != 2 || order[0] != "publish" || order[1] != "resume" {
		t.Fatalf("cleanup order = %v, want publish then resume", order)
	}
}

func TestOfflineCleanupPublishFailureSkipsResume(t *testing.T) {
	publishErr := errors.New("publish failed")
	resumes := 0
	cleanup := &offlineCleanup{
		control: offlineServiceControl{publish: func() error { return publishErr }},
		resume: func() error {
			resumes++
			return nil
		},
	}
	if err := cleanup.stop(func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	installErr := errors.New("install failed")
	err := cleanup.finish(installErr)
	if !errors.Is(err, installErr) || !errors.Is(err, publishErr) {
		t.Fatalf("finish error = %v, want install and publish errors", err)
	}
	if resumes != 0 {
		t.Fatalf("resumed %d times after failed publish", resumes)
	}
}
