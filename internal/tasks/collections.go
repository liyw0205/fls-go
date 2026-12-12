package tasks

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"fls-go/internal/operations"
)

type Collection struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Remark    string    `json:"remark"`
	Revision  int64     `json:"revision"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	TaskCount int       `json:"task_count"`
}

type CollectionPage struct {
	Items    []Collection `json:"items"`
	Page     int          `json:"page"`
	PageSize int          `json:"page_size"`
	Total    int          `json:"total"`
}

const collectionColumns = `c.id,c.name,c.remark,c.revision,c.created_at,c.updated_at,(SELECT count(*) FROM tasks t WHERE t.collection_id=c.id)`

func collectionText(value string, max int, empty bool) bool {
	return utf8.ValidString(value) && utf8.RuneCountInString(value) <= max && (empty || value != "") && !strings.ContainsRune(value, 0)
}

func scanCollection(row interface{ Scan(...any) error }) (Collection, error) {
	var result Collection
	var created, updated string
	if err := row.Scan(&result.ID, &result.Name, &result.Remark, &result.Revision, &created, &updated, &result.TaskCount); err != nil {
		return Collection{}, err
	}
	var err error
	result.CreatedAt, err = time.Parse(time.RFC3339Nano, created)
	if err != nil {
		return Collection{}, operations.ErrCorrupt
	}
	result.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated)
	if err != nil || !validID(result.ID) || !collectionText(result.Name, 200, false) || !collectionText(result.Remark, 2000, true) || result.Revision < 1 || result.TaskCount < 0 {
		return Collection{}, operations.ErrCorrupt
	}
	return result, nil
}

func (s *Service) GetCollection(ctx context.Context, id string) (Collection, error) {
	if !validID(id) {
		return Collection{}, ErrInvalid
	}
	tx, err := s.database.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Collection{}, err
	}
	defer tx.Rollback()
	result, err := scanCollection(tx.QueryRowContext(ctx, `SELECT `+collectionColumns+` FROM collections c WHERE c.id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Collection{}, operations.ErrNotFound
	}
	if err != nil {
		return Collection{}, err
	}
	if err := ctx.Err(); err != nil {
		return Collection{}, err
	}
	return result, tx.Commit()
}

func (s *Service) ListCollections(ctx context.Context, page, size int, q string) (CollectionPage, error) {
	if page < 1 || page > 1000000 || size < 1 || size > 100 || !text(q, 200, true) {
		return CollectionPage{}, ErrInvalid
	}
	tx, err := s.database.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return CollectionPage{}, err
	}
	defer tx.Rollback()
	result := CollectionPage{Items: []Collection{}, Page: page, PageSize: size}
	where, args := "", []any{}
	if q != "" {
		where, args = ` WHERE (instr(c.name,?)>0 OR instr(c.remark,?)>0)`, []any{q, q}
	}
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM collections c`+where, args...).Scan(&result.Total); err != nil {
		return CollectionPage{}, err
	}
	// Metadata, pagination total and membership counts share one SQLite snapshot.
	rows, err := tx.QueryContext(ctx, `SELECT `+collectionColumns+` FROM collections c`+where+` ORDER BY c.id LIMIT ? OFFSET ?`, append(args, size, (page-1)*size)...)
	if err != nil {
		return CollectionPage{}, err
	}
	for rows.Next() {
		item, err := scanCollection(rows)
		if err != nil {
			rows.Close()
			return CollectionPage{}, err
		}
		result.Items = append(result.Items, item)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return CollectionPage{}, err
	}
	if err := ctx.Err(); err != nil {
		return CollectionPage{}, err
	}
	return result, tx.Commit()
}
