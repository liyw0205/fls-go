package onboarding

import (
	"context"
	"errors"
	"strings"
	"testing"

	"fls-go/internal/operations"
	"fls-go/internal/store"
)

func TestSkippableStepsPersistAndUseOriginalReceipts(t *testing.T) {
	root := t.TempDir()
	database, err := store.Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	ops := operations.New(database)
	service := New(database, ops)
	state, err := service.Get(context.Background())
	if err != nil || state.Revision != 1 || state.NextStep != "notification" || state.Complete || state.Notification.Status != "pending" || state.Notification.ConfigurationAvailable || state.Bots.ConfigurationAvailable {
		t.Fatalf("initial onboarding state: %+v %v", state, err)
	}
	request := func(number int) operations.Request {
		return operations.Request{Principal: "admin", RequestID: strings.Repeat("a", 31) + string(rune('0'+number)), Key: strings.Repeat("b", 31) + string(rune('0'+number))}
	}
	if _, err = service.Skip(context.Background(), request(1), "bots", 1); !errors.Is(err, ErrInvalid) {
		t.Fatalf("accepted out-of-order skip: %v", err)
	}
	firstRequest := request(1)
	first, err := service.Skip(context.Background(), firstRequest, "notification", 1)
	if err != nil || first.State != "succeeded" {
		t.Fatalf("skip notification: %+v %v", first, err)
	}
	replayed, err := service.Skip(context.Background(), firstRequest, "notification", 1)
	if err != nil || replayed.ID != first.ID || string(replayed.Result) != string(first.Result) {
		t.Fatalf("lost response replay did not return original receipt: %+v %v", replayed, err)
	}
	state, err = service.Get(context.Background())
	if err != nil || state.Revision != 2 || state.NextStep != "bots" || state.Notification.Status != "skipped" {
		t.Fatalf("notification skip not durable: %+v %v", state, err)
	}
	if _, err = service.Skip(context.Background(), request(2), "bots", 1); !errors.Is(err, operations.ErrStale) {
		t.Fatalf("accepted stale revision: %v", err)
	}
	if _, err = service.Skip(context.Background(), request(3), "bots", state.Revision); err != nil {
		t.Fatal("skip bots:", err)
	}
	state, err = service.Get(context.Background())
	if err != nil || state.Revision != 3 || !state.Complete || state.NextStep != "" || state.Bots.Status != "skipped" {
		t.Fatalf("onboarding did not finish: %+v %v", state, err)
	}
	if _, err = service.Skip(context.Background(), request(4), "bots", state.Revision); !errors.Is(err, ErrInvalid) {
		t.Fatalf("accepted a new skip after completion: %v", err)
	}
	if err = database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = store.Open(context.Background(), root)
	if err != nil {
		t.Fatal("reopen:", err)
	}
	defer database.Close()
	service = New(database, operations.New(database))
	state, err = service.Get(context.Background())
	if err != nil || !state.Complete || state.Revision != 3 {
		t.Fatalf("onboarding did not persist on reopen: %+v %v", state, err)
	}
}
