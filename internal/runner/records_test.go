package runner

import "testing"

func TestEnvironmentKeysRespectPlatformCaseAndLayerOrder(t *testing.T) {
	for _, goos := range []string{"android", "linux", "windows"} {
		t.Run(goos, func(t *testing.T) {
			values := make(map[string]string)
			for _, layer := range []struct{ key, value string }{
				{"Path", "host"}, {"PATH", "global"}, {"path", "task"},
			} {
				values[environmentKey(layer.key, goos)] = layer.value
			}
			if goos == "windows" {
				if len(values) != 1 || values["PATH"] != "task" {
					t.Fatal("Windows environment duplicated case aliases", values)
				}
			} else if len(values) != 3 || values["Path"] != "host" || values["PATH"] != "global" || values["path"] != "task" {
				t.Fatal("POSIX environment lost case-sensitive keys", values)
			}
		})
	}
}
