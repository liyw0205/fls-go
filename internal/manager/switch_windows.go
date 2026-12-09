package manager

import "os"

func switchDirectories(root *os.Root, stage, host string) error {
	if err := root.Rename("current", stage+"-old"); err != nil {
		return err
	}
	return root.Rename(stage, "current")
}
