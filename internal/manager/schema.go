package manager

import (
	"encoding/binary"
	"errors"
	"io"
	"os"

	"fls-go/internal/schema"
)

// Inspect only the fixed SQLite header; installation must not open a writable
// database or run migrations. The service validates integrity and the ledger.
func checkDatabaseSchema(runtimeRoot string, compatible schema.Range) error {
	root, err := os.OpenRoot(runtimeRoot)
	if errors.Is(err, os.ErrNotExist) {
		if compatible.Min == 0 {
			return nil
		}
		return errors.New("package does not accept a new database")
	}
	if err != nil {
		return err
	}
	defer root.Close()
	info, err := root.Lstat("data")
	if errors.Is(err, os.ErrNotExist) && compatible.Min == 0 {
		return nil
	}
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("unsafe database directory")
	}
	data, err := root.OpenRoot("data")
	if err != nil {
		return err
	}
	defer data.Close()
	for _, name := range []string{"panel.sqlite-journal", "panel.sqlite-wal", "panel.sqlite-shm"} {
		info, err := data.Lstat(name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !info.Mode().IsRegular() || info.Size() != 0 || name != "panel.sqlite-journal" {
			return errors.New("database journal requires recovery before replacement")
		}
	}
	info, err = data.Lstat("panel.sqlite")
	if errors.Is(err, os.ErrNotExist) && compatible.Min == 0 {
		return nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() < 100 {
		return errors.New("unsafe or incomplete database header")
	}
	file, err := data.Open("panel.sqlite")
	if err != nil {
		return err
	}
	defer file.Close()
	actual, err := file.Stat()
	if err != nil || !os.SameFile(info, actual) {
		return errors.New("database changed while opening")
	}
	var header [100]byte
	if _, err := io.ReadFull(file, header[:]); err != nil || string(header[:16]) != "SQLite format 3\x00" {
		return errors.New("invalid database header")
	}
	version := uint64(binary.BigEndian.Uint32(header[60:64]))
	if version < uint64(compatible.Min) || version > uint64(compatible.Max) {
		return errors.New("existing database schema is outside the package compatibility range; use the verified candidate's external fls-go binary")
	}
	return nil
}
