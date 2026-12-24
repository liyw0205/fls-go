package panelupdate

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type helperPlan struct {
	ID        string `json:"id"`
	Dir       string `json:"dir"`
	ExePath   string `json:"exe_path"`
	Staged    string `json:"staged"`
	StateFile string `json:"state_file"`
	Backup    string `json:"backup"`
	Listen    string `json:"listen"`
}

func updateStateFile(path, phase, version, errMsg string) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return
	}
	m["phase"] = phase
	m["changed_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	if phase == "succeeded" || phase == "failed" || phase == "rolled_back" {
		m["finished_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	}
	if errMsg != "" {
		m["error"] = errMsg
	}
	data, _ := json.Marshal(m)
	tmp := path + ".tmp"
	_ = os.WriteFile(tmp, data, 0o600)
	_ = os.Rename(tmp, path)
}

func detectSystemdUnit() string {
	if _, err := os.Stat("/run/systemd/system"); err != nil {
		return ""
	}
	if _, err := exec.LookPath("systemctl"); err != nil {
		return ""
	}
	for _, name := range []string{"fls-go.service"} {
		if _, err := os.Stat(filepath.Join("/etc/systemd/system", name)); err == nil {
			return name
		}
	}
	return ""
}

func RunHelper(planPath string) int {
	// Ensure we can resolve system binaries.
	os.Setenv("PATH", "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:"+os.Getenv("PATH"))
	raw, err := os.ReadFile(planPath)
	if err != nil {
		return 1
	}
	var plan helperPlan
	if json.Unmarshal(raw, &plan) != nil || plan.ExePath == "" || plan.Staged == "" {
		return 2
	}
	unit := detectSystemdUnit()

	// 1. Stop systemd service if present (ensure it is fully stopped before swapping).
	if unit != "" {
		_ = exec.Command("systemctl", "stop", unit).Run()
	}
	// Wait up to 20s for old process to exit (old process sends SIGTERM itself).
	time.Sleep(2 * time.Second)

	// Backup current binary.
	if err := copyBinary(plan.ExePath, plan.Backup); err != nil {
		updateStateFile(plan.StateFile, "failed", "", "备份当前程序失败："+err.Error())
		startService(unit, plan.ExePath, plan)
		return 3
	}

	// 2. Atomic rename staged binary onto exe path.
	tmp := plan.ExePath + ".new"
	if err := copyBinary(plan.Staged, tmp); err != nil {
		_ = os.Rename(plan.Backup, plan.ExePath)
		updateStateFile(plan.StateFile, "failed", "", "写入新二进制失败："+err.Error())
		startService(unit, plan.ExePath, plan)
		return 4
	}
	_ = os.Chmod(tmp, 0o755)
	if err := os.Rename(tmp, plan.ExePath); err != nil {
		updateStateFile(plan.StateFile, "failed", "", "替换二进制失败："+err.Error())
		startService(unit, plan.ExePath, plan)
		return 5
	}

	// 3. Start new service and health check.
	startService(unit, plan.ExePath, plan)
	newVersion := strings.TrimPrefix(readExpectedVersion(plan.StateFile), "v")
	healthy := false
	for i := 0; i < 30; i++ {
		time.Sleep(time.Second)
		if healthCheckOK(newVersion, plan.Listen) {
			healthy = true
			break
		}
	}
	if healthy {
		updateStateFile(plan.StateFile, "succeeded", "", "")
		_ = os.Remove(plan.Backup)
		return 0
	}

	// 4. Rollback on failure.
	updateStateFile(plan.StateFile, "failed", "", "新版本启动未通过健康检查，正在回滚…")
	if unit != "" {
		_ = exec.Command("systemctl", "stop", unit).Run()
		time.Sleep(time.Second)
	}
	if err := os.Rename(plan.Backup, plan.ExePath); err == nil {
		startService(unit, plan.ExePath, plan)
		updateStateFile(plan.StateFile, "rolled_back", "", "更新后启动失败，已自动回滚到原版本")
	} else {
		updateStateFile(plan.StateFile, "failed", "", "回滚失败，请手动恢复程序文件")
	}
	return 6
}

func startService(unit, exe string, plan helperPlan) {
	if unit != "" {
		_ = exec.Command("systemctl", "start", unit).Run()
		return
	}
	// Non-systemd: relaunch detached with same data dir (parent of state dir or --data-dir in /proc).
	dataDir := strings.TrimSuffix(plan.Dir, filepath.Join("panel-update", plan.ID))
	args := []string{"serve", "--data-dir", dataDir}
	if raw, err := os.ReadFile(filepath.Join(plan.ExePath, "..", "fls-go")); err == nil {
		_ = raw
	}
	cmd := exec.Command(exe, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	devNull, _ := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if devNull != nil {
		cmd.Stdout = devNull
		cmd.Stderr = devNull
	}
	_ = cmd.Start()
}

func readExpectedVersion(stateFile string) string {
	raw, err := os.ReadFile(stateFile)
	if err != nil {
		return ""
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) == nil {
		if v, ok := m["version"].(string); ok {
			return v
		}
	}
	return ""
}

func healthCheckOK(expectedVersion string, listen string) bool {
	ports := []string{}
	if _, port, err := net.SplitHostPort(listen); err == nil && port != "" {
		ports = append(ports, port)
	}
	ports = append(ports, "5700", "5701", "5702")
	// Try default ports: prefer reading from listening process if configured; try 5700 first, then common.
	for _, p := range ports {
		for _, host := range []string{"127.0.0.1", "localhost"} {
			u := "http://" + host + ":" + p + "/api/v1/health"
			client := &http.Client{Timeout: 1500 * time.Millisecond}
			resp, err := client.Get(u)
			if err != nil {
				continue
			}
			body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			resp.Body.Close()
			if err != nil || resp.StatusCode != http.StatusOK {
				continue
			}
			var d struct {
				Data struct {
					Version string `json:"version"`
					Status  string `json:"status"`
				} `json:"data"`
			}
			if json.Unmarshal(body, &d) == nil && d.Data.Status == "ok" {
				if expectedVersion == "" || d.Data.Version == expectedVersion {
					return true
				}
			}
		}
	}
	return false
}

func copyBinary(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	closeErr := out.Close()
	if err != nil || closeErr != nil {
		_ = os.Remove(tmp)
		return errors.Join(err, closeErr)
	}
	return os.Rename(tmp, dst)
}
