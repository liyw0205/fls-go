package video

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"fls-go/internal/operations"
	"fls-go/internal/store"
)

var (
	ErrInvalid = errors.New("invalid video favorite")
	ErrStale   = errors.New("video favorite revision changed")
	ErrExists  = errors.New("video page already bookmarked")
)

type Source struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	URL           string `json:"url"`
	AccountMode   string `json:"account_mode"`
	FavoritesMode string `json:"favorites_mode"`
	RemoteSync    bool   `json:"remote_sync"`
}

func Sources() []Source {
	return []Source{{ID: "missav", Name: "MissAV", URL: "https://missav.ai/", AccountMode: "external_only", FavoritesMode: "local"}}
}

type Favorite struct {
	ID        string    `json:"id"`
	SourceID  string    `json:"source_id"`
	URL       string    `json:"url"`
	Title     string    `json:"title"`
	Revision  int64     `json:"revision"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type Input struct {
	SourceID string `json:"source_id"`
	URL      string `json:"url"`
	Title    string `json:"title"`
}

type Page struct {
	Items    []Favorite `json:"items"`
	Page     int        `json:"page"`
	PageSize int        `json:"page_size"`
	Total    int        `json:"total"`
}

type Service struct {
	db  *sql.DB
	ops *operations.Service
}

func New(database *store.Store, receipts *operations.Service) *Service {
	return &Service{db: database.DB, ops: receipts}
}

var segment = regexp.MustCompile(`^[A-Za-z0-9_-]{1,180}$`)
var favoriteID = regexp.MustCompile(`^fav_[a-f0-9]{32}$`)

// Links are stored, never fetched by the server. Do not turn bookmarks into a proxy.
func CanonicalURL(value string) (string, error) {
	if len(value) > 600 || strings.ContainsAny(value, "\\%\r\n\t") {
		return "", ErrInvalid
	}
	u, err := url.Parse(value)
	if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Host, "missav.ai") || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(value, "#") || u.RawPath != "" || u.Opaque != "" {
		return "", ErrInvalid
	}
	path := strings.TrimSuffix(u.Path, "/")
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if !strings.HasPrefix(path, "/") || len(parts) > 3 {
		return "", ErrInvalid
	}
	for _, part := range parts {
		if !segment.MatchString(part) {
			return "", ErrInvalid
		}
		switch strings.ToLower(part) {
		case "login", "logout", "register", "search", "account", "accounts", "favorite", "favorites", "favourite", "favourites", "user", "users", "auth", "signin", "signout", "signup":
			return "", ErrInvalid
		}
	}
	u.Host = "missav.ai"
	u.Path = path
	return u.String(), nil
}

func cleanTitle(value string) (string, error) {
	if !utf8.ValidString(value) || strings.ContainsFunc(value, unicode.IsControl) {
		return "", ErrInvalid
	}
	value = strings.TrimSpace(value)
	if length := utf8.RuneCountInString(value); length < 1 || length > 200 {
		return "", ErrInvalid
	}
	return value, nil
}

func principalValid(principal string) bool {
	return len(principal) > 0 && len(principal) <= 200 && utf8.ValidString(principal) && !strings.ContainsFunc(principal, unicode.IsControl)
}

func load(ctx context.Context, tx *sql.Tx, principal, id string) (Favorite, error) {
	var favorite Favorite
	var created, updated string
	err := tx.QueryRowContext(ctx, "SELECT id,source_id,url,title,revision,created_at,updated_at FROM video_favorites WHERE principal=? AND id=?", principal, id).Scan(&favorite.ID, &favorite.SourceID, &favorite.URL, &favorite.Title, &favorite.Revision, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return favorite, operations.ErrNotFound
	}
	if err != nil {
		return favorite, err
	}
	canonical, urlErr := CanonicalURL(favorite.URL)
	title, titleErr := cleanTitle(favorite.Title)
	if urlErr != nil || canonical != favorite.URL || titleErr != nil || title != favorite.Title || !favoriteID.MatchString(favorite.ID) || favorite.SourceID != "missav" || favorite.Revision < 1 {
		return Favorite{}, operations.ErrCorrupt
	}
	favorite.CreatedAt, err = time.Parse(time.RFC3339Nano, created)
	if err != nil {
		return Favorite{}, operations.ErrCorrupt
	}
	favorite.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated)
	if err != nil {
		return Favorite{}, operations.ErrCorrupt
	}
	return favorite, nil
}

func (s *Service) Get(ctx context.Context, principal, id string) (Favorite, error) {
	if !principalValid(principal) || !favoriteID.MatchString(id) {
		return Favorite{}, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Favorite{}, err
	}
	defer tx.Rollback()
	favorite, err := load(ctx, tx, principal, id)
	if err != nil {
		return Favorite{}, err
	}
	return favorite, tx.Commit()
}

func (s *Service) List(ctx context.Context, principal string, page, size int, q string) (Page, error) {
	if !principalValid(principal) || page < 1 || page > 1000000 || size < 1 || size > 100 || len(q) > 200 || !utf8.ValidString(q) || strings.ContainsFunc(q, unicode.IsControl) {
		return Page{}, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Page{}, err
	}
	defer tx.Rollback()
	result := Page{Items: []Favorite{}, Page: page, PageSize: size}
	where := "principal=? AND (?='' OR instr(lower(title),lower(?))>0 OR instr(lower(url),lower(?))>0)"
	args := []any{principal, q, q, q}
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM video_favorites WHERE "+where, args...).Scan(&result.Total); err != nil {
		return Page{}, err
	}
	rows, err := tx.QueryContext(ctx, "SELECT id FROM video_favorites WHERE "+where+" ORDER BY created_at DESC,id DESC LIMIT ? OFFSET ?", append(args, size, (page-1)*size)...)
	if err != nil {
		return Page{}, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return Page{}, err
		}
		ids = append(ids, id)
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return Page{}, err
	}
	for _, id := range ids {
		favorite, err := load(ctx, tx, principal, id)
		if err != nil {
			return Page{}, err
		}
		result.Items = append(result.Items, favorite)
	}
	return result, tx.Commit()
}

func result(favorite Favorite) (operations.Change, error) {
	data, err := json.Marshal(map[string]any{"favorite": favorite})
	return operations.Change{Result: data, ResourceID: &favorite.ID}, err
}

func (s *Service) Create(ctx context.Context, request operations.Request, input Input) (operations.Receipt, error) {
	canonical, err := CanonicalURL(input.URL)
	if err != nil || input.SourceID != "missav" {
		return operations.Receipt{}, ErrInvalid
	}
	input.Title, err = cleanTitle(input.Title)
	if err != nil {
		return operations.Receipt{}, err
	}
	input.URL = canonical
	options, _ := json.Marshal(input)
	request.Intent = operations.Intent{Kind: "video_favorites.create", ResourceType: "video_favorite", Options: options}
	return s.ops.Execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
		var exists bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM video_favorites WHERE principal=? AND source_id=? AND url=?)", request.Principal, input.SourceID, input.URL).Scan(&exists); err != nil {
			return operations.Change{}, err
		}
		if exists {
			return operations.Change{}, ErrExists
		}
		var count int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM video_favorites WHERE principal=?", request.Principal).Scan(&count); err != nil {
			return operations.Change{}, err
		}
		if count >= 4096 {
			return operations.Change{}, operations.ErrCapacity
		}
		var random [16]byte
		if _, err := rand.Read(random[:]); err != nil {
			return operations.Change{}, err
		}
		id := "fav_" + hex.EncodeToString(random[:])
		now := time.Now().UTC().Format(time.RFC3339Nano)
		if _, err := tx.ExecContext(ctx, "INSERT INTO video_favorites(id,principal,source_id,url,title,created_at,updated_at) VALUES(?,?,?,?,?,?,?)", id, request.Principal, input.SourceID, input.URL, input.Title, now, now); err != nil {
			return operations.Change{}, err
		}
		favorite, err := load(ctx, tx, request.Principal, id)
		if err != nil {
			return operations.Change{}, err
		}
		return result(favorite)
	})
}

func (s *Service) Update(ctx context.Context, request operations.Request, id string, revision int64, title string) (operations.Receipt, error) {
	clean, err := cleanTitle(title)
	if err != nil || !favoriteID.MatchString(id) || revision < 1 {
		return operations.Receipt{}, ErrInvalid
	}
	options, _ := json.Marshal(map[string]string{"title": clean})
	request.Intent = operations.Intent{Kind: "video_favorites.update", ResourceType: "video_favorite", ResourceID: id, Revisions: map[string]int64{id: revision}, Options: options}
	return s.ops.Execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
		favorite, err := load(ctx, tx, request.Principal, id)
		if err != nil {
			return operations.Change{}, err
		}
		if favorite.Revision != revision {
			return operations.Change{}, ErrStale
		}
		if _, err = tx.ExecContext(ctx, "UPDATE video_favorites SET title=?,revision=revision+1,updated_at=? WHERE principal=? AND id=? AND revision=?", clean, time.Now().UTC().Format(time.RFC3339Nano), request.Principal, id, revision); err != nil {
			return operations.Change{}, err
		}
		favorite, err = load(ctx, tx, request.Principal, id)
		if err != nil {
			return operations.Change{}, err
		}
		return result(favorite)
	})
}

func (s *Service) Delete(ctx context.Context, request operations.Request, id string, revision int64) (operations.Receipt, error) {
	if !favoriteID.MatchString(id) || revision < 1 {
		return operations.Receipt{}, ErrInvalid
	}
	request.Intent = operations.Intent{Kind: "video_favorites.delete", ResourceType: "video_favorite", ResourceID: id, Revisions: map[string]int64{id: revision}}
	return s.ops.Execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
		favorite, err := load(ctx, tx, request.Principal, id)
		if err != nil {
			return operations.Change{}, err
		}
		if favorite.Revision != revision {
			return operations.Change{}, ErrStale
		}
		if _, err = tx.ExecContext(ctx, "DELETE FROM video_favorites WHERE principal=? AND id=? AND revision=?", request.Principal, id, revision); err != nil {
			return operations.Change{}, err
		}
		data, _ := json.Marshal(map[string]any{"deleted": true, "id": id})
		return operations.Change{Result: data, ResourceID: &id}, nil
	})
}
