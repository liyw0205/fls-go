package backupweb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"

	"fls-go/internal/store"
	"fls-go/internal/webdav"
)

func (w *WebDAVService) uploadScheduled(ctx context.Context, input scheduledInput) WebDAVScheduleResult {
	result := WebDAVScheduleResult{Code: "snapshot_failed", Message: "无法生成完整快照，请检查磁盘空间和文件权限。"}
	release, err := w.Acquire()
	if err != nil {
		return WebDAVScheduleResult{Code: "busy", Message: "已有备份或恢复正在执行，请稍后手动补备。"}
	}
	defer release()
	schedule, err := w.GetSchedule(ctx)
	if err != nil {
		return result
	}
	cfg, err := w.load(ctx)
	if err != nil {
		return result
	}
	changed := WebDAVScheduleResult{Code: "changed", Message: "计划或连接已更改，已取消本次自动备份。"}
	if !cfg.Enabled || cfg.Revision != input.Connection || !schedule.Enabled || schedule.Revision != input.Revision {
		return changed
	}
	password, err := w.password(cfg)
	if err != nil {
		return WebDAVScheduleResult{Code: "auth_failed", Message: "无法读取 WebDAV 密码，请重新保存连接。"}
	}
	client, err := w.newClient(ctx, webdav.Config{Endpoint: cfg.Endpoint, Directory: cfg.Directory, Username: cfg.Username, Password: password}, webdavDefaultTimeout)
	if err != nil {
		return WebDAVScheduleResult{Code: "invalid_config", Message: "请检查 WebDAV 地址和目录。"}
	}
	key := sha256.Sum256([]byte(strings.Join([]string{cfg.Endpoint, cfg.Directory, cfg.Username}, "\x00")))
	destination := hex.EncodeToString(key[:])
	err = store.WithOnlineBusinessSnapshot(ctx, w.parent.runtimeRoot, func(item store.BusinessBackupFile, file *os.File) error {
		if item.Size > MaxUploadBytes {
			return webdav.ErrTooLarge
		}
		if _, err := store.PreviewBusinessBackup(ctx, file.Name()); err != nil {
			return err
		}
		digest, err := store.StoredBusinessBackupDigest(ctx, file)
		if err != nil {
			return err
		}
		result.Code, result.Message = "upload_failed", "上传失败，请检查 WebDAV 地址、网络、代理和写入权限。"
		if err := client.EnsureRoot(ctx); err != nil {
			return err
		}
		if err := client.PutNew(ctx, item.Name, io.NewSectionReader(file, 0, item.Size), item.Size); err != nil {
			return err
		}
		result.Code, result.Message = "verification_failed", "上传后回读校验失败，已保留原有远端备份。"
		verified, _, err := checkArchive(ctx, client, item.Name, digest)
		if err != nil {
			return err
		}
		if !verified {
			return store.ErrBusinessBackup
		}
		result.Name = item.Name
		result.Code, result.Message = "rotation_failed", "新备份已核验，旧备份清理未完成，请检查删除权限。"
		if _, err := w.db.DB.ExecContext(ctx, `INSERT INTO webdav_archives(destination,name,sha256) VALUES(?,?,?)`, destination, item.Name, digest); err != nil {
			return err
		}
		return w.rotate(ctx, client, input, destination, schedule.KeepCount)
	})
	if err == nil {
		result.OK, result.Code, result.Message = true, "ok", "上传并核验成功。"
	} else if errors.Is(err, webdav.ErrUnauthorized) {
		result.Code, result.Message = "auth_failed", "请检查 WebDAV 用户名、密码和访问权限。"
	} else if errors.Is(err, webdav.ErrTooLarge) {
		result.Code, result.Message = "too_large", "归档超过 WebDAV 恢复上限 64 MiB，已保留旧备份。"
	}
	return result
}

func checkArchive(ctx context.Context, client *webdav.Client, name, digest string) (bool, http.Header, error) {
	resp, err := client.Download(ctx, name, MaxUploadBytes)
	if err != nil {
		return false, nil, err
	}
	defer resp.Body.Close()
	hash := sha256.New()
	n, err := io.Copy(hash, io.LimitReader(resp.Body, MaxUploadBytes+1))
	if err != nil {
		return false, nil, err
	}
	return n <= MaxUploadBytes && hex.EncodeToString(hash.Sum(nil)) == digest, resp.Header, nil
}

// Only a successful upload for this destination enters the ownership ledger.
// Never infer ownership from a filename, directory listing or modification time.
func (w *WebDAVService) rotate(ctx context.Context, client *webdav.Client, input scheduledInput, destination string, keep int) error {
	rows, err := w.db.DB.QueryContext(ctx, `SELECT name,sha256 FROM webdav_archives WHERE destination=? ORDER BY id DESC LIMIT -1 OFFSET ?`, destination, keep)
	if err != nil {
		return err
	}
	type record struct{ name, digest string }
	var targets []record
	for rows.Next() {
		var item record
		if err := rows.Scan(&item.name, &item.digest); err != nil {
			rows.Close()
			return err
		}
		targets = append(targets, item)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, item := range targets {
		verified, headers, err := checkArchive(ctx, client, item.name, item.digest)
		if err != nil && !errors.Is(err, webdav.ErrNotFound) && !errors.Is(err, webdav.ErrTooLarge) {
			return err
		}
		if verified {
			// An edit during a long upload must not apply the previous retention rule.
			var current bool
			if err := w.db.DB.QueryRowContext(ctx, `SELECT s.enabled AND w.enabled AND s.revision=? AND w.revision=? FROM webdav_schedule s JOIN webdav_backups w ON s.id=w.id WHERE s.id=1`, input.Revision, input.Connection).Scan(&current); err != nil {
				return err
			}
			if !current {
				return nil
			}
			if err := client.DeleteVerified(ctx, item.name, headers); err != nil && !errors.Is(err, webdav.ErrNotFound) {
				return err
			}
		}
		if _, err := w.db.DB.ExecContext(ctx, `DELETE FROM webdav_archives WHERE destination=? AND name=? AND sha256=?`, destination, item.name, item.digest); err != nil {
			return err
		}
	}
	return nil
}
