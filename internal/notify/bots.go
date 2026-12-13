package notify

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strconv"
)

var ErrBotTarget = errors.New("bot notification target is unavailable or changed")
var botBindingID = regexp.MustCompile(`^binding_[a-f0-9]{32}$`)

type BotTarget struct {
	Kind      string
	BindingID string
	Revision  int64
}

// The adapter owns credentials and binding authorization; notify owns delivery evidence.
type BotSender interface {
	ValidateNotificationTx(context.Context, *sql.Tx, string, BotTarget) error
	SendNotification(context.Context, string, BotTarget, string) error
}

func (s *Service) SetBotSender(sender BotSender) { s.bots = sender }

func botTarget(fields map[string]string) (BotTarget, error) {
	revision, err := strconv.ParseInt(fields["BOT_REVISION"], 10, 64)
	target := BotTarget{fields["BOT_KIND"], fields["BOT_BINDING_ID"], revision}
	if err != nil || revision < 1 || strconv.FormatInt(revision, 10) != fields["BOT_REVISION"] || !botBindingID.MatchString(target.BindingID) || target.Kind != "telegram" && target.Kind != "qq" && target.Kind != "onebot-v11" {
		return target, ErrConfig
	}
	return target, nil
}

func (s *Service) validateBotTx(ctx context.Context, tx *sql.Tx, principal string, c Channel) error {
	if c.Channel != "bot" {
		return nil
	}
	target, err := botTarget(c.Fields)
	if err != nil {
		return err
	}
	if s.bots == nil {
		return ErrBotTarget
	}
	return s.bots.ValidateNotificationTx(ctx, tx, principal, target)
}

func botMessage(title, content string) string {
	message := cleanText(title) + "\n\n" + cleanText(content)
	const limit = 2000 // Conservative UTF-8 byte limit shared by the three protocols.
	const marker = "\n[fls-go] notification truncated"
	if len(message) > limit {
		message = prefix(message, limit-len(marker)) + marker
	}
	return message
}
