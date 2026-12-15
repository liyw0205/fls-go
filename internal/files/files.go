package files

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	MaxContent  = 2 << 20
	MaxEntries  = 10000
	MaxSnapshot = 512 << 20
	MaxReads    = 4
	MaxUpdates  = 4
)

var (
	ErrInvalid       = errors.New("invalid script path or query")
	ErrUnsafe        = errors.New("script path is not a real directory or single-link regular file")
	ErrStale         = errors.New("script snapshot changed")
	ErrTooLarge      = errors.New("script snapshot exceeds the read limit")
	ErrClosed        = errors.New("script root is closed")
	ErrBusy          = errors.New("script read capacity reached")
	ErrUnsupported   = errors.New("atomic file exchange is unavailable on this platform")
	ErrUpdateUnknown = errors.New("file update evidence cannot prove a known outcome")
)

type Entry struct {
	Path       string    `json:"path"`
	Name       string    `json:"name"`
	Kind       string    `json:"kind"`
	Size       int64     `json:"size"`
	ModifiedAt time.Time `json:"modified_at"`
}

type Breadcrumb struct {
	Path string `json:"path"`
	Name string `json:"name"`
}

type Tree struct {
	Path        string       `json:"path"`
	Breadcrumbs []Breadcrumb `json:"breadcrumbs"`
	Version     string       `json:"version"`
	Items       []Entry      `json:"items"`
	Page        int          `json:"page"`
	PageSize    int          `json:"page_size"`
	Total       int          `json:"total"`
}

type Snapshot struct {
	Entry
	Version       string
	Editable      bool
	Data          []byte
	identity      string
	contentSHA256 string
	mode          os.FileMode
}

type Service struct {
	mu               sync.RWMutex
	runtime, scripts *os.Root
	directory        string
	closed           bool
	reads            chan struct{}
	updateMu         sync.Mutex
	updates          map[string]bool
}

// Open pins an existing scripts directory; it does not create or modify it.
func Open(runtimeRoot string) (*Service, error) {
	return OpenDirectory(runtimeRoot, "scripts")
}

// OpenDirectory pins the scripts or log directory without creating it.
func OpenDirectory(runtimeRoot, directory string) (*Service, error) {
	if directory != "scripts" && directory != "log" {
		return nil, ErrInvalid
	}
	runtime, err := os.OpenRoot(runtimeRoot)
	if err != nil {
		return nil, err
	}
	before, err := runtime.Lstat(directory)
	if err != nil || !before.IsDir() || before.Mode()&os.ModeSymlink != 0 {
		runtime.Close()
		return nil, errors.Join(ErrUnsafe, err)
	}
	scripts, err := runtime.OpenRoot(directory)
	if err != nil {
		runtime.Close()
		return nil, err
	}
	s := &Service{runtime: runtime, scripts: scripts, directory: directory, reads: make(chan struct{}, MaxReads), updates: make(map[string]bool)}
	actual, err := scripts.Stat(".")
	if err != nil || !os.SameFile(before, actual) {
		s.Close()
		return nil, errors.Join(ErrStale, err)
	}
	if err := s.anchor(); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func (s *Service) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	return errors.Join(s.scripts.Close(), s.runtime.Close())
}

func (s *Service) begin(ctx context.Context) (func(), error) {
	s.mu.RLock()
	if s.closed {
		s.mu.RUnlock()
		return nil, ErrClosed
	}
	if err := ctx.Err(); err != nil {
		s.mu.RUnlock()
		return nil, err
	}
	select {
	case s.reads <- struct{}{}:
		return func() { <-s.reads; s.mu.RUnlock() }, nil
	default:
		s.mu.RUnlock()
		return nil, ErrBusy
	}
}

func validPath(value string, root bool) bool {
	if value == "" {
		return root
	}
	if len(value) > 1000 || !utf8.ValidString(value) || path.IsAbs(value) || path.Clean(value) != value || strings.ContainsAny(value, ":\\<>\"|?*") {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return false
		}
	}
	for _, part := range strings.Split(value, "/") {
		if reservedPathPart(part) {
			return false
		}
		if part == "." || part == ".." || strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
			return false
		}
		base := strings.ToUpper(strings.SplitN(part, ".", 2)[0])
		if base == "CON" || base == "PRN" || base == "AUX" || base == "NUL" || base == "CONIN$" || base == "CONOUT$" || len(base) == 4 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) && base[3] >= '1' && base[3] <= '9' {
			return false
		}
	}
	return true
}

// ValidPath reports whether name is a supported path relative to the scripts root.
func ValidPath(name string) bool { return validPath(name, false) }

func reservedPathPart(part string) bool {
	name := strings.ToLower(part)
	return name == strings.ToLower(updateDirectory) || strings.HasPrefix(name, ".fls-repo-") || strings.HasPrefix(name, ".online-install-")
}

func validVersion(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, r := range value {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

func (s *Service) anchor() error {
	current, err := s.runtime.Lstat(s.directory)
	if err != nil {
		return errors.Join(ErrStale, err)
	}
	actual, err := s.scripts.Stat(".")
	if err != nil || !current.IsDir() || current.Mode()&os.ModeSymlink != 0 || !os.SameFile(current, actual) {
		return errors.Join(ErrStale, err)
	}
	return nil
}

type identity struct {
	name string
	info os.FileInfo
}

func (s *Service) inspect(name string, directory bool) ([]identity, error) {
	if err := s.anchor(); err != nil {
		return nil, err
	}
	names := []string{"."}
	if name != "" {
		parts := strings.Split(name, "/")
		for i := range parts {
			names = append(names, strings.Join(parts[:i+1], "/"))
		}
	}
	result := make([]identity, 0, len(names))
	for i, item := range names {
		info, err := s.scripts.Lstat(item)
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 || (i < len(names)-1 || directory) && !info.IsDir() || i == len(names)-1 && !directory && !info.Mode().IsRegular() {
			return nil, ErrUnsafe
		}
		result = append(result, identity{item, info})
	}
	return result, nil
}

func sameMetadata(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Mode() == b.Mode() && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

func (s *Service) verify(before []identity) error {
	if err := s.anchor(); err != nil {
		return err
	}
	for i, item := range before {
		current, err := s.scripts.Lstat(item.name)
		if err != nil || current.Mode()&os.ModeSymlink != 0 || !os.SameFile(item.info, current) || i == len(before)-1 && !sameMetadata(item.info, current) {
			return errors.Join(ErrStale, err)
		}
	}
	return nil
}

func (s *Service) open(name string, directory bool) (*os.File, []identity, error) {
	before, err := s.inspect(name, directory)
	if err != nil {
		return nil, nil, err
	}
	if name == "" {
		name = "."
	}
	file, err := openRead(s.scripts, name)
	if err != nil {
		return nil, nil, err
	}
	actual, err := file.Stat()
	if err == nil && !directory {
		err = singleLink(file, actual)
	}
	if err != nil || !sameMetadata(before[len(before)-1].info, actual) {
		file.Close()
		return nil, nil, errors.Join(ErrStale, err)
	}
	return file, before, nil
}

func entry(name string, info os.FileInfo) Entry {
	kind := "other"
	switch {
	case info.Mode()&os.ModeSymlink != 0:
		kind = "symlink"
	case info.IsDir():
		kind = "directory"
	case info.Mode().IsRegular():
		kind = "file"
	}
	return Entry{Path: name, Name: path.Base(name), Kind: kind, Size: info.Size(), ModifiedAt: info.ModTime().UTC()}
}

func digest(value any) (string, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return "", errors.Join(ErrUnsafe, err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

type boundedContent struct{ bytes.Buffer }

func (buffer *boundedContent) Write(data []byte) (int, error) {
	if buffer.Len()+len(data) > MaxContent {
		return 0, ErrStale
	}
	return buffer.Buffer.Write(data)
}

func (r contextReader) Read(buffer []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(buffer)
}

func (s *Service) Read(ctx context.Context, name, expectedVersion string) (Snapshot, error) {
	return s.inspectFile(ctx, name, expectedVersion, MaxContent)
}

// Inspect hashes large files without collecting their contents in memory.
func (s *Service) Inspect(ctx context.Context, name, expectedVersion string) (Snapshot, error) {
	return s.inspectFile(ctx, name, expectedVersion, MaxSnapshot)
}

func (s *Service) inspectFile(ctx context.Context, name, expectedVersion string, maximum int64) (Snapshot, error) {
	if !validPath(name, false) || expectedVersion != "" && !validVersion(expectedVersion) {
		return Snapshot{}, ErrInvalid
	}
	end, err := s.begin(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	defer end()
	return s.readInto(ctx, name, expectedVersion, maximum, nil)
}

func (s *Service) readInto(ctx context.Context, name, expectedVersion string, maximum int64, output io.Writer) (Snapshot, error) {
	result, _, err := s.readFile(ctx, name, expectedVersion, maximum, output)
	return result, err
}

func (s *Service) readFile(ctx context.Context, name, expectedVersion string, maximum int64, output io.Writer) (Snapshot, []identity, error) {
	file, before, err := s.open(name, false)
	if err != nil {
		return Snapshot{}, nil, err
	}
	defer file.Close()
	info := before[len(before)-1].info
	result, err := readHandle(ctx, file, info, name, maximum, output)
	if err != nil {
		return Snapshot{}, nil, err
	}
	if err := s.verify(before); err != nil {
		return Snapshot{}, nil, err
	}
	if expectedVersion != "" && result.Version != expectedVersion {
		return Snapshot{}, nil, ErrStale
	}
	if err := ctx.Err(); err != nil {
		return Snapshot{}, nil, err
	}
	return result, before, nil
}

func readHandle(ctx context.Context, file *os.File, info os.FileInfo, name string, maximum int64, output io.Writer) (Snapshot, error) {
	if info.Size() > maximum {
		return Snapshot{}, ErrTooLarge
	}
	hash := sha256.New()
	writers := []io.Writer{hash}
	var contents boundedContent
	if info.Size() <= MaxContent {
		writers = append(writers, &contents)
	}
	if output != nil {
		writers = append(writers, output)
	}
	n, err := io.Copy(io.MultiWriter(writers...), io.LimitReader(contextReader{ctx, file}, maximum+1))
	if err != nil {
		return Snapshot{}, err
	}
	if n > maximum {
		return Snapshot{}, ErrTooLarge
	}
	actual, err := file.Stat()
	if err != nil || n != info.Size() || !sameMetadata(info, actual) {
		return Snapshot{}, errors.Join(ErrStale, err)
	}
	if err := singleLink(file, actual); err != nil {
		return Snapshot{}, err
	}
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}
	item := entry(name, actual)
	version, err := digest(struct {
		Entry  Entry
		Mode   os.FileMode
		SHA256 string
	}{item, actual.Mode(), hex.EncodeToString(hash.Sum(nil))})
	if err != nil {
		return Snapshot{}, err
	}
	key, err := fileIdentity(file, actual)
	if err != nil {
		return Snapshot{}, err
	}
	data := contents.Bytes()
	editable := n <= MaxContent && utf8.Valid(data) && !bytes.ContainsFunc(data, func(r rune) bool {
		return unicode.IsControl(r) && r != '\t' && r != '\r' && r != '\n'
	})
	return Snapshot{Entry: item, Version: version, Editable: editable, Data: data, identity: key, contentSHA256: hex.EncodeToString(hash.Sum(nil)), mode: actual.Mode()}, nil
}

func (s *Service) List(ctx context.Context, name, query string, page, pageSize int) (Tree, error) {
	if !validPath(name, true) || len(query) > 200 || !utf8.ValidString(query) || strings.ContainsFunc(query, unicode.IsControl) || page < 1 || page > 1000000 || pageSize < 1 || pageSize > 100 {
		return Tree{}, ErrInvalid
	}
	end, err := s.begin(ctx)
	if err != nil {
		return Tree{}, err
	}
	defer end()
	file, before, err := s.open(name, true)
	if err != nil {
		return Tree{}, err
	}
	defer file.Close()
	children, err := file.ReadDir(MaxEntries + 2)
	if err != nil && !errors.Is(err, io.EOF) {
		return Tree{}, err
	}
	if len(children) > MaxEntries+1 {
		return Tree{}, ErrTooLarge
	}
	visible := children[:0]
	for _, child := range children {
		if !reservedPathPart(child.Name()) {
			visible = append(visible, child)
		}
	}
	children = visible
	if len(children) > MaxEntries {
		return Tree{}, ErrTooLarge
	}
	type versionedEntry struct {
		Entry
		Mode os.FileMode
	}
	all := make([]versionedEntry, 0, len(children))
	identities := make([]identity, 0, len(children))
	for _, child := range children {
		if err := ctx.Err(); err != nil {
			return Tree{}, err
		}
		childPath := path.Join(name, child.Name())
		if !validPath(childPath, false) {
			return Tree{}, ErrUnsafe
		}
		info, err := s.scripts.Lstat(childPath)
		if err != nil {
			return Tree{}, errors.Join(ErrStale, err)
		}
		all = append(all, versionedEntry{entry(childPath, info), info.Mode()})
		identities = append(identities, identity{childPath, info})
	}
	for _, item := range identities {
		current, err := s.scripts.Lstat(item.name)
		if err != nil || !sameMetadata(item.info, current) {
			return Tree{}, errors.Join(ErrStale, err)
		}
	}
	if err := s.verify(before); err != nil {
		return Tree{}, err
	}
	sort.Slice(all, func(i, j int) bool {
		if (all[i].Kind == "directory") != (all[j].Kind == "directory") {
			return all[i].Kind == "directory"
		}
		return all[i].Name < all[j].Name
	})
	items := make([]Entry, 0)
	for _, item := range all {
		if strings.Contains(strings.ToLower(item.Name), strings.ToLower(query)) {
			items = append(items, item.Entry)
		}
	}
	total := len(items)
	start := min((page-1)*pageSize, total)
	items = items[start:min(start+pageSize, total)]
	breadcrumbs := []Breadcrumb{{Path: "", Name: "scripts"}}
	if name != "" {
		parts := strings.Split(name, "/")
		for i, part := range parts {
			breadcrumbs = append(breadcrumbs, Breadcrumb{Path: strings.Join(parts[:i+1], "/"), Name: part})
		}
	}
	version, err := digest(all)
	if err != nil {
		return Tree{}, err
	}
	if err := ctx.Err(); err != nil {
		return Tree{}, err
	}
	return Tree{Path: name, Breadcrumbs: breadcrumbs, Version: version, Items: items, Page: page, PageSize: pageSize, Total: total}, nil
}
