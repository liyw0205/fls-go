package files

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	"fls-go/internal/runtimecap"
	"fls-go/internal/store"
)

const (
	ImportKind          = "scripts.import"
	MaxImportBytes      = 64 << 20
	MaxImportEntries    = 10000
	MaxImportExpanded   = 256 << 20
	maxImportFilename   = 255
	importUploadDirName = ".script-import"
)

var ErrImportInvalid = errors.New("invalid script import")

type importInput struct {
	Token    string `json:"token"`
	Path     string `json:"path"`
	Filename string `json:"filename"`
	Size     int64  `json:"size"`
	SHA256   string `json:"sha256"`
}

type ImportInput = importInput

type importEntry struct {
	Path   string
	Source string
	Size   int64
	Mode   uint32
	Open   func() (io.ReadCloser, error)
}

type ImportItemResult struct {
	Path    string `json:"path"`
	Source  string `json:"source"`
	Size    int64  `json:"size"`
	Outcome string `json:"outcome"`
	Code    string `json:"code,omitempty"`
}

type ImportResult struct {
	Items   []ImportItemResult `json:"items"`
	Applied int                `json:"applied"`
	Skipped int                `json:"skipped"`
	Failed  int                `json:"failed"`
}

type importItemRow struct {
	OperationID, Principal string
	Index                  int
	Path, Source           string
	Hash                   string
	Size                   int64
	Mode                   uint32
	Phase, Outcome, Code   string
	Record                 ImportRecord
}

type ImportService struct {
	db      *store.Store
	ops     *operations.Service
	files   *Service
	dataDir string
}

func NewImportService(database *store.Store, receipts *operations.Service, fileService *Service, dataDir string) (*ImportService, error) {
	if database == nil || receipts == nil || fileService == nil || dataDir == "" {
		return nil, operations.ErrInvalid
	}
	dir := filepath.Join(dataDir, importUploadDirName)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0700); err != nil {
		return nil, err
	}
	return &ImportService{db: database, ops: receipts, files: fileService, dataDir: dataDir}, nil
}

func (s *ImportService) Submit(ctx context.Context, queue *jobs.Service, request operations.Request, input ImportInput) (jobs.Submission, error) {
	if queue == nil || !validImportInput(input) {
		return jobs.Submission{}, ErrImportInvalid
	}
	options, _ := json.Marshal(struct {
		Path     string `json:"path"`
		Filename string `json:"filename"`
		Size     int64  `json:"size"`
		SHA256   string `json:"sha256"`
	}{input.Path, input.Filename, input.Size, input.SHA256})
	request.Intent = operations.Intent{Kind: ImportKind, ResourceType: "script_tree", Options: options}
	return queue.SubmitWithAdmission(ctx, request, func(_ context.Context, _ *sql.Tx, _ string) (json.RawMessage, *string, error) {
		encoded, err := json.Marshal(input)
		return encoded, nil, err
	})
}

func (s *ImportService) SaveUpload(ctx context.Context, filename string, reader io.Reader) (ImportInput, error) {
	if reader == nil || !validImportFilename(filename) {
		return importInput{}, ErrImportInvalid
	}
	var tokenBytes [16]byte
	if _, err := rand.Read(tokenBytes[:]); err != nil {
		return importInput{}, err
	}
	token := hex.EncodeToString(tokenBytes[:])
	dir := s.tokenDir(token)
	if err := os.Mkdir(dir, 0700); err != nil {
		return importInput{}, err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.RemoveAll(dir)
		}
	}()
	file, err := os.OpenFile(filepath.Join(dir, "upload"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return importInput{}, err
	}
	hash := sha256.New()
	count, copyErr := io.Copy(io.MultiWriter(file, hash), io.LimitReader(contextReader{ctx, reader}, MaxImportBytes+1))
	closeErr := file.Close()
	if copyErr != nil || closeErr != nil {
		return importInput{}, errors.Join(copyErr, closeErr)
	}
	if count > MaxImportBytes {
		return importInput{}, ErrTooLarge
	}
	cleanup = false
	return importInput{Token: token, Filename: filename, Size: count, SHA256: hex.EncodeToString(hash.Sum(nil))}, nil
}

func validImportInput(input importInput) bool {
	if len(input.Token) != 32 || !validImportFilename(input.Filename) || input.Path != "" && !ValidPath(input.Path) || input.Size < 0 || input.Size > MaxImportBytes || !validVersion(input.SHA256) {
		return false
	}
	for _, c := range input.Token {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func validImportFilename(name string) bool {
	if name == "" || len(name) > maxImportFilename {
		return false
	}
	if strings.ContainsAny(name, "/\\\x00") || name == "." || name == ".." || strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
		return false
	}
	return ValidPath(name)
}

func (s *ImportService) tokenDir(token string) string {
	return filepath.Join(s.dataDir, importUploadDirName, token)
}

func (s *ImportService) uploadPath(input importInput) string {
	return filepath.Join(s.tokenDir(input.Token), "upload")
}

func (s *ImportService) verifyUpload(input importInput) error {
	file, err := os.Open(s.uploadPath(input))
	if err != nil {
		return err
	}
	defer file.Close()
	hash := sha256.New()
	size, err := io.Copy(hash, io.LimitReader(file, MaxImportBytes+1))
	if err != nil {
		return err
	}
	if size != input.Size || size > MaxImportBytes || hex.EncodeToString(hash.Sum(nil)) != input.SHA256 {
		return ErrStale
	}
	return nil
}

func (s *ImportService) Handler(ctx context.Context, job jobs.Job, progress jobs.Progress) (operations.Change, error) {
	var input importInput
	decoder := json.NewDecoder(strings.NewReader(string(job.Input)))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF || !validImportInput(input) {
		return operations.Change{State: "failed", Code: "invalid_input", Message: "Import input is invalid"}, nil
	}
	cleanupUpload := false
	defer func() {
		// Unknown results retain the private upload as evidence. Terminal paths
		// opt in to cleanup only after their durable ledger work is complete.
		if cleanupUpload {
			_ = os.RemoveAll(s.tokenDir(input.Token))
		}
	}()
	if err := s.verifyUpload(input); err != nil {
		cleanupUpload = true
		return operations.Change{State: "failed", Code: importErrorCode(err), Message: "Uploaded content changed"}, nil
	}
	entries, _, err := s.entries(input)
	if err != nil {
		cleanupUpload = true
		return operations.Change{State: "failed", Code: importErrorCode(err), Message: "Import archive is invalid"}, nil
	}
	if err := s.reserveItems(ctx, job, entries); err != nil {
		cleanupUpload = true
		return operations.Change{State: "failed", Code: importErrorCode(err), Message: "Import targets cannot be reserved"}, nil
	}
	result := ImportResult{Items: make([]ImportItemResult, 0, len(entries))}
	for index, entry := range entries {
		if err := ctx.Err(); err != nil {
			if errors.Is(err, context.Canceled) {
				// No item is in flight at this boundary. The remaining reserved
				// rows cannot have touched the scripts tree, so finish them as
				// not-applied before returning a terminal cancellation.
				durable, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				cancelErr := s.cancelRemaining(durable, job)
				cancel()
				if cancelErr != nil {
					return operations.Change{State: "unknown", Code: "import_unknown", Message: "Import cancellation evidence is unavailable"}, nil
				}
				cleanupUpload = true
				encoded, encodeErr := json.Marshal(result)
				if encodeErr != nil || operations.ValidateObject(encoded) != nil {
					return operations.Change{State: "unknown", Code: "import_unknown", Message: "Import cancellation result is unavailable"}, nil
				}
				return operations.Change{State: "cancelled", Code: "cancelled", Message: "Import cancelled", Result: encoded}, nil
			}
			return operations.Change{State: "unknown", Code: "import_unknown", Message: "Import completion evidence is unavailable"}, nil
		}
		if progress != nil {
			value, _ := json.Marshal(map[string]any{"phase": "publishing", "completed": index, "total": len(entries), "path": entry.Path})
			if err := progress(value); err != nil && !errors.Is(err, context.Canceled) {
				return operations.Change{State: "unknown", Code: "import_unknown", Message: "Import progress evidence is unavailable"}, nil
			}
		}
		item, err := s.processItem(ctx, job, index, entry)
		if err != nil {
			return operations.Change{State: "unknown", Code: "import_unknown", Message: "Import requires original evidence reconciliation"}, nil
		}
		result.Items = append(result.Items, item)
		switch item.Outcome {
		case UpdateApplied:
			result.Applied++
		case UpdateNotApplied:
			if item.Code == "identical" || item.Code == "target_exists" || item.Code == "unsafe_path" {
				result.Skipped++
			} else {
				result.Failed++
			}
		default:
			result.Failed++
		}
	}
	encoded, err := json.Marshal(result)
	if err != nil || operations.ValidateObject(encoded) != nil {
		durable, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		deleteErr := s.deleteItems(durable, job)
		cancel()
		if deleteErr != nil {
			return operations.Change{State: "unknown", Code: "import_unknown", Message: "Import result is too large to persist"}, nil
		}
		cleanupUpload = true
		return operations.Change{State: "failed", Code: "import_result_too_large", Message: "Import result exceeds the response limit"}, nil
	}
	if err := s.deleteItems(ctx, job); err != nil {
		return operations.Change{State: "unknown", Code: "import_cleanup_pending", Message: "Import cleanup requires explicit reconciliation"}, nil
	}
	cleanupUpload = true
	return operations.Change{State: "succeeded", Result: encoded}, nil
}

func (s *ImportService) cancelRemaining(ctx context.Context, job jobs.Job) error {
	_, err := s.db.DB.ExecContext(ctx, `UPDATE script_import_items SET phase='terminal',outcome='not_applied',code='cancelled'
WHERE operation_id=? AND principal=? AND phase='reserved'`, job.OperationID, job.Principal)
	if err != nil {
		return err
	}
	_, err = s.db.DB.ExecContext(ctx, `DELETE FROM script_import_items WHERE operation_id=? AND principal=?`, job.OperationID, job.Principal)
	return err
}

func importErrorCode(err error) string {
	switch {
	case errors.Is(err, ErrImportInvalid), errors.Is(err, ErrInvalid):
		return "invalid_import"
	case errors.Is(err, ErrTooLarge):
		return "too_large"
	case errors.Is(err, ErrTargetExists):
		return "target_exists"
	case errors.Is(err, ErrUnsafe):
		return "unsafe_path"
	default:
		return "import_failed"
	}
}

func (s *ImportService) entries(input importInput) ([]importEntry, bool, error) {
	if input.Size < 0 {
		return nil, false, ErrImportInvalid
	}
	kind := strings.ToLower(input.Filename)
	if !strings.HasSuffix(kind, ".zip") && !strings.HasSuffix(kind, ".tar") && !strings.HasSuffix(kind, ".tar.gz") && !strings.HasSuffix(kind, ".tgz") {
		return []importEntry{{Path: input.Path, Source: input.Filename, Size: input.Size, Mode: 0600, Open: func() (io.ReadCloser, error) { return os.Open(s.uploadPath(input)) }}}, true, nil
	}
	file, err := os.Open(s.uploadPath(input))
	if err != nil {
		return nil, false, err
	}
	defer file.Close()
	if strings.HasSuffix(kind, ".zip") {
		stat, err := file.Stat()
		if err != nil {
			return nil, false, err
		}
		reader, err := zip.NewReader(file, stat.Size())
		if err != nil {
			return nil, false, err
		}
		return s.extractZip(input, reader)
	}
	var stream io.Reader = file
	if strings.HasSuffix(kind, ".gz") || strings.HasSuffix(kind, ".tgz") {
		gzipReader, err := gzip.NewReader(file)
		if err != nil {
			return nil, false, err
		}
		defer gzipReader.Close()
		stream = gzipReader
	}
	return s.extractTar(input, tar.NewReader(stream))
}

func importArchivePath(base, name string) (string, error) {
	if name == "" || strings.ContainsRune(name, '\x00') || strings.Contains(name, "\\") || path.IsAbs(name) {
		return "", ErrImportInvalid
	}
	clean := path.Clean(name)
	if clean != name || clean == "." || strings.HasPrefix(clean, "../") || clean == ".." || !ValidPath(clean) {
		return "", ErrImportInvalid
	}
	if base == "" {
		return clean, nil
	}
	if !ValidPath(base) {
		return "", ErrInvalid
	}
	result := path.Join(base, clean)
	if !ValidPath(result) || !strings.HasPrefix(result, base+"/") {
		return "", ErrImportInvalid
	}
	return result, nil
}

func archiveMode(mode os.FileMode) uint32 {
	if mode&0111 != 0 {
		return 0700
	}
	return 0600
}

func (s *ImportService) extractZip(input importInput, reader *zip.Reader) ([]importEntry, bool, error) {
	if len(reader.File) > MaxImportEntries {
		return nil, false, ErrTooLarge
	}
	entries := make([]importEntry, 0, len(reader.File))
	seen := make(map[string]bool)
	dir := filepath.Join(s.tokenDir(input.Token), "extract")
	if err := os.Mkdir(dir, 0700); err != nil {
		return nil, false, err
	}
	var expanded int64
	for index, item := range reader.File {
		if item.FileInfo().IsDir() {
			continue
		}
		if item.Mode()&os.ModeSymlink != 0 || !item.Mode().IsRegular() {
			return nil, false, ErrImportInvalid
		}
		target, err := importArchivePath(input.Path, item.Name)
		if err != nil || seen[strings.ToLower(target)] {
			return nil, false, ErrImportInvalid
		}
		seen[strings.ToLower(target)] = true
		if item.UncompressedSize64 > uint64(MaxImportExpanded-expanded) {
			return nil, false, ErrTooLarge
		}
		expanded += int64(item.UncompressedSize64)
		name := filepath.Join(dir, fmt.Sprintf("%08d", index))
		content, err := item.Open()
		if err != nil {
			return nil, false, err
		}
		err = extractReaderToFile(name, item.UncompressedSize64, content)
		content.Close()
		if err != nil {
			return nil, false, err
		}
		entry := importEntry{Path: target, Source: item.Name, Size: int64(item.UncompressedSize64), Mode: archiveMode(item.Mode())}
		entry.Open = func() (io.ReadCloser, error) { return os.Open(name) }
		entries = append(entries, entry)
	}
	if len(entries) == 0 {
		return nil, false, ErrImportInvalid
	}
	return entries, true, nil
}

func (s *ImportService) extractTar(input importInput, reader *tar.Reader) ([]importEntry, bool, error) {
	entries := make([]importEntry, 0)
	seen := make(map[string]bool)
	dir := filepath.Join(s.tokenDir(input.Token), "extract")
	if err := os.Mkdir(dir, 0700); err != nil {
		return nil, false, err
	}
	var expanded int64
	for index := 0; ; index++ {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, false, err
		}
		if index >= MaxImportEntries {
			return nil, false, ErrTooLarge
		}
		if header.Typeflag == tar.TypeDir {
			continue
		}
		if header.Typeflag != tar.TypeReg && header.Typeflag != tar.TypeRegA || header.Size < 0 {
			return nil, false, ErrImportInvalid
		}
		target, err := importArchivePath(input.Path, header.Name)
		if err != nil || seen[strings.ToLower(target)] {
			return nil, false, ErrImportInvalid
		}
		seen[strings.ToLower(target)] = true
		if header.Size > MaxImportExpanded-expanded {
			return nil, false, ErrTooLarge
		}
		expanded += header.Size
		name := filepath.Join(dir, fmt.Sprintf("%08d", index))
		if err := extractReaderToFile(name, uint64(header.Size), reader); err != nil {
			return nil, false, err
		}
		entry := importEntry{Path: target, Source: header.Name, Size: header.Size, Mode: archiveMode(header.FileInfo().Mode())}
		entry.Open = func() (io.ReadCloser, error) { return os.Open(name) }
		entries = append(entries, entry)
	}
	if len(entries) == 0 || len(entries) > MaxImportEntries {
		return nil, false, ErrImportInvalid
	}
	return entries, true, nil
}

func extractReaderToFile(name string, size uint64, reader io.Reader) error {
	if reader == nil {
		return ErrImportInvalid
	}
	file, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	count, copyErr := io.Copy(file, io.LimitReader(reader, int64(size)+1))
	closeErr := file.Close()
	if copyErr != nil || closeErr != nil {
		return errors.Join(copyErr, closeErr)
	}
	if count != int64(size) {
		return ErrImportInvalid
	}
	return nil
}

func (s *ImportService) reserveItems(ctx context.Context, job jobs.Job, entries []importEntry) error {
	tx, err := s.db.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	names := make([]string, 0, len(entries))
	hashes := make([]string, len(entries))
	for index, entry := range entries {
		if !ValidPath(entry.Path) || entry.Size < 0 || entry.Size > MaxImportExpanded || entry.Mode != 0600 && entry.Mode != 0700 {
			return ErrImportInvalid
		}
		names = append(names, entry.Path)
		hashes[index], err = hashEntry(entry)
		if err != nil {
			return err
		}
	}
	if err := pathCapacityImportTx(ctx, tx, names); err != nil {
		return err
	}
	for index, entry := range entries {
		_, err = tx.ExecContext(ctx, `INSERT INTO script_import_items(operation_id,principal,item_index,path,source_name,content_sha256,size,mode,phase)
VALUES(?,?,?,?,?,?,?,?,'reserved')`, job.OperationID, job.Principal, index, entry.Path, entry.Source, hashes[index], entry.Size, entry.Mode)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func pathCapacityImportTx(ctx context.Context, tx *sql.Tx, names []string) error {
	if len(names) == 0 || len(names) > MaxImportEntries {
		return ErrImportInvalid
	}
	for i := 0; i < len(names); i++ {
		for j := 0; j < i; j++ {
			if PathsOverlap(names[i], names[j]) {
				return ErrImportInvalid
			}
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT path FROM file_updates UNION ALL SELECT path FROM script_creates UNION ALL SELECT path FROM script_directories
UNION ALL SELECT source_path FROM script_changes UNION ALL SELECT destination_path FROM script_changes WHERE destination_path<>''
UNION ALL SELECT path FROM script_import_items UNION ALL SELECT path FROM script_repo_pulls WHERE phase<>'terminal' LIMIT ?`, MaxImportEntries+MaxUpdates+1)
	if err != nil {
		return err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var existing string
		if err := rows.Scan(&existing); err != nil {
			return err
		}
		if !ValidPath(existing) {
			return operations.ErrCorrupt
		}
		count++
		for _, name := range names {
			if PathsOverlap(existing, name) {
				return ErrBusy
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if count+len(names) > MaxImportEntries {
		return ErrBusy
	}
	return nil
}

func hashEntry(entry importEntry) (string, error) {
	reader, err := entry.Open()
	if err != nil {
		return "", err
	}
	defer reader.Close()
	hash := sha256.New()
	size, err := io.Copy(hash, io.LimitReader(reader, entry.Size+1))
	if err != nil || size != entry.Size {
		return "", errors.Join(err, ErrStale)
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func (s *ImportService) processItem(ctx context.Context, job jobs.Job, index int, entry importEntry) (ImportItemResult, error) {
	hash, err := hashEntry(entry)
	if err != nil {
		return ImportItemResult{}, err
	}
	var row importItemRow
	if err := s.loadItem(ctx, job, index, &row); err != nil {
		return ImportItemResult{}, err
	}
	if row.Hash != hash || row.Size != entry.Size {
		return ImportItemResult{}, ErrUpdateUnknown
	}
	item := ImportItemResult{Path: entry.Path, Source: entry.Source, Size: entry.Size}
	disposition, err := s.files.ImportDisposition(ctx, ImportFile{Path: entry.Path, Version: hash, ContentSHA256: hash, Size: entry.Size, Mode: entry.Mode})
	if err != nil {
		return ImportItemResult{}, err
	}
	if disposition == "identical" {
		item.Outcome, item.Code = UpdateNotApplied, "identical"
		return item, s.finishItem(ctx, job, index, item, ImportRecord{})
	}
	if disposition != "new" {
		item.Outcome, item.Code = UpdateNotApplied, dispositionCode(disposition)
		return item, s.finishItem(ctx, job, index, item, ImportRecord{})
	}
	if err := runtimecap.CheckPath(entry.Path); err != nil {
		item.Outcome, item.Code = UpdateNotApplied, "runtime_unsupported"
		return item, s.finishItem(ctx, job, index, item, ImportRecord{})
	}
	record, err := s.files.ReserveImport(ImportFile{Path: entry.Path, Version: hash, ContentSHA256: hash, Size: entry.Size, Mode: entry.Mode})
	if err != nil {
		return ImportItemResult{}, err
	}
	content, err := entry.Open()
	if err != nil {
		return ImportItemResult{}, err
	}
	record, err = s.files.PrepareImportReader(ctx, record, content, func(record ImportRecord, phase string) error {
		return s.saveRecord(ctx, job, index, record, phase)
	})
	err = errors.Join(err, content.Close())
	if err != nil {
		return ImportItemResult{}, err
	}
	row.Record = record
	outcome, err := s.files.PublishCreate(ctx, record)
	if err != nil {
		return ImportItemResult{}, err
	}
	if outcome == UpdateApplied {
		err = s.files.SyncImport(ctx, record)
		if err != nil {
			return ImportItemResult{}, err
		}
		item.Outcome = UpdateApplied
	} else {
		item.Outcome, item.Code = UpdateNotApplied, "target_exists"
	}
	if err := s.finishItem(ctx, job, index, item, record); err != nil {
		return ImportItemResult{}, err
	}
	if err := s.files.CleanupImport(ctx, record); err != nil {
		return ImportItemResult{}, err
	}
	return item, nil
}

func dispositionCode(value string) string {
	switch value {
	case "unsafe":
		return "unsafe_path"
	case "conflict":
		return "target_exists"
	default:
		return "import_failed"
	}
}

func (s *ImportService) loadItem(ctx context.Context, job jobs.Job, index int, row *importItemRow) error {
	var record string
	if err := s.db.DB.QueryRowContext(ctx, `SELECT operation_id,principal,item_index,path,source_name,content_sha256,size,mode,phase,record_json,outcome,code
FROM script_import_items WHERE operation_id=? AND principal=? AND item_index=?`, job.OperationID, job.Principal, index).Scan(&row.OperationID, &row.Principal, &row.Index, &row.Path, &row.Source, &row.Hash, &row.Size, &row.Mode, &row.Phase, &record, &row.Outcome, &row.Code); err != nil {
		return err
	}
	if record != "" {
		decoder := json.NewDecoder(strings.NewReader(record))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&row.Record) != nil || decoder.Decode(new(any)) != io.EOF {
			return operations.ErrCorrupt
		}
	}
	return nil
}

func (s *ImportService) saveRecord(ctx context.Context, job jobs.Job, index int, record ImportRecord, phase string) error {
	encoded, err := json.Marshal(record)
	if err != nil {
		return err
	}
	_, err = s.db.DB.ExecContext(ctx, `UPDATE script_import_items SET phase=?,record_json=? WHERE operation_id=? AND principal=? AND item_index=? AND phase IN ('reserved','staging')`, phase, string(encoded), job.OperationID, job.Principal, index)
	return err
}

func (s *ImportService) finishItem(ctx context.Context, job jobs.Job, index int, item ImportItemResult, record ImportRecord) error {
	encoded := ""
	if record.Temporary != "" {
		data, err := json.Marshal(record)
		if err != nil {
			return err
		}
		encoded = string(data)
	}
	_, err := s.db.DB.ExecContext(ctx, `UPDATE script_import_items SET phase='terminal',outcome=?,code=?,record_json=? WHERE operation_id=? AND principal=? AND item_index=?`, item.Outcome, item.Code, encoded, job.OperationID, job.Principal, index)
	return err
}

func (s *ImportService) deleteItems(ctx context.Context, job jobs.Job) error {
	_, err := s.db.DB.ExecContext(ctx, "DELETE FROM script_import_items WHERE operation_id=? AND principal=?", job.OperationID, job.Principal)
	return err
}

// Reconcile never publishes staged files. It only accepts evidence that every
// item is already applied or safely absent, then records the terminal result.
func (s *ImportService) Reconcile(ctx context.Context, tx *sql.Tx, job jobs.Job, action string) (operations.Change, error) {
	if action != "verify" && action != "confirm_applied" && action != "confirm_not_applied" {
		return operations.Change{}, operations.ErrInvalid
	}
	rows, err := tx.QueryContext(ctx, `SELECT operation_id,principal,item_index,path,source_name,content_sha256,size,mode,phase,record_json,outcome,code
FROM script_import_items WHERE operation_id=? AND principal=? ORDER BY item_index`, job.OperationID, job.Principal)
	if err != nil {
		return operations.Change{}, err
	}
	defer rows.Close()
	var items []importItemRow
	for rows.Next() {
		var row importItemRow
		var record string
		if err := rows.Scan(&row.OperationID, &row.Principal, &row.Index, &row.Path, &row.Source, &row.Hash, &row.Size, &row.Mode, &row.Phase, &record, &row.Outcome, &row.Code); err != nil {
			return operations.Change{}, err
		}
		if record != "" && json.Unmarshal([]byte(record), &row.Record) != nil {
			return operations.Change{}, operations.ErrCorrupt
		}
		items = append(items, row)
	}
	if err := rows.Err(); err != nil {
		return operations.Change{}, err
	}
	if len(items) == 0 {
		return operations.Change{}, operations.ErrCorrupt
	}
	result := ImportResult{Items: make([]ImportItemResult, 0, len(items))}
	for _, row := range items {
		item := ImportItemResult{Path: row.Path, Source: row.Source, Size: row.Size, Outcome: row.Outcome, Code: row.Code}
		if row.Phase == "terminal" && row.Record.Temporary != "" {
			outcome, verifyErr := s.files.VerifyImport(ctx, row.Record)
			expected := row.Outcome
			if expected == UpdateNotApplied && row.Code == "target_exists" {
				expected = "conflict"
			}
			if verifyErr != nil || outcome != expected {
				return operations.Change{}, errors.Join(operations.ErrTransition, verifyErr)
			}
			if action == "confirm_not_applied" && outcome == UpdateApplied || action == "confirm_applied" && outcome != UpdateApplied {
				return operations.Change{}, operations.ErrTransition
			}
			if err := s.files.CleanupImport(ctx, row.Record); err != nil {
				return operations.Change{}, err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE script_import_items SET record_json='' WHERE operation_id=? AND principal=? AND item_index=?`, job.OperationID, job.Principal, row.Index); err != nil {
				return operations.Change{}, err
			}
		} else if row.Phase != "terminal" {
			if (row.Phase != "staging" && row.Phase != "prepared") || row.Record.Identity == "" {
				return operations.Change{}, operations.ErrTransition
			}
			outcome, verifyErr := s.files.VerifyImport(ctx, row.Record)
			if verifyErr != nil {
				return operations.Change{}, verifyErr
			}
			switch outcome {
			case UpdateApplied:
				item.Outcome, item.Code = UpdateApplied, ""
			case UpdateNotApplied:
				if action == "confirm_applied" {
					return operations.Change{}, operations.ErrTransition
				}
				item.Outcome, item.Code = UpdateNotApplied, "not_applied"
			case "conflict":
				if action == "confirm_applied" {
					return operations.Change{}, operations.ErrTransition
				}
				item.Outcome, item.Code = UpdateNotApplied, "target_exists"
			default:
				return operations.Change{}, operations.ErrTransition
			}
			if action == "confirm_not_applied" && item.Outcome == UpdateApplied {
				return operations.Change{}, operations.ErrTransition
			}
			if err := s.files.CleanupImport(ctx, row.Record); err != nil {
				return operations.Change{}, err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE script_import_items SET phase='terminal',outcome=?,code=?,record_json='' WHERE operation_id=? AND principal=? AND item_index=?`, item.Outcome, item.Code, job.OperationID, job.Principal, row.Index); err != nil {
				return operations.Change{}, err
			}
		}
		result.Items = append(result.Items, item)
		if item.Outcome == UpdateApplied {
			result.Applied++
		} else if item.Code == "identical" || item.Code == "target_exists" || item.Code == "unsafe_path" || item.Code == "not_applied" {
			result.Skipped++
		} else {
			result.Failed++
		}
	}
	if action == "confirm_applied" && result.Skipped != 0 {
		return operations.Change{}, operations.ErrTransition
	}
	encoded, err := json.Marshal(result)
	if err != nil || operations.ValidateObject(encoded) != nil {
		return operations.Change{}, operations.ErrCapacity
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM script_import_items WHERE operation_id=? AND principal=?", job.OperationID, job.Principal); err != nil {
		return operations.Change{}, err
	}
	state := "succeeded"
	if result.Failed != 0 {
		state = "partial"
	}
	return operations.Change{State: state, Result: encoded}, nil
}

func (s *ImportService) CleanupToken(input importInput) error {
	if !validImportInput(input) {
		return ErrImportInvalid
	}
	return os.RemoveAll(s.tokenDir(input.Token))
}
