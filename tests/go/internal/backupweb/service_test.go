package backupweb

import (
	"errors"
	"testing"
	"time"
)

func TestBackupServiceCloseJoinsActiveUploadAndRejectsAdmissions(t *testing.T) {
	service, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	release, err := service.Acquire()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Acquire(); !errors.Is(err, ErrCapacity) {
		t.Fatal("second upload was admitted", err)
	}
	done := make(chan struct{})
	go func() { service.Close(); close(done) }()
	select {
	case <-done:
		t.Fatal("close returned before active upload released its resources")
	case <-time.After(50 * time.Millisecond):
	}
	release()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("close did not join completed upload")
	}
	if _, err := service.Acquire(); !errors.Is(err, ErrCapacity) {
		t.Fatal("closed service admitted new upload", err)
	}
	service.Close()
}

func TestBackupServiceCloseWithoutUpload(t *testing.T) {
	service, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	service.Close()
	if _, err := service.Acquire(); !errors.Is(err, ErrCapacity) {
		t.Fatal("closed service accepted upload", err)
	}
}
