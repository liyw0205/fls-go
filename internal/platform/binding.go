package platform

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
)

const BindingName = ".fls-go-runtime.json"

type RuntimeBinding struct {
	ID      string `json:"instance_id"`
	Root    string `json:"installation_root"`
	DataDir string `json:"data_dir"`
}

func LoadRuntimeBinding(executable string) (*RuntimeBinding, error) {
	dir, err := os.OpenRoot(filepath.Dir(executable))
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	info, err := dir.Lstat(BindingName)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > 4096 {
		return nil, errors.New("unsafe runtime binding")
	}
	file, err := dir.Open(BindingName)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var binding RuntimeBinding
	if err := json.NewDecoder(io.LimitReader(file, 4096)).Decode(&binding); err != nil {
		return nil, err
	}
	expected, expectedErr := os.Stat(filepath.Join(binding.Root, "current"))
	actual, actualErr := os.Stat(filepath.Dir(executable))
	if len(binding.ID) != 32 || !filepath.IsAbs(binding.Root) || !filepath.IsAbs(binding.DataDir) || expectedErr != nil || actualErr != nil || !os.SameFile(expected, actual) {
		return nil, errors.New("runtime binding does not belong to this installation")
	}
	return &binding, nil
}

func CheckInstallationReady(rootPath string) error {
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return err
	}
	defer root.Close()
	if _, err := root.Lstat("journal.json"); err == nil {
		return ErrBusy
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
