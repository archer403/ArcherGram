package service

// ArcherGram: the wallet card of "Деньги" - the unique gifts the user put on it (position, size, angle) and the gift whose
// backdrop colors it. Saved by the owner, read by anyone who opens the profile card.

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"time"
)

type walletCardSticker struct {
	Slug     string  `json:"slug"`
	X        float64 `json:"x"`
	Y        float64 `json:"y"`
	W        float64 `json:"w"`
	H        float64 `json:"h"`
	Rotation float64 `json:"rotation"`
}

type walletCardLayout struct {
	Bg       string              `json:"bg"`
	Stickers []walletCardSticker `json:"stickers"`
}

var walletCardSlug = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func finite(v float64, lo, hi float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= lo && v <= hi
}

// walletCardAPI - GET /gram/api/card?u=<user id> (any signed-in user), POST /gram/api/card (the owner's own card)
func (s *Service) walletCardAPI(w http.ResponseWriter, r *http.Request, uid int64) {
	ctx := r.Context()
	_, _ = s.db().Exec(ctx, "create table if not exists archer_wallet_card(user_id bigint primary key, data text not null, updated bigint not null) default charset=utf8mb4")
	if r.Method == http.MethodGet {
		target := uid
		if v, err := strconv.ParseInt(r.URL.Query().Get("u"), 10, 64); err == nil && v > 0 {
			target = v
		}
		gramJSON(w, 200, map[string]interface{}{"card": s.walletCardLoad(ctx, target)})
		return
	}
	if r.Method != http.MethodPost {
		gramJSON(w, 405, map[string]string{"error": "method"})
		return
	}
	var in walletCardLayout
	if err := json.NewDecoder(io.LimitReader(r.Body, 16384)).Decode(&in); err != nil {
		gramJSON(w, 400, map[string]string{"error": "bad_json"})
		return
	}
	if in.Bg != "" && !walletCardSlug.MatchString(in.Bg) {
		gramJSON(w, 400, map[string]string{"error": "bad_bg"})
		return
	}
	if len(in.Stickers) > 10 {
		gramJSON(w, 400, map[string]string{"error": "too_many"})
		return
	}
	for _, st := range in.Stickers {
		if !walletCardSlug.MatchString(st.Slug) || !finite(st.X, -50, 150) || !finite(st.Y, -50, 150) ||
			!finite(st.W, 0, 200) || !finite(st.H, 0, 300) || !finite(st.Rotation, -720, 720) {
			gramJSON(w, 400, map[string]string{"error": "bad_sticker"})
			return
		}
	}
	data, _ := json.Marshal(in)
	if _, err := s.db().Exec(ctx, "insert into archer_wallet_card(user_id, data, updated) values (?, ?, ?) on duplicate key update data = values(data), updated = values(updated)", uid, string(data), time.Now().Unix()); err != nil {
		gramJSON(w, 500, map[string]string{"error": "db"})
		return
	}
	gramJSON(w, 200, map[string]interface{}{"ok": true})
}

func (s *Service) walletCardLoad(ctx context.Context, uid int64) *walletCardLayout {
	var row struct {
		Data string `db:"data"`
	}
	if s.db().QueryRowPartial(ctx, &row, "select data from archer_wallet_card where user_id = ? limit 1", uid) != nil || row.Data == "" {
		return nil
	}
	var l walletCardLayout
	if json.Unmarshal([]byte(row.Data), &l) != nil {
		return nil
	}
	return &l
}
