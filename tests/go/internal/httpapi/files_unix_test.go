//go:build linux || android

package httpapi

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestScriptHTTPLinksNeverExposeOutsideData(t *testing.T) {
	handler, _, _, root := filesRouterTest(t)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("outside contents"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "scripts/external")); err != nil {
		t.Fatal(err)
	}
	_, token, _ := apiLoginTest(t, handler, "bearer")
	headers := map[string]string{"Authorization": "Bearer " + token}
	for _, path := range []string{"/api/v1/scripts/tree?path=external", "/api/v1/scripts/file?path=external%2Fsecret", "/api/v1/scripts/file/download?path=external%2Fsecret&expected_version=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"} {
		response := authRequest(t, handler, "GET", "http://example.test"+path, "", headers)
		assertAuthCode(t, response, 403, "unsafe_path")
		if response.Body.String() == "outside contents" {
			t.Fatal("link read returned outside data")
		}
	}
}

func TestTaskConfigurationHTTPRejectsReferenceChangeDuringFileRead(t *testing.T) {
	handler, _, db, root := filesRouterTest(t)
	filename := filepath.Join(root, "scripts/content")
	file, err := os.OpenFile(filename, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	err = file.Truncate(64 << 20)
	file.Close()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.DB.Exec(`INSERT INTO tasks(id,name,command,config_path,created_at,updated_at) VALUES('config-task','Config','private command','content','2026-12-12T00:00:00Z','2026-12-12T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	_, token, _ := apiLoginTest(t, handler, "bearer")
	watch, err := syscall.InotifyInit1(syscall.IN_NONBLOCK | syscall.IN_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(watch)
	if _, err := syscall.InotifyAddWatch(watch, filename, syscall.IN_OPEN); err != nil {
		t.Fatal(err)
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- authRequest(t, handler, "GET", "http://example.test/api/v1/tasks/config-task/config-file", "", map[string]string{"Authorization": "Bearer " + token})
	}()
	deadline := time.Now().Add(5 * time.Second)
	var buffer [4096]byte
	for {
		if n, err := syscall.Read(watch, buffer[:]); n > 0 {
			break
		} else if err != nil && err != syscall.EAGAIN {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatal("configuration file was not opened")
		}
		time.Sleep(time.Millisecond)
	}
	if _, err := db.DB.Exec("UPDATE tasks SET revision=revision+1,config_path=NULL WHERE id='config-task'"); err != nil {
		t.Fatal(err)
	}
	select {
	case response := <-done:
		assertAuthCode(t, response, 409, "stale_revision")
	case <-time.After(5 * time.Second):
		t.Fatal("configuration read did not finish")
	}
}
