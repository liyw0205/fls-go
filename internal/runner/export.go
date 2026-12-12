package runner

import (
	"context"
	"database/sql"
	"encoding/csv"
	"errors"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode"
)

type Export struct {
	ctx   context.Context
	tx    *sql.Tx
	rows  *sql.Rows
	first *Run
}

// Prepare before writing HTTP headers so query/first-record faults remain JSON
// errors. The same read transaction owns the cursor for the complete export.
func (s *Service) OpenExport(ctx context.Context, principal string, query Query) (*Export, error) {
	where, args, err := historyFilter(principal, query)
	if err != nil {
		return nil, err
	}
	tx, err := s.database.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, "SELECT "+runColumns+historyFrom+where+historyOrder, args...)
	if err != nil {
		tx.Rollback()
		return nil, err
	}
	export := &Export{ctx: ctx, tx: tx, rows: rows}
	if rows.Next() {
		run, err := scanRun(rows)
		if err != nil {
			export.Close()
			return nil, err
		}
		export.first = &run
	} else if err := rows.Err(); err != nil {
		export.Close()
		return nil, err
	}
	return export, nil
}

func (e *Export) Close() error {
	rowErr, txErr := e.rows.Close(), e.tx.Rollback()
	if errors.Is(txErr, sql.ErrTxDone) {
		txErr = nil
	}
	return errors.Join(rowErr, txErr)
}

func csvText(value string) string {
	first := strings.TrimLeftFunc(value, func(r rune) bool { return unicode.IsSpace(r) || r == '\ufeff' })
	if strings.HasPrefix(value, "\t") || strings.HasPrefix(value, "\r") || strings.HasPrefix(value, "\n") || first != "" && strings.ContainsRune("=+-@", rune(first[0])) {
		return "'" + value
	}
	return value
}

func csvTime(value *time.Time) string {
	if value == nil {
		return ""
	}
	return value.Format(time.RFC3339Nano)
}

func csvString(value *string) string {
	if value == nil {
		return ""
	}
	return csvText(*value)
}

func csvNumber[T int | int64 | float64](value *T) string {
	if value == nil {
		return ""
	}
	switch number := any(*value).(type) {
	case int:
		return strconv.Itoa(number)
	case int64:
		return strconv.FormatInt(number, 10)
	case float64:
		return strconv.FormatFloat(number, 'f', -1, 64)
	}
	return ""
}

var csvColumns = []string{"id", "task_id", "task_name", "command", "source", "status", "retry_attempt", "max_retries", "timeout_seconds", "delay_seconds", "retry_interval_seconds", "retry_of", "retry_run_id", "scheduled_at", "scheduled_virtual_at", "start_at", "end_at", "duration_seconds", "return_code", "log_id", "message", "stop_requested", "stop_reason", "slot_released", "created_at"}

func csvRun(run Run) []string {
	return []string{csvText(run.ID), csvString(run.TaskID), csvText(run.TaskName), csvText(run.Command), csvText(run.Source), csvText(run.Status), strconv.Itoa(run.RetryAttempt), strconv.Itoa(run.MaxRetries), csvNumber(run.TimeoutSeconds), csvNumber(run.DelaySeconds), csvNumber(run.RetryIntervalSeconds), csvString(run.RetryOf), csvString(run.RetryRunID), csvTime(run.ScheduledAt), csvTime(run.ScheduledVirtualAt), csvTime(run.StartedAt), csvTime(run.EndedAt), csvNumber(run.DurationSeconds), csvNumber(run.ReturnCode), csvString(run.LogID), csvText(run.Message), strconv.FormatBool(run.StopRequested), csvText(run.StopReason), strconv.FormatBool(run.SlotReleased), run.CreatedAt.Format(time.RFC3339Nano)}
}

func (e *Export) WriteCSV(w io.Writer) error {
	if err := e.ctx.Err(); err != nil {
		return err
	}
	writer := csv.NewWriter(w)
	if err := writer.Write(csvColumns); err != nil {
		return err
	}
	count := 0
	write := func(run Run) error {
		if err := e.ctx.Err(); err != nil {
			return err
		}
		if err := writer.Write(csvRun(run)); err != nil {
			return err
		}
		count++
		if count%100 == 0 {
			writer.Flush()
		}
		return writer.Error()
	}
	if e.first != nil {
		if err := write(*e.first); err != nil {
			return err
		}
		e.first = nil
	}
	for e.rows.Next() {
		run, err := scanRun(e.rows)
		if err != nil {
			return err
		}
		if err := write(run); err != nil {
			return err
		}
	}
	if err := e.rows.Err(); err != nil {
		return err
	}
	if err := e.ctx.Err(); err != nil {
		return err
	}
	writer.Flush()
	return errors.Join(writer.Error(), e.ctx.Err())
}
