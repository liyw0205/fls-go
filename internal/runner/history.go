package runner

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"unicode/utf8"
)

type Query struct {
	Text         string
	TaskID       string
	Status       string
	Source       string
	SlotReleased *bool
}

type Page struct {
	Items    []Run `json:"items"`
	Page     int   `json:"page"`
	PageSize int   `json:"page_size"`
	Total    int   `json:"total"`
}

func historyFilter(principal string, query Query) (string, []any, error) {
	if !validResource(principal) || !utf8.ValidString(query.Text) || len(query.Text) > 200 || strings.ContainsRune(query.Text, 0) || query.TaskID != "" && !validResource(query.TaskID) {
		return "", nil, ErrInvalid
	}
	switch query.Status {
	case "", "queued", "retry_wait", "delaying", "starting", "running", "success", "failed", "timeout", "stopped", "start_failed", "unknown":
	default:
		return "", nil, ErrInvalid
	}
	switch query.Source {
	case "", "manual", "cron", "retry", "debug":
	default:
		return "", nil, ErrInvalid
	}
	where := "s.principal=? AND (instr(lower(r.task_name),lower(?))>0 OR instr(lower(r.command),lower(?))>0)"
	args := []any{principal, query.Text, query.Text}
	for _, filter := range []struct{ column, value string }{{"r.task_id", query.TaskID}, {"r.status", query.Status}, {"r.source", query.Source}} {
		if filter.value != "" {
			where += " AND " + filter.column + "=?"
			args = append(args, filter.value)
		}
	}
	if query.SlotReleased != nil {
		where += " AND r.slot_released=?"
		args = append(args, *query.SlotReleased)
	}
	return where, args, nil
}

const historyFrom = ` FROM runs r JOIN (
    SELECT run_id,principal,NULL AS legacy_source_id,NULL AS legacy_log_id FROM run_submissions
    UNION ALL
    SELECT o.run_id,o.principal,o.source_id AS legacy_source_id,l.log_id AS legacy_log_id
    FROM legacy_run_owners o LEFT JOIN legacy_run_logs l ON l.run_id=o.run_id
) s ON s.run_id=r.id WHERE `

// RFC3339Nano has variable fractional width; text order reverses .1Z/.11Z.
// Compare whole seconds with timezone, then the exact stored fraction and ID.
const historyOrder = ` ORDER BY CAST(strftime('%s',substr(r.created_at,1,19)||CASE WHEN substr(r.created_at,-1)='Z' THEN 'Z' ELSE substr(r.created_at,-6) END) AS INTEGER) DESC,
CASE WHEN substr(r.created_at,20,1)='.' THEN CAST(substr(r.created_at,20) AS REAL) ELSE 0 END DESC,r.id DESC`

func (s *Service) List(ctx context.Context, principal string, query Query, page, size int) (Page, error) {
	if page < 1 || page > 1000000 || size < 1 || size > 100 {
		return Page{}, ErrInvalid
	}
	where, args, err := historyFilter(principal, query)
	if err != nil {
		return Page{}, err
	}
	tx, err := s.database.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Page{}, err
	}
	defer tx.Rollback()
	result := Page{Items: []Run{}, Page: page, PageSize: size}
	if err := tx.QueryRowContext(ctx, "SELECT count(*)"+historyFrom+where, args...).Scan(&result.Total); err != nil {
		return Page{}, err
	}
	rows, err := tx.QueryContext(ctx, "SELECT "+runColumns+historyFrom+where+historyOrder+" LIMIT ? OFFSET ?", append(args, size, (page-1)*size)...)
	if err != nil {
		return Page{}, err
	}
	defer rows.Close()
	for rows.Next() {
		run, err := scanRun(rows)
		if err != nil {
			return Page{}, err
		}
		result.Items = append(result.Items, run)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return Page{}, err
	}
	return result, tx.Commit()
}
