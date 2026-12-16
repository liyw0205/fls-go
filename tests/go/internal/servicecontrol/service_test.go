package servicecontrol

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"fls-go/internal/operations"
	"fls-go/internal/store"
)

func controlRequest(n byte) operations.Request {
	return operations.Request{Principal: "admin", RequestID: strings.Repeat(string(n), 32), Key: strings.Repeat(string(n+1), 32)}
}

func TestSubmitRecordsIntentAndDoesNotReplayCallback(t *testing.T) {
	db, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var calls atomic.Int32
	done := make(chan string, 1)
	controller := New(operations.New(db), "instance-a", "systemd", func(action string) {
		calls.Add(1)
		done <- action
	})
	request := controlRequest('a')
	receipt, err := controller.Submit(context.Background(), request, "restart", "instance-a")
	if err != nil || receipt.State != "accepted" || receipt.Kind != "service.control" {
		t.Fatalf("submit failed: %#v %v", receipt, err)
	}
	if action := <-done; action != "restart" {
		t.Fatalf("unexpected callback action %q", action)
	}
	replay, err := controller.Submit(context.Background(), request, "restart", "instance-a")
	if err != nil || replay.ID != receipt.ID {
		t.Fatalf("replay did not return original receipt: %#v %v", replay, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("idempotent replay invoked callback %d times", calls.Load())
	}
}

func TestSubmitRejectsChangedInstanceAndInvalidAction(t *testing.T) {
	db, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	controller := New(operations.New(db), "instance-a", "windows", func(string) {})
	if _, err := controller.Submit(context.Background(), controlRequest('b'), "stop", "instance-b"); !errors.Is(err, ErrInstanceChange) {
		t.Fatalf("changed instance error = %v", err)
	}
	if _, err := controller.Submit(context.Background(), controlRequest('c'), "start", "instance-a"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid action error = %v", err)
	}
}
