//go:build linux || android

package manager

import (
	"fls-go/internal/platform"
	"os"
)

func switchDirectories(root *os.Root, stage, host string) error {
	return platform.ExchangeDirectories(root, stage, "current")
}
