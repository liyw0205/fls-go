package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"time"

	"fls-go/internal/notify"
)

var (
	ErrNotificationEnabled = errors.New("notification verification already enabled")
	ErrNotificationConfig  = errors.New("notification verification is not configured")
	ErrDeliveryFailed      = errors.New("verification notification was rejected")
	ErrDeliveryUnknown     = errors.New("verification notification delivery is unknown")
	ErrResendLimit         = errors.New("verification notification send budget exhausted")
)

type CooldownError struct{ Seconds int }

func (e *CooldownError) Error() string { return "verification notification cooldown" }

type notificationReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}
type notificationChannel struct {
	Config   notify.Telegram
	Revision int64
}
type notificationSend struct {
	ID      []byte
	Cipher  []byte
	Code    string
	Channel notificationChannel
}

func (s *Service) notificationChannel(ctx context.Context, reader notificationReader, enabled bool) (notificationChannel, error) {
	var c notificationChannel
	var fields string
	var cipher []byte
	var id, method string
	var active, policy bool
	err := reader.QueryRowContext(ctx, "SELECT c.id,c.channel,c.fields_json,c.secrets_cipher,c.revision,c.enabled,n.enabled FROM auth_notification n JOIN notification_channels c ON c.id=n.channel_id WHERE n.admin_id=1").Scan(&id, &method, &fields, &cipher, &c.Revision, &active, &policy)
	if errors.Is(err, sql.ErrNoRows) {
		return c, ErrNotificationConfig
	}
	if err != nil {
		return c, err
	}
	if !active || enabled && !policy || method != "telegram" {
		return c, ErrNotificationConfig
	}
	if json.Unmarshal([]byte(fields), &c.Config) != nil {
		return c, ErrFactor
	}
	secret, err := s.store.OpenSecret("notification_channels", id, "secrets", cipher)
	if err != nil {
		return c, ErrFactor
	}
	var secrets struct {
		BotToken string `json:"bot_token"`
	}
	if json.Unmarshal(secret, &secrets) != nil {
		return c, ErrFactor
	}
	c.Config.BotToken = secrets.BotToken
	if c.Config.Validate() != nil {
		return c, ErrNotificationConfig
	}
	return c, nil
}

// Save only an inactive channel. Activation requires a code received on that
// channel, so an incorrect destination cannot silently replace a working factor.
func (s *Service) ConfigureNotification(ctx context.Context, token, kind, current, code string, revision int64, config notify.Telegram) error {
	if config.Validate() != nil {
		return ErrInvalid
	}
	hash, err := s.reauthenticate(ctx, token, kind, current, revision)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = s.sessionRevision(ctx, tx, token, kind, revision, hash); err != nil {
		return err
	}
	var enabled, totp bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM auth_notification WHERE enabled=1),EXISTS(SELECT 1 FROM auth_totp)").Scan(&enabled, &totp); err != nil {
		return err
	}
	if enabled {
		return ErrNotificationEnabled
	}
	if totp {
		if err = s.consumeTOTP(ctx, tx, code); err != nil {
			return err
		}
	}
	var id string
	err = tx.QueryRowContext(ctx, "SELECT channel_id FROM auth_notification WHERE admin_id=1").Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		id, err = randomToken()
	}
	if err != nil {
		return err
	}
	fields, _ := json.Marshal(struct {
		APIBase string `json:"api_base"`
		ChatID  string `json:"chat_id"`
	}{config.APIBase, config.ChatID})
	secret, _ := json.Marshal(struct {
		BotToken string `json:"bot_token"`
	}{config.BotToken})
	cipher, err := s.store.SealSecret("notification_channels", id, "secrets", secret)
	if err != nil {
		return ErrFactor
	}
	now := s.now().UTC().Format(time.RFC3339)
	if _, err = tx.ExecContext(ctx, "INSERT INTO notification_channels(id,name,channel,fields_json,secrets_cipher,created_at,updated_at) VALUES(?,'Login verification','telegram',?,?,?,?) ON CONFLICT(id) DO UPDATE SET fields_json=excluded.fields_json,secrets_cipher=excluded.secrets_cipher,enabled=1,revision=notification_channels.revision+1,updated_at=excluded.updated_at", id, string(fields), cipher, now, now); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO auth_notification(admin_id,channel_id) VALUES(1,?) ON CONFLICT(admin_id) DO NOTHING", id); err != nil {
		return err
	}
	if err = invalidateSessions(ctx, tx, revision); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) EnrollNotification(ctx context.Context, token, kind, current string, revision int64) (Credentials, error) {
	hash, err := s.reauthenticate(ctx, token, kind, current, revision)
	if err != nil {
		return Credentials{}, err
	}
	if err = s.acquire(ctx); err != nil {
		return Credentials{}, err
	}
	defer func() { <-s.work }()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Credentials{}, err
	}
	defer tx.Rollback()
	if _, err = s.sessionRevision(ctx, tx, token, kind, revision, hash); err != nil {
		return Credentials{}, err
	}
	var totp, enabled bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM auth_totp),EXISTS(SELECT 1 FROM auth_notification WHERE enabled=1)").Scan(&totp, &enabled); err != nil {
		return Credentials{}, err
	}
	if totp {
		return Credentials{}, ErrTOTPEnabled
	}
	if enabled {
		return Credentials{}, ErrNotificationEnabled
	}
	channel, err := s.notificationChannel(ctx, tx, false)
	if err != nil {
		return Credentials{}, err
	}
	sessionHash, _ := tokenDigest(token)
	if _, err = tx.ExecContext(ctx, "DELETE FROM auth_challenges WHERE purpose='enrollment' AND session_hash=?", sessionHash); err != nil {
		return Credentials{}, err
	}
	credentials, err := s.createChallenge(ctx, tx, revision, kind, false)
	if err != nil {
		return Credentials{}, err
	}
	id, _ := tokenDigest(credentials.Challenge.ID)
	if _, err = tx.ExecContext(ctx, "UPDATE auth_challenges SET method='notification',purpose='enrollment',session_hash=? WHERE id_hash=?", sessionHash, id); err != nil {
		return Credentials{}, err
	}
	credentials.Challenge.Method = "notification"
	pending, err := s.prepareNotification(ctx, tx, credentials.Challenge, channel)
	if err != nil {
		return Credentials{}, err
	}
	if err = tx.Commit(); err != nil {
		return Credentials{}, err
	}
	return s.deliverNotification(ctx, credentials, pending)
}

func (s *Service) prepareNotification(ctx context.Context, tx *sql.Tx, challenge *Challenge, channel notificationChannel) (notificationSend, error) {
	var pending notificationSend
	id, _ := tokenDigest(challenge.ID)
	now := s.now().Unix()
	var next int64
	if err := tx.QueryRowContext(ctx, "SELECT next_send_at FROM auth_notification WHERE admin_id=1").Scan(&next); err != nil {
		return pending, err
	}
	if next > now {
		return pending, &CooldownError{Seconds: int(next - now)}
	}
	var sends int
	var priorCipher, priorHash []byte
	err := tx.QueryRowContext(ctx, "SELECT sends,history_cipher FROM auth_notification_codes WHERE id_hash=?", id).Scan(&sends, &priorCipher)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return pending, err
	}
	if sends >= 5 {
		return pending, ErrResendLimit
	}
	if priorCipher != nil {
		priorHash, err = s.store.OpenSecret("auth_notification_codes", hex.EncodeToString(id), "history_hashes", priorCipher)
		if err != nil || len(priorHash) != 32*sends {
			return pending, ErrFactor
		}
	}
	var code string
	var digest [32]byte
	for i := 0; i < 10; i++ {
		number, e := rand.Int(rand.Reader, big.NewInt(1000000))
		if e != nil {
			return pending, e
		}
		code = fmt.Sprintf("%06d", number.Int64())
		digest = sha256.Sum256([]byte(code))
		reused := false
		for offset := 0; offset < len(priorHash); offset += 32 {
			if subtle.ConstantTimeCompare(priorHash[offset:offset+32], digest[:]) == 1 {
				reused = true
			}
		}
		if !reused {
			break
		}
		code = ""
	}
	if code == "" {
		return pending, ErrBusy
	}
	cipher, err := s.store.SealSecret("auth_notification_codes", hex.EncodeToString(id), "code_hash", digest[:])
	if err != nil {
		return pending, ErrFactor
	}
	history, err := s.store.SealSecret("auth_notification_codes", hex.EncodeToString(id), "history_hashes", append(priorHash, digest[:]...))
	if err != nil {
		return pending, ErrFactor
	}
	if _, err = tx.ExecContext(ctx, "UPDATE auth_notification SET next_send_at=? WHERE admin_id=1", now+60); err != nil {
		return pending, err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO auth_notification_codes(id_hash,code_cipher,history_cipher,channel_revision,status,sends,next_send_at) VALUES(?,?,?,?,'sending',?,?) ON CONFLICT(id_hash) DO UPDATE SET code_cipher=excluded.code_cipher,history_cipher=excluded.history_cipher,channel_revision=excluded.channel_revision,status='sending',sends=excluded.sends,next_send_at=excluded.next_send_at", id, cipher, history, channel.Revision, sends+1, now+60); err != nil {
		return pending, err
	}
	challenge.Delivery = "sending"
	at := time.Unix(now+60, 0).UTC()
	challenge.ResendAt = &at
	return notificationSend{ID: id, Cipher: cipher, Code: code, Channel: channel}, nil
}

// No database transaction spans the external request. A crash leaves a claimed
// send, never an automatic retry; only a matching generation may become sent.
func (s *Service) deliverNotification(ctx context.Context, credentials Credentials, pending notificationSend) (Credentials, error) {
	status := "sent"
	if err := s.sender.Send(notify.WithTelegramScope(ctx, "auth_telegram"), pending.Channel.Config, "fls-go verification code: "+pending.Code+". Expires in 5 minutes."); err != nil {
		status = "unknown"
		if errors.Is(err, notify.ErrFailed) || errors.Is(err, notify.ErrConfig) {
			status = "failed"
		}
	}
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	result, err := s.db.ExecContext(finish, "UPDATE auth_notification_codes SET status=? WHERE id_hash=? AND code_cipher=? AND status='sending'", status, pending.ID, pending.Cipher)
	if err != nil {
		credentials.Challenge.Delivery = "unknown"
		return credentials, nil
	}
	n, err := result.RowsAffected()
	if err != nil {
		return Credentials{}, err
	}
	if n != 1 {
		return Credentials{}, ErrChallenge
	}
	credentials.Challenge.Delivery = status
	return credentials, nil
}

func (s *Service) consumeNotification(ctx context.Context, tx *sql.Tx, id []byte, code string, enrollment bool) error {
	channel, err := s.notificationChannel(ctx, tx, !enrollment)
	if err != nil {
		return err
	}
	var cipher []byte
	var status string
	var revision int64
	err = tx.QueryRowContext(ctx, "SELECT code_cipher,status,channel_revision FROM auth_notification_codes WHERE id_hash=?", id).Scan(&cipher, &status, &revision)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrChallenge
	}
	if err != nil {
		return err
	}
	if revision != channel.Revision {
		return ErrChallenge
	}
	if status == "failed" {
		return ErrDeliveryFailed
	}
	if status != "sent" {
		return ErrDeliveryUnknown
	}
	plain, err := s.store.OpenSecret("auth_notification_codes", hex.EncodeToString(id), "code_hash", cipher)
	if err != nil || len(plain) != 32 {
		return ErrFactor
	}
	if len(code) != 6 {
		return ErrCode
	}
	for _, c := range code {
		if c < '0' || c > '9' {
			return ErrCode
		}
	}
	digest := sha256.Sum256([]byte(code))
	if subtle.ConstantTimeCompare(plain, digest[:]) != 1 {
		return ErrCode
	}
	return nil
}

func (s *Service) ConfirmNotification(ctx context.Context, token, kind, id, code string) error {
	digest, err := tokenDigest(id)
	if err != nil {
		return ErrChallenge
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	revision, err := s.sessionRevision(ctx, tx, token, kind, 0, "")
	if err != nil {
		return err
	}
	sessionHash, _ := tokenDigest(token)
	var expires int64
	var attempts int
	err = tx.QueryRowContext(ctx, "SELECT expires_at,attempts FROM auth_challenges WHERE id_hash=? AND purpose='enrollment' AND method='notification' AND session_hash=? AND admin_revision=?", digest, sessionHash, revision).Scan(&expires, &attempts)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrChallenge
	}
	if err != nil {
		return err
	}
	if expires <= s.now().Unix() {
		return ErrChallengeExpired
	}
	if attempts >= 5 {
		return ErrChallengeAttempts
	}
	var totp bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM auth_totp)").Scan(&totp); err != nil {
		return err
	}
	if totp {
		return ErrTOTPEnabled
	}
	if err = s.consumeNotification(ctx, tx, digest, code, true); errors.Is(err, ErrCode) {
		return failedCode(ctx, tx, false, digest, attempts)
	}
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE auth_notification SET enabled=1 WHERE admin_id=1"); err != nil {
		return err
	}
	if err = invalidateSessions(ctx, tx, revision); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) DisableNotification(ctx context.Context, token, kind, current string, revision int64) error {
	hash, err := s.reauthenticate(ctx, token, kind, current, revision)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = s.sessionRevision(ctx, tx, token, kind, revision, hash); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, "UPDATE auth_notification SET enabled=0 WHERE admin_id=1 AND enabled=1")
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrNotificationConfig
	}
	if err = invalidateSessions(ctx, tx, revision); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) ResendCode(ctx context.Context, id string) (Credentials, error) {
	digest, err := tokenDigest(id)
	if err != nil {
		return Credentials{}, ErrChallenge
	}
	if err = s.acquire(ctx); err != nil {
		return Credentials{}, err
	}
	defer func() { <-s.work }()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Credentials{}, err
	}
	defer tx.Rollback()
	var kind, method, purpose string
	var expires int64
	var attempts int
	err = tx.QueryRowContext(ctx, "SELECT c.kind,c.method,c.purpose,c.expires_at,c.attempts FROM auth_challenges c JOIN auth_admin a ON a.singleton=c.admin_id AND a.revision=c.admin_revision WHERE c.id_hash=?", digest).Scan(&kind, &method, &purpose, &expires, &attempts)
	if errors.Is(err, sql.ErrNoRows) {
		return Credentials{}, ErrChallenge
	}
	if err != nil {
		return Credentials{}, err
	}
	if purpose != "login" || method != "notification" {
		return Credentials{}, ErrChallenge
	}
	if expires <= s.now().Unix() {
		return Credentials{}, ErrChallengeExpired
	}
	if attempts >= 5 {
		return Credentials{}, ErrChallengeAttempts
	}
	channel, err := s.notificationChannel(ctx, tx, true)
	if err != nil {
		return Credentials{}, err
	}
	credentials := Credentials{Challenge: &Challenge{ID: id, Method: method, ExpiresAt: time.Unix(expires, 0).UTC()}}
	pending, err := s.prepareNotification(ctx, tx, credentials.Challenge, channel)
	if err != nil {
		return Credentials{}, err
	}
	if err = tx.Commit(); err != nil {
		return Credentials{}, err
	}
	return s.deliverNotification(ctx, credentials, pending)
}
