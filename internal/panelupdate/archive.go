package panelupdate

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

func extractTarGzBinary(archivePath, assetName, dest string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	wantSuffix := "/fls-go"
	found := false
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		name := strings.TrimPrefix(filepath.ToSlash(hdr.Name), "./")
		if strings.HasSuffix(name, wantSuffix) && !strings.Contains(strings.TrimSuffix(name, wantSuffix), "/fls-go") {
			out, err := os.OpenFile(dest, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
			if err != nil {
				return err
			}
			_, err = io.Copy(out, io.LimitReader(tr, 128<<20))
			closeErr := out.Close()
			if err != nil || closeErr != nil {
				return errors.Join(err, closeErr)
			}
			found = true
			break
		}
	}
	if !found {
		return errors.New("安装包内未找到 fls-go 可执行文件")
	}
	_ = assetName
	return nil
}
