package releasearchive

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	MaxArchive  = 128 << 20
	MaxExpanded = 256 << 20
	MaxMember   = 128 << 20
	MaxEntries  = 32
)

var rootPattern = regexp.MustCompile(`^fls-go_(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-(dev|rc)\.[1-9][0-9]*)?_(linux_(amd64|arm64)|termux_arm64)$`)

type Entry struct {
	Data []byte
	Mode fs.FileMode
}
type Archive struct {
	Root  string
	Files map[string]Entry
}

func AllowedFiles(root string) []string {
	files := []string{"THIRD_PARTY_NOTICES", "RUNNING.md", "LICENSE"}
	return append(files, "fls-go")
}

func Mode(name string) fs.FileMode {
	if name == "fls-go" {
		return 0755
	}
	return 0644
}

func validate(archive Archive, format string) error {
	if !rootPattern.MatchString(archive.Root) {
		return errors.New("invalid archive root")
	}
	if format != "tar.gz" {
		return errors.New("unsupported archive format")
	}
	allowed := make(map[string]bool)
	for _, name := range AllowedFiles(archive.Root) {
		allowed[name] = true
	}
	total := 0
	for name, entry := range archive.Files {
		if !allowed[name] {
			return fmt.Errorf("forbidden archive member: %s", name)
		}
		if len(entry.Data) == 0 || len(entry.Data) > MaxMember {
			return fmt.Errorf("empty or oversized member: %s", name)
		}
		if entry.Mode != Mode(name) {
			return fmt.Errorf("unsafe member permissions: %s", name)
		}
		total += len(entry.Data)
		if total > MaxExpanded {
			return errors.New("archive expanded size exceeded")
		}
	}
	for name := range allowed {
		if name != "LICENSE" && archive.Files[name].Data == nil {
			return fmt.Errorf("missing archive member: %s", name)
		}
	}
	return nil
}

func Write(w io.Writer, archive Archive, format string, epoch int64) error {
	if err := validate(archive, format); err != nil {
		return err
	}
	if epoch < 315532800 {
		return errors.New("archive epoch must be >= 1980-01-01")
	}
	stamp := time.Unix(epoch, 0).UTC()
	names := make([]string, 0, len(archive.Files))
	for name := range archive.Files {
		names = append(names, name)
	}
	sort.Strings(names)
	compressed, err := gzip.NewWriterLevel(w, gzip.BestCompression)
	if err != nil {
		return err
	}
	compressed.Header.ModTime = time.Unix(0, 0)
	writer := tar.NewWriter(compressed)
	if err := writer.WriteHeader(&tar.Header{Name: archive.Root + "/", Typeflag: tar.TypeDir, Mode: 0755, ModTime: stamp, Format: tar.FormatUSTAR}); err != nil {
		return err
	}
	for _, name := range names {
		entry := archive.Files[name]
		if err := writer.WriteHeader(&tar.Header{Name: archive.Root + "/" + name, Typeflag: tar.TypeReg, Mode: int64(entry.Mode), Size: int64(len(entry.Data)), ModTime: stamp, Format: tar.FormatUSTAR}); err != nil {
			return err
		}
		if _, err := writer.Write(entry.Data); err != nil {
			return err
		}
	}
	return errors.Join(writer.Close(), compressed.Close())
}

func Read(reader io.Reader, format string) (Archive, error) {
	data, err := io.ReadAll(io.LimitReader(reader, MaxArchive+1))
	if err != nil {
		return Archive{}, err
	}
	if len(data) == 0 || len(data) > MaxArchive {
		return Archive{}, errors.New("empty or oversized archive")
	}
	archive := Archive{Files: make(map[string]Entry)}
	rootSeen := false
	count := 0
	total := uint64(0)
	memberName := func(path string, directory bool) (string, error) {
		count++
		if count > MaxEntries {
			return "", errors.New("archive entry limit exceeded")
		}
		if strings.ContainsAny(path, "\\:\x00") {
			return "", errors.New("unsafe archive path")
		}
		parts := strings.Split(strings.TrimSuffix(path, "/"), "/")
		if len(parts) == 0 || !rootPattern.MatchString(parts[0]) {
			return "", errors.New("unsafe archive root")
		}
		if archive.Root == "" {
			archive.Root = parts[0]
		}
		if archive.Root != parts[0] {
			return "", errors.New("multiple archive roots")
		}
		if directory {
			if len(parts) != 1 || rootSeen || path != archive.Root+"/" {
				return "", errors.New("unexpected or duplicate directory")
			}
			rootSeen = true
			return "", nil
		}
		if len(parts) != 2 || strings.HasSuffix(path, "/") {
			return "", errors.New("nested or unsafe archive member")
		}
		name := parts[1]
		allowed := false
		for _, candidate := range AllowedFiles(archive.Root) {
			if name == candidate {
				allowed = true
			}
		}
		if !allowed {
			return "", fmt.Errorf("forbidden archive member: %s", name)
		}
		if _, exists := archive.Files[name]; exists {
			return "", errors.New("duplicate archive member")
		}
		return name, nil
	}
	readMember := func(name string, size uint64, mode fs.FileMode, r io.Reader) error {
		if mode != Mode(name) {
			return fmt.Errorf("unsafe member permissions: %s", name)
		}
		if size == 0 || size > MaxMember || size > MaxExpanded-total {
			return errors.New("archive size limit exceeded")
		}
		content, err := io.ReadAll(io.LimitReader(r, int64(size)+1))
		if err != nil {
			return err
		}
		if uint64(len(content)) != size {
			return errors.New("archive member size mismatch")
		}
		total += size
		archive.Files[name] = Entry{Data: content, Mode: mode}
		return nil
	}
	if format != "tar.gz" {
		return Archive{}, errors.New("unsupported archive format")
	}
	{
		compressed := bytes.NewReader(data)
		gz, err := gzip.NewReader(compressed)
		if err != nil {
			return Archive{}, err
		}
		gz.Multistream(false)
		expanded, err := io.ReadAll(io.LimitReader(gz, MaxExpanded+1))
		closeErr := gz.Close()
		if err != nil || closeErr != nil {
			return Archive{}, errors.Join(err, closeErr)
		}
		if len(expanded) > MaxExpanded || compressed.Len() != 0 {
			return Archive{}, errors.New("oversized or concatenated gzip")
		}
		raw := bytes.NewReader(expanded)
		reader := tar.NewReader(raw)
		for {
			header, err := reader.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return Archive{}, err
			}
			if header.Typeflag != tar.TypeDir && header.Typeflag != tar.TypeReg && header.Typeflag != tar.TypeRegA {
				return Archive{}, errors.New("tar links or special entries are forbidden")
			}
			if header.Linkname != "" {
				return Archive{}, errors.New("unexpected tar link metadata")
			}
			name, err := memberName(header.Name, header.Typeflag == tar.TypeDir)
			if err != nil {
				return Archive{}, err
			}
			if name == "" {
				if header.Size != 0 || header.Mode != 0755 {
					return Archive{}, errors.New("unsafe directory permissions or payload")
				}
				continue
			}
			if header.Size < 0 {
				return Archive{}, errors.New("negative archive member size")
			}
			if err := readMember(name, uint64(header.Size), fs.FileMode(header.Mode), reader); err != nil {
				return Archive{}, err
			}
		}
		padding, _ := io.ReadAll(raw)
		for _, value := range padding {
			if value != 0 {
				return Archive{}, errors.New("trailing tar payload")
			}
		}
	}
	if !rootSeen {
		return Archive{}, errors.New("missing root directory entry")
	}
	if err := validate(archive, format); err != nil {
		return Archive{}, err
	}
	return archive, nil
}
