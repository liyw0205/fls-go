//go:build linux || android

package runner

import (
	"context"
	"reflect"
	"testing"
	"time"

	"fls-go/internal/tasks"
)

func TestRunOriginalOperationSurvivesStopAndTaskDeletion(t *testing.T) {
	s, _, service, _ := serviceFixture(t, 1)
	task := runTask(t, service, 801, tasks.Input{Name: "Original stop", Command: "while :; do sleep 1; done"})
	submission, err := s.Submit(context.Background(), runRequest(802), task.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		run, err := s.Get(context.Background(), "admin", submission.Run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if run.Status == "running" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("run did not start", run)
		}
		time.Sleep(5 * time.Millisecond)
	}
	stopped, err := s.Stop(context.Background(), runRequest(803), submission.Run.ID)
	if err != nil || stopped.Operation.ID == submission.Operation.ID {
		t.Fatal("stop did not create a distinct receipt", err)
	}
	run := awaitRun(t, s, submission.Run.ID)
	original, err := s.GetOperation(context.Background(), "admin", run.ID)
	if err != nil || original.ID != submission.Operation.ID || original.Kind != "tasks.run" || original.State != "cancelled" || run.Status != "stopped" || !run.SlotReleased {
		t.Fatal("stop replaced original execution receipt", original, run, err)
	}
	if _, err := service.Delete(context.Background(), runRequest(804), task.ID, 1); err != nil {
		t.Fatal(err)
	}
	after, err := s.GetOperation(context.Background(), "admin", run.ID)
	if err != nil || !reflect.DeepEqual(after, original) {
		t.Fatal("task deletion rewrote original result", after, err)
	}
	run, err = s.Get(context.Background(), "admin", run.ID)
	if err != nil || run.TaskID != nil || run.TaskName != task.Name {
		t.Fatal("deletion lost current history snapshot", run, err)
	}
}
