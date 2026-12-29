package prootruntime

import (
	"debug/elf"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"fls-go/internal/manager"
	"fls-go/internal/platform"
)

type Config struct {
	Root, RuntimeDir, ProgramDir, Listen string
}

const DefaultListen = "0.0.0.0:5700"

// healthAddress maps wildcard service listeners to a local readiness probe.
// Lifecycle commands still use the private Unix socket, never the web listener.
func healthAddress(listen string) (string, error) {
	host, port, err := net.SplitHostPort(listen)
	number, portErr := strconv.Atoi(port)
	ip := net.ParseIP(host)
	if err != nil || portErr != nil || number < 1 || number > 65535 || ip == nil || (!ip.IsLoopback() && !ip.IsUnspecified()) {
		return "", errors.New("PRoot needs a loopback or all-interfaces address and a port from 1 to 65535")
	}
	if ip.IsUnspecified() {
		if ip.To4() != nil {
			host = "127.0.0.1"
		} else {
			host = "::1"
		}
	}
	return net.JoinHostPort(host, port), nil
}

func deploymentListen(value, inherited string) string {
	if value == "" {
		if inherited != "" {
			return inherited
		}
		return DefaultListen
	}
	if value == "local" {
		_, port, err := net.SplitHostPort(inherited)
		if err != nil {
			port = "5700"
		}
		return net.JoinHostPort("127.0.0.1", port)
	}
	return value
}

func checkedPath(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || strings.ContainsAny(path, ":\x00\r\n") {
		return errors.New("runtime paths must be clean absolute paths without bind separators")
	}
	for current := path; ; current = filepath.Dir(current) {
		info, err := os.Lstat(current)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err == nil && (info.Mode()&os.ModeSymlink != 0 || current != path && !info.IsDir()) {
			return errors.New("linked runtime paths are forbidden")
		}
		if filepath.Dir(current) == current {
			return nil
		}
	}
}

func executable(path string) error {
	if err := checkedPath(path); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 || info.Mode().Perm()&0022 != 0 {
		return errors.New("runtime executable must be a non-writable regular executable")
	}
	return nil
}

func runtimeRoot(path string) error {
	if err := checkedPath(path); err != nil {
		return err
	}
	home, _ := os.UserHomeDir()
	if filepath.Dir(path) == path || path == home {
		return errors.New("unsafe proot runtime root")
	}
	if len(filepath.Join(path, "control", "control.sock")) >= 108 {
		return errors.New("runtime root exceeds the Unix control socket path limit")
	}
	return nil
}

func runtimeExecutableForArchitecture(path, architecture string) error {
	if err := executable(path); err != nil {
		return err
	}
	file, err := elf.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	class, machine, ok := runtimeELFPlatform(architecture)
	if !ok {
		return ErrUnsupported
	}
	if file.Class != class || file.Machine != machine {
		return fmt.Errorf("runtime ELF platform mismatch: %s", path)
	}
	return nil
}

func runtimeELFPlatform(architecture string) (elf.Class, elf.Machine, bool) {
	switch architecture {
	case "amd64":
		return elf.ELFCLASS64, elf.EM_X86_64, true
	case "aarch64":
		return elf.ELFCLASS64, elf.EM_AARCH64, true
	case "arm":
		return elf.ELFCLASS32, elf.EM_ARM, true
	default:
		return 0, 0, false
	}
}

func runtimeArchitecture() (string, bool) {
	switch runtime.GOARCH {
	case "amd64":
		return "amd64", true
	case "arm64":
		return "aarch64", true
	default:
		return "", false
	}
}

func validateRuntimeFiles(runtimeDir string) error {
	architecture, ok := runtimeArchitecture()
	if !ok {
		return ErrUnsupported
	}
	return validateRuntimeFilesForArchitecture(runtimeDir, architecture)
}

func validateRuntimeFilesForArchitecture(runtimeDir, architecture string) error {
	for _, path := range []string{
		filepath.Join(runtimeDir, "bin", "proot"),
		filepath.Join(runtimeDir, "libexec", "proot", "loader"),
		filepath.Join(runtimeDir, "rootfs", "usr", "bin", "env"),
	} {
		if err := runtimeExecutableForArchitecture(path, architecture); err != nil {
			return err
		}
	}
	for _, name := range []string{"libandroid-shmem.so", "libtalloc.so.2.6.0"} {
		path := filepath.Join(runtimeDir, "lib", name)
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 {
			return errors.New("runtime library must be a non-writable regular file")
		}
	}
	for _, name := range []string{"libtalloc.so", "libtalloc.so.2"} {
		path := filepath.Join(runtimeDir, "lib", name)
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink == 0 {
			return errors.New("runtime libtalloc aliases must be symbolic links")
		}
		target, err := os.Readlink(path)
		if err != nil || target != "libtalloc.so.2.6.0" {
			return errors.New("runtime libtalloc alias target changed")
		}
	}
	certificateBundle := filepath.Join(runtimeDir, "rootfs", "etc", "ssl", "certs", "ca-certificates.crt")
	info, err := os.Lstat(certificateBundle)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() < 1024 || info.Mode().Perm()&0022 != 0 {
		return errors.New("runtime CA bundle must be a non-writable regular file")
	}
	for path, target := range map[string]string{
		filepath.Join(runtimeDir, "rootfs", "etc", "ssl", "cert.pem"):        "certs/ca-certificates.crt",
		filepath.Join(runtimeDir, "rootfs", "usr", "lib", "ssl", "cert.pem"): "/etc/ssl/certs/ca-certificates.crt",
		filepath.Join(runtimeDir, "rootfs", "usr", "lib", "ssl", "certs"):    "/etc/ssl/certs",
	} {
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		actual, err := os.Readlink(path)
		if err != nil || info.Mode()&os.ModeSymlink == 0 || actual != target {
			return errors.New("runtime CA bundle aliases changed")
		}
	}
	return nil
}

func (c Config) Process(output *os.File) (platform.ProcessSpec, string, error) {
	if runtime.GOOS != "linux" && runtime.GOOS != "android" {
		return platform.ProcessSpec{}, "", ErrUnsupported
	}
	if err := runtimeRoot(c.Root); err != nil {
		return platform.ProcessSpec{}, "", err
	}
	for _, path := range []string{c.Root, c.RuntimeDir, c.ProgramDir} {
		if err := checkedPath(path); err != nil {
			return platform.ProcessSpec{}, "", err
		}
	}
	programs := filepath.Join(c.Root, "programs")
	if filepath.Dir(c.RuntimeDir) != c.Root || filepath.Base(c.RuntimeDir) != "runtime" || filepath.Dir(c.ProgramDir) != programs {
		return platform.ProcessSpec{}, "", errors.New("proot runtime and program must use the independent runtime root layout")
	}
	if err := verifyPrivateDirectory(c.RuntimeDir); err != nil {
		return platform.ProcessSpec{}, "", err
	}
	if err := verifyPrivateDirectory(programs); err != nil {
		return platform.ProcessSpec{}, "", err
	}
	if _, err := healthAddress(c.Listen); err != nil {
		return platform.ProcessSpec{}, "", err
	}
	rootfs := filepath.Join(c.RuntimeDir, "rootfs")
	proot := filepath.Join(c.RuntimeDir, "bin", "proot")
	loader := filepath.Join(c.RuntimeDir, "libexec", "proot", "loader")
	program := filepath.Join(c.ProgramDir, "fls-go")
	if err := validateRuntimeFiles(c.RuntimeDir); err != nil {
		return platform.ProcessSpec{}, "", err
	}
	for _, name := range []string{"fls-go"} {
		if err := executable(filepath.Join(c.ProgramDir, name)); err != nil {
			return platform.ProcessSpec{}, "", err
		}
	}
	pkg, err := manager.ReadPackage(c.ProgramDir, "", "", "linux_"+runtime.GOARCH)
	if err != nil {
		return platform.ProcessSpec{}, "", fmt.Errorf("Linux program package: %w", err)
	}
	data := filepath.Join(c.Root, "data-root")
	for _, protected := range []string{c.RuntimeDir, c.ProgramDir} {
		for _, name := range []string{"data-root", "control", "home", "tmp"} {
			mutable := filepath.Join(c.Root, name)
			if within(protected, mutable) || within(mutable, protected) {
				return platform.ProcessSpec{}, "", errors.New("mutable runtime paths must not overlap the program or rootfs")
			}
		}
	}
	if within(c.RuntimeDir, c.ProgramDir) || within(c.ProgramDir, c.RuntimeDir) {
		return platform.ProcessSpec{}, "", errors.New("program and runtime directories must not overlap")
	}
	args := []string{proot, "--root-id", "--link2symlink", "-r", rootfs,
		"-b", "/dev", "-b", "/proc", "-b", "/sys", "-b", c.Root + ":" + c.Root,
		"-b", c.ProgramDir + ":" + c.ProgramDir, "-w", data,
		"/usr/bin/env", "-i", "HOME=" + filepath.Join(c.Root, "home"),
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C.UTF-8", "TMPDIR=" + filepath.Join(c.Root, "tmp"), "FLS_GO_RUNTIME=proot",
		program, "serve", "--data-dir", data, "--listen", c.Listen}
	return platform.ProcessSpec{Args: args, WorkingDir: c.Root, Output: output,
		Env: []string{"PROOT_LOADER=" + loader, "PROOT_TMP_DIR=" + filepath.Join(c.Root, "tmp"),
			"LD_LIBRARY_PATH=" + filepath.Join(c.RuntimeDir, "lib"), "PATH=/system/bin:/system/xbin"}}, pkg.Manifest.Version, nil
}

func within(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}
