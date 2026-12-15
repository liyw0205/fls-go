//go:build windows

package manager

import (
	"path/filepath"

	"golang.org/x/sys/windows"
)

func windowsSystemPaths() (Paths, error) {
	programFiles, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
	if err != nil {
		return Paths{}, err
	}
	programData, err := windows.KnownFolderPath(windows.FOLDERID_ProgramData, 0)
	if err != nil {
		return Paths{}, err
	}
	root := filepath.Join(programFiles, "fls-go")
	return Paths{
		Root: root, Data: filepath.Join(programData, "fls-go"),
		Home: programData, System: true,
	}, nil
}
