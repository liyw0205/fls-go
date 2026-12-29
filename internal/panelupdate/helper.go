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
	"strconv"
	"strings"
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
	if _, ok := updateProbeAddress(plan.Listen); !ok {
		updateStateFile(plan.StateFile, "failed", "", "无法确认当前监听地址，请使用安装脚本更新")
		return 2
	}
	unit := detectSystemdUnit()
	if os.Getenv("FLS_GO_SERVICE_MODE") == "systemd" && unit == "" {
		updateStateFile(plan.StateFile, "failed", "", "找不到当前系统服务，请使用安装脚本更新")
		return 2
	}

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
	// An explicit start preserves the address actually in use, including --local.
	dataDir := filepath.Dir(filepath.Dir(plan.Dir))
	args := []string{"serve", "--data-dir", dataDir, "--listen", plan.Listen}
	cmd := exec.Command(exe, args...)
	detachProcess(cmd)
	devNull, _ := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if devNull != nil {
		defer devNull.Close()
		cmd.Stdout = devNull
		cmd.Stderr = devNull
	}
	if cmd.Start() == nil {
		_ = cmd.Process.Release()
	}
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

func updateProbeAddress(listen string) (string, bool) {
	host, port, err := net.SplitHostPort(listen)
	n, portErr := strconv.Atoi(port)
	if err != nil || portErr != nil || n < 1 || n > 65535 || net.ParseIP(strings.SplitN(host, "%", 2)[0]) == nil {
		return "", false
	}
	switch host {
	case "0.0.0.0":
		host = "127.0.0.1"
	case "::":
		host = "::1"
	}
	return net.JoinHostPort(host, port), true
}

func healthCheckOK(expectedVersion string, listen string) bool {
	address, ok := updateProbeAddress(listen)
	if !ok || expectedVersion == "" {
		return false
	}
	client := &http.Client{Timeout: 1500 * time.Millisecond, Transport: &http.Transport{}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	resp, err := client.Get("http://" + strings.ReplaceAll(address, "%", "%25") + "/api/v1/health")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	var result struct {
		OK   bool `json:"ok"`
		Data struct {
			Version string `json:"version"`
			Status  string `json:"status"`
		} `json:"data"`
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 8192)).Decode(&result) == nil && result.OK && result.Data.Status == "ok" && result.Data.Version == expectedVersion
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
