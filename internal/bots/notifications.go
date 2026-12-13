package bots

import (
	"context"
	"database/sql"
	"errors"
	"unicode/utf8"

	"fls-go/internal/notify"
	"fls-go/internal/operations"
)

func (s *Service) notificationBinding(ctx context.Context, tx *sql.Tx, principal string, target notify.BotTarget) (State, string, Binding, error) {
	state, secret, err := s.load(ctx, tx)
	if err != nil {
		return state, "", Binding{}, err
	}
	if !state.Enabled || !state.Configured || state.Revision != target.Revision {
		return state, "", Binding{}, notify.ErrBotTarget
	}
	var binding Binding
	err = tx.QueryRowContext(ctx, "SELECT id,user_id,chat_id,created_at FROM bot_bindings WHERE id=? AND kind=? AND epoch=? AND principal=?", target.BindingID, s.kind, state.Epoch, principal).Scan(&binding.ID, &binding.UserID, &binding.ChatID, &binding.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !allowed(state.Configuration, binding.UserID, binding.ChatID) {
		return state, "", binding, notify.ErrBotTarget
	}
	return state, secret, binding, err
}

func (s *Service) ValidateNotificationTx(ctx context.Context, tx *sql.Tx, principal string, target notify.BotTarget) error {
	adapter := s.ForKind(target.Kind)
	if adapter == nil {
		return notify.ErrBotTarget
	}
	_, _, _, err := adapter.notificationBinding(ctx, tx, principal, target)
	return err
}

func (s *Service) SendNotification(ctx context.Context, principal string, target notify.BotTarget, text string) error {
	adapter := s.ForKind(target.Kind)
	if adapter == nil || !utf8.ValidString(text) || len(text) == 0 || len(text) > 2000 {
		return notify.ErrConfig
	}
	return adapter.sendNotification(ctx, principal, target, text)
}

func (s *Service) sendNotification(ctx context.Context, principal string, target notify.BotTarget, text string) error {
	// Match configuration/revocation lock order; never acquire control inside an existing transaction.
	s.control.Lock()
	tx, err := s.db.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		s.control.Unlock()
		return err
	}
	state, secret, binding, err := s.notificationBinding(ctx, tx, principal, target)
	if err == nil {
		err = tx.Commit()
	} else {
		_ = tx.Rollback()
	}
	s.mu.Lock()
	active, revision, client, peer := s.active, s.activeRevision, s.qqClient, s.onebotSession
	s.mu.Unlock()
	s.control.Unlock()
	if err != nil {
		return err
	}
	if active == nil || active.Err() != nil || revision != target.Revision || s.kind == "qq" && client == nil || s.kind == "onebot-v11" && peer == nil {
		return notify.ErrBotTarget
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(active, cancel)
	defer stop()
	if ctx.Err() != nil {
		return notify.ErrBotTarget
	}
	if s.kind == "telegram" {
		return s.sender.Send(ctx, notify.Telegram{APIBase: state.APIBase, BotToken: secret, ChatID: binding.ChatID}, text)
	}
	var change operations.Change
	if s.kind == "qq" {
		change = sendQQMessage(ctx, client, binding.ChatID, text, "")
	} else {
		change = sendOneBotMessage(ctx, peer, binding.ChatID, text)
	}
	switch change.State {
	case "succeeded":
		return nil
	case "failed":
		if change.Code == "bot_not_connected" {
			return notify.ErrBotTarget
		}
		return notify.ErrFailed
	default:
		return notify.ErrUnknown
	}
}
