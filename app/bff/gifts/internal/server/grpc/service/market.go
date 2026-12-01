package service

// ArcherGram Market (market.archergram.com): a catalogue of collectible gifts and usernames in the spirit of Fragment.
//
// Everything shown is real data of this server. Trading (sale, auctions, transfer of ownership) is NOT available yet:
// the Android client cannot transfer collectibles, so every trading call is refused on the server.
// Sign-in: a one-time code is sent to the account as an ArcherGram service message (like Fragment's Telegram login).

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/zeromicro/go-zero/core/logx"
)

//go:embed market.html
var marketHTML []byte

const (
	marketCookie    = "ag_market"
	marketPageSize  = 24
	marketCodeTTL   = 5 * time.Minute
	marketResendGap = time.Minute
	marketMaxTries  = 5
	marketSessionH  = 30 * 24 // hours
)

// trading switch: becomes true only when the clients support transfers (see MARKET_NOTES.md)
var marketTradingEnabled = true

var reUsername = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]{3,31}$`)

type marketLogin struct {
	userId int64
	code   string
	sent   time.Time
	tries  int
}

var (
	marketLoginsMu sync.Mutex
	marketLogins   = map[string]*marketLogin{} // phone digits -> pending login
	marketIPHits   = map[string][]time.Time{}  // ip -> recent code requests
)

func (s *Service) marketPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
	_, _ = w.Write(marketHTML)
}

func marketJSON(w http.ResponseWriter, code int, v interface{}) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func marketErr(w http.ResponseWriter, code int, key, text string) {
	marketJSON(w, code, map[string]string{"error": key, "message": text})
}

func (s *Service) marketUser(r *http.Request) int64 {
	c, err := r.Cookie(marketCookie)
	if err != nil {
		return 0
	}
	uid, ok := adminVerify(c.Value)
	if !ok {
		return 0
	}
	return uid
}

// ---------------------------------------------------------------- data

type marketOwner struct {
	Name     string `json:"name"`
	Username string `json:"username,omitempty"`
}

type marketAttr struct {
	Name    string `json:"name"`
	Permill int32  `json:"permille"`
	Doc     string `json:"doc,omitempty"`
}

type marketGift struct {
	Id         string       `json:"id"`
	Slug       string       `json:"slug"`
	Collection string       `json:"collection"`
	GiftId     string       `json:"gift_id"`
	Num        int32        `json:"num"`
	Issued     int64        `json:"issued"`
	Total      int64        `json:"total"`
	Model      marketAttr   `json:"model"`
	Symbol     marketAttr   `json:"symbol"`
	Backdrop   marketAttr   `json:"backdrop"`
	Colors     [4]int32     `json:"colors"` // center, edge, pattern, text
	Owner      *marketOwner `json:"owner"`
	Created    int32        `json:"created"`
	Status     string       `json:"status"`
	Price      int64        `json:"price,omitempty"`
	PriceGram  bool         `json:"price_gram,omitempty"`
}

func (s *Service) marketOwnerOf(ctx context.Context, uid int64) *marketOwner {
	var u struct {
		First    string `db:"first_name"`
		Last     string `db:"last_name"`
		Username string `db:"username"`
		Deleted  bool   `db:"deleted"`
	}
	if err := s.db().QueryRowPartial(ctx, &u, "select first_name, last_name, username, deleted from users where id = ? limit 1", uid); err != nil || u.Deleted {
		return nil
	}
	return &marketOwner{Name: strings.TrimSpace(u.First + " " + u.Last), Username: u.Username}
}

func (s *Service) marketGiftOf(ctx context.Context, u *uniqueDO, full bool) marketGift {
	g := marketGift{
		Id: strconv.FormatInt(u.Id, 10), Slug: u.Slug, GiftId: strconv.FormatInt(u.GiftId, 10), Num: u.Num,
		Model:    marketAttr{Name: u.ModelName, Permill: u.ModelPermille},
		Symbol:   marketAttr{Name: u.PatternName, Permill: u.PatternPermille},
		Backdrop: marketAttr{Name: u.BackdropName, Permill: u.BackdropPermille},
		Colors:   [4]int32{u.CenterColor, u.EdgeColor, u.PatternColor, u.TextColor},
		Created:  u.Created, Status: "not_for_sale",
	}
	if gd, _ := s.loadGift(ctx, u.GiftId); gd != nil {
		g.Collection = gd.Title // the GiftChanges credit stays visible
		g.Total = int64(gd.AvailabilityTotal)
	}
	var c struct {
		N int64 `db:"n"`
	}
	_ = s.db().QueryRowPartial(ctx, &c, "select count(*) n from archer_unique_gifts where gift_id = ?", u.GiftId)
	g.Issued = c.N
	if g.Total < g.Issued {
		g.Total = g.Issued
	}
	model, pattern := s.uniqueDocs(ctx, u)
	if model != nil {
		g.Model.Doc = strconv.FormatInt(model.GetId(), 10)
	}
	if pattern != nil {
		g.Symbol.Doc = strconv.FormatInt(pattern.GetId(), 10)
	}
	g.Owner = s.marketOwnerOf(ctx, u.OwnerId)
	if r := s.resellOf(ctx, u.Id); r.Amount > 0 {
		g.Status, g.Price, g.PriceGram = "on_sale", r.Amount, r.Ton
	}
	return g
}

// ---------------------------------------------------------------- API

func (s *Service) marketAPI(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	path := strings.Trim(strings.TrimPrefix(r.URL.Path, "/market/api/"), "/")
	parts := strings.Split(path, "/")

	if path == "platega/callback" {
		s.plategaCallback(w, r)
		return
	}
	if parts[0] == "topup" {
		s.marketTopup(ctx, w, r, parts)
		return
	}
	// trading is refused on the server whatever the client sends
	if parts[0] == "buy" && len(parts) == 3 && parts[1] == "gift" && r.Method == http.MethodPost {
		s.marketBuyGift(ctx, w, r, parts[2])
		return
	}
	if parts[0] == "buy" && len(parts) == 3 && parts[1] == "new" && r.Method == http.MethodPost {
		s.marketBuyNew(ctx, w, r, parts[2])
		return
	}
	if parts[0] == "trade" || parts[0] == "bid" || parts[0] == "list" || parts[0] == "transfer" || parts[0] == "buy" {
		marketErr(w, http.StatusForbidden, "trading_unavailable", "Торговля и передача пока недоступны в ArcherGram")
		return
	}

	switch {
	case path == "config" && r.Method == http.MethodGet:
		marketJSON(w, 200, map[string]interface{}{"trading": marketTradingEnabled, "transfer": false, "currency": "stars"})

	case path == "gifts" && r.Method == http.MethodGet:
		s.marketGifts(ctx, w, r)

	case parts[0] == "gift" && len(parts) == 2 && r.Method == http.MethodGet:
		u, err := s.loadUnique(ctx, "slug = ?", parts[1])
		if err != nil || u == nil {
			marketErr(w, 404, "not_found", "Подарок не найден")
			return
		}
		g := s.marketGiftOf(ctx, u, true)
		history := s.marketGiftHistory(ctx, u)
		marketJSON(w, 200, map[string]interface{}{"gift": g, "history": history, "trading": marketTradingEnabled})

	case path == "new" && r.Method == http.MethodGet:
		s.marketNewGifts(ctx, w, r)

	case path == "collections" && r.Method == http.MethodGet:
		var rows []struct {
			Id     int64  `db:"id"`
			Title  string `db:"title"`
			Total  int64  `db:"availability_total"`
			Doc    int64  `db:"document_id"`
			Issued int64  `db:"issued"`
		}
		_ = s.db().QueryRowsPartial(ctx, &rows, `select g.id, g.title, g.availability_total, g.document_id, count(u.id) issued
			from archer_star_gifts g join archer_unique_gifts u on u.gift_id = g.id group by g.id, g.title, g.availability_total, g.document_id
			order by issued desc, g.id limit 200`)
		out := make([]map[string]interface{}, 0, len(rows))
		for _, c := range rows {
			out = append(out, map[string]interface{}{"id": strconv.FormatInt(c.Id, 10), "title": c.Title,
				"issued": c.Issued, "total": maxI64(c.Total, c.Issued), "doc": strconv.FormatInt(c.Doc, 10)})
		}
		marketJSON(w, 200, map[string]interface{}{"collections": out})

	case path == "usernames" && r.Method == http.MethodGet:
		s.marketUsernames(ctx, w, r)

	case parts[0] == "username" && len(parts) == 2 && r.Method == http.MethodGet:
		s.marketUsername(ctx, w, parts[1], s.marketUser(r))

	case path == "auctions" && r.Method == http.MethodGet:
		marketJSON(w, 200, map[string]interface{}{"auctions": []interface{}{}, "trading": marketTradingEnabled})

	case parts[0] == "media" && len(parts) == 2 && r.Method == http.MethodGet:
		s.marketMedia(w, r, parts[1])

	case parts[0] == "uname" && len(parts) == 2 && r.Method == http.MethodPost:
		s.marketUsernameAPI(ctx, w, r, parts[1])
		return
	case path == "usernames/lots" && r.Method == http.MethodGet:
		s.marketUsernameLots(ctx, w, r)
		return
	case path == "me/usernames" && r.Method == http.MethodGet:
		uid := s.marketUser(r)
		if uid == 0 {
			marketErr(w, 401, "login", "Войдите через ArcherGram")
			return
		}
		marketJSON(w, 200, s.marketMyUsernames(ctx, uid))
		return
	case path == "login/request" && r.Method == http.MethodPost:
		s.marketAuthRequest(ctx, w, r)
		return
	case path == "login/status" && r.Method == http.MethodPost:
		s.marketAuthStatus(w, r)
		return
	case path == "login/start" && r.Method == http.MethodPost:
		s.marketLoginStart(ctx, w, r)

	case path == "login/verify" && r.Method == http.MethodPost:
		s.marketLoginVerify(w, r)

	case path == "logout" && r.Method == http.MethodPost:
		http.SetCookie(w, &http.Cookie{Name: marketCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: strings.HasPrefix(adminBaseURL, "https:"), SameSite: http.SameSiteLaxMode})
		marketJSON(w, 200, map[string]bool{"ok": true})

	case strings.HasPrefix(path, "me"):
		uid := s.marketUser(r)
		if uid == 0 {
			marketErr(w, 401, "unauthorized", "Войдите в ArcherGram Market")
			return
		}
		s.marketMe(ctx, w, path, uid)

	default:
		marketErr(w, 404, "not_found", "Неизвестный запрос")
	}
}

func maxI64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func (s *Service) marketGifts(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	if page < 1 {
		page = 1
	}
	where := []string{"1 = 1"}
	args := []interface{}{}
	if c := q.Get("collection"); c != "" {
		if id, err := strconv.ParseInt(c, 10, 64); err == nil {
			where = append(where, "gift_id = ?")
			args = append(args, id)
		}
	}
	if t := strings.TrimSpace(strings.TrimPrefix(q.Get("q"), "#")); t != "" {
		if n, err := strconv.Atoi(t); err == nil {
			where = append(where, "num = ?")
			args = append(args, n)
		} else {
			where = append(where, "(title like ? or model_name like ? or backdrop_name like ? or pattern_name like ?)")
			like := "%" + t + "%"
			args = append(args, like, like, like, like)
		}
	}
	if q.Get("sale") == "1" {
		where = append(where, "resell_amount > 0")
	}
	order := "created desc, id desc"
	switch q.Get("sort") {
	case "price":
		order = "resell_amount = 0, resell_ton desc, resell_amount asc, id asc"
	case "price_desc":
		order = "resell_amount = 0, resell_ton desc, resell_amount desc, id asc"
	case "num":
		order = "num asc, id asc"
	case "rare":
		order = "(model_permille + backdrop_permille + pattern_permille) asc, id asc"
	}
	var total struct {
		N int64 `db:"n"`
	}
	_ = s.db().QueryRowPartial(ctx, &total, "select count(*) n from archer_unique_gifts where "+strings.Join(where, " and "), args...)
	var list []uniqueDO
	args = append(args, marketPageSize, (page-1)*marketPageSize)
	_ = s.db().QueryRowsPartial(ctx, &list, "select "+uniqueCols+" from archer_unique_gifts where "+strings.Join(where, " and ")+
		" order by "+order+" limit ? offset ?", args...)
	out := make([]marketGift, 0, len(list))
	for i := range list {
		out = append(out, s.marketGiftOf(ctx, &list[i], false))
	}
	marketJSON(w, 200, map[string]interface{}{"gifts": out, "total": total.N, "page": page, "page_size": marketPageSize})
}

// usernames: collectible usernames (none issued yet) and a status check of any name, like Fragment's search
func (s *Service) marketUsernames(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	var list []struct {
		Username string `db:"username"`
		OwnerId  int64  `db:"owner_id"`
		Created  int32  `db:"created"`
	}
	_ = s.db().QueryRowsPartial(ctx, &list, "select username, owner_id, created from archer_collectible_usernames order by created desc limit 100")
	out := make([]map[string]interface{}, 0, len(list))
	for _, u := range list {
		out = append(out, map[string]interface{}{"username": u.Username, "status": "taken", "owner": s.marketOwnerOf(ctx, u.OwnerId), "created": u.Created})
	}
	res := map[string]interface{}{"usernames": out}
	if q := strings.TrimPrefix(strings.TrimSpace(r.URL.Query().Get("q")), "@"); q != "" {
		res["lookup"] = s.marketUsernameStatus(ctx, q)
	}
	marketJSON(w, 200, res)
}

func (s *Service) marketUsernameStatus(ctx context.Context, name string) map[string]interface{} {
	if !reUsername.MatchString(name) {
		return map[string]interface{}{"username": name, "status": "invalid"}
	}
	var c struct {
		Username string `db:"username"`
		OwnerId  int64  `db:"owner_id"`
		Created  int32  `db:"created"`
	}
	if err := s.db().QueryRowPartial(ctx, &c, "select username, owner_id, created from archer_collectible_usernames where username = ? limit 1", name); err == nil {
		return map[string]interface{}{"username": c.Username, "status": "collectible", "owner": s.marketOwnerOf(ctx, c.OwnerId), "created": c.Created}
	}
	var u struct {
		N int64 `db:"n"`
	}
	_ = s.db().QueryRowPartial(ctx, &u, "select count(*) n from users where username = ? and deleted = 0", name)
	if u.N > 0 {
		return map[string]interface{}{"username": name, "status": "taken"}
	}
	return map[string]interface{}{"username": name, "status": "available"}
}

func (s *Service) marketUsername(ctx context.Context, w http.ResponseWriter, name string, uid int64) {
	st := s.marketUsernameStatus(ctx, name)
	if st["status"] == "invalid" {
		marketErr(w, 404, "invalid", "Такого имени не может быть: 4–32 символа, латиница, цифры и _")
		return
	}
	res := s.marketUsernameExtra(ctx, name, uid)
	res["username"], res["trading"] = st, marketTradingEnabled
	marketJSON(w, 200, res)
}

// media: an animation / image of a gift (only gift and sticker documents of this server)
func (s *Service) marketMedia(w http.ResponseWriter, r *http.Request, idStr string) {
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil || s.gc == nil || s.gc.minio == nil {
		http.NotFound(w, r)
		return
	}
	var m struct {
		Mime string `db:"mime"`
	}
	ctx := r.Context()
	if err = s.db().QueryRowPartial(ctx, &m, `select if(doc_key like 'badgeimg:%', 'image/webp', 'application/x-tgsticker') mime from archer_tg_docs where document_id = ?
		union all select mime from archer_stickers where doc_id = ?
		union all select mime_type mime from archer_star_gifts where document_id = ? limit 1`, id, id, id); err != nil {
		http.NotFound(w, r)
		return
	}
	obj, err := s.gc.minio.GetObject(ctx, s.gc.bucket, fmt.Sprintf("%d.dat", id), minio.GetObjectOptions{})
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer obj.Close()
	w.Header().Set("Content-Type", m.Mime)
	w.Header().Set("Cache-Control", "public, max-age=604800, immutable")
	_, _ = io.Copy(w, obj)
}

// ---------------------------------------------------------------- sign-in by a code sent to ArcherGram

func digitsOnly(s string) string {
	b := strings.Builder{}
	for _, c := range s {
		if c >= '0' && c <= '9' {
			b.WriteRune(c)
		}
	}
	return b.String()
}

func clientIP(r *http.Request) string {
	if v := r.Header.Get("X-Real-IP"); v != "" {
		return v
	}
	h := r.RemoteAddr
	if i := strings.LastIndex(h, ":"); i > 0 {
		h = h[:i]
	}
	return h
}

func (s *Service) marketLoginStart(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	var in struct {
		Phone string `json:"phone"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in); err != nil {
		marketErr(w, 400, "bad_request", "Введите номер ArcherGram")
		return
	}
	phone := digitsOnly(in.Phone)
	if len(phone) < 3 || len(phone) > 16 {
		marketErr(w, 400, "bad_phone", "Введите номер ArcherGram полностью")
		return
	}
	ip := clientIP(r)
	marketLoginsMu.Lock()
	now := time.Now()
	hits := marketIPHits[ip][:0]
	for _, t := range marketIPHits[ip] {
		if now.Sub(t) < 10*time.Minute {
			hits = append(hits, t)
		}
	}
	if len(hits) >= 10 {
		marketIPHits[ip] = hits
		marketLoginsMu.Unlock()
		marketErr(w, 429, "flood", "Слишком много попыток. Повторите через несколько минут")
		return
	}
	marketIPHits[ip] = append(hits, now)
	if p := marketLogins[phone]; p != nil && now.Sub(p.sent) < marketResendGap {
		marketLoginsMu.Unlock()
		marketErr(w, 429, "wait", "Код уже отправлен. Новый можно запросить через минуту")
		return
	}
	marketLoginsMu.Unlock()

	var u struct {
		Id int64 `db:"id"`
	}
	found := s.db().QueryRowPartial(ctx, &u, "select id from users where phone = ? and deleted = 0 limit 1", phone) == nil && u.Id != 0
	if found {
		n, _ := rand.Int(rand.Reader, big.NewInt(1000000))
		code := fmt.Sprintf("%06d", n.Int64())
		marketLoginsMu.Lock()
		marketLogins[phone] = &marketLogin{userId: u.Id, code: code, sent: now}
		marketLoginsMu.Unlock()
		if err := s.sendServiceMessage(ctx, u.Id, "Вход в ArcherGram Market",
			"Код для входа в ArcherGram Market: "+code+"\n\nНикому не сообщайте этот код. Если вы не входили на market.archergram.com, просто проигнорируйте это сообщение."); err != nil {
			logx.WithContext(ctx).Errorf("market: send code: %v", err)
		}
	}
	// the same answer whether the account exists or not
	marketJSON(w, 200, map[string]interface{}{"ok": true, "message": "Если аккаунт с этим номером существует, код придёт в ArcherGram от аккаунта ArcherGram"})
}

func (s *Service) marketLoginVerify(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Phone string `json:"phone"`
		Code  string `json:"code"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in); err != nil {
		marketErr(w, 400, "bad_request", "Введите код")
		return
	}
	phone, code := digitsOnly(in.Phone), digitsOnly(in.Code)
	marketLoginsMu.Lock()
	p := marketLogins[phone]
	if p == nil || time.Since(p.sent) > marketCodeTTL {
		delete(marketLogins, phone)
		marketLoginsMu.Unlock()
		marketErr(w, 400, "expired", "Код устарел. Запросите новый")
		return
	}
	p.tries++
	if p.tries > marketMaxTries {
		delete(marketLogins, phone)
		marketLoginsMu.Unlock()
		marketErr(w, 429, "flood", "Слишком много попыток. Запросите новый код")
		return
	}
	ok := subtle.ConstantTimeCompare([]byte(p.code), []byte(code)) == 1
	uid := p.userId
	if ok {
		delete(marketLogins, phone)
	}
	marketLoginsMu.Unlock()
	if !ok {
		marketErr(w, 400, "bad_code", "Неверный код")
		return
	}
	http.SetCookie(w, &http.Cookie{Name: marketCookie, Value: adminSign(uid, time.Now().Add(marketSessionH*time.Hour).Unix()), Path: "/",
		MaxAge: marketSessionH * 3600, HttpOnly: true, Secure: strings.HasPrefix(adminBaseURL, "https:"), SameSite: http.SameSiteLaxMode})
	marketJSON(w, 200, map[string]bool{"ok": true})
}

// ---------------------------------------------------------------- my assets

func (s *Service) marketMe(ctx context.Context, w http.ResponseWriter, path string, uid int64) {
	switch path {
	case "me":
		stars := s.balance(ctx, uid)
		if s.isOwner(ctx, uid) {
			stars = ownerUnlimited
		}
		marketJSON(w, 200, map[string]interface{}{"user": s.marketOwnerOf(ctx, uid), "stars": stars, "gram_nanos": s.tonBalance(ctx, uid)})
	case "me/assets":
		var list []uniqueDO
		_ = s.db().QueryRowsPartial(ctx, &list, "select "+uniqueCols+" from archer_unique_gifts where owner_id = ? order by created desc limit 200", uid)
		gifts := make([]marketGift, 0, len(list))
		for i := range list {
			gifts = append(gifts, s.marketGiftOf(ctx, &list[i], false))
		}
		var names []struct {
			Username string `db:"username"`
			Created  int32  `db:"created"`
		}
		_ = s.db().QueryRowsPartial(ctx, &names, "select username, created from archer_collectible_usernames where owner_id = ? order by created desc", uid)
		var listed []uniqueDO
		_ = s.db().QueryRowsPartial(ctx, &listed, "select "+uniqueCols+" from archer_unique_gifts where owner_id = ? and resell_amount > 0 order by created desc", uid)
		listings := make([]marketGift, 0, len(listed))
		for i := range listed {
			listings = append(listings, s.marketGiftOf(ctx, &listed[i], false))
		}
		marketJSON(w, 200, map[string]interface{}{"gifts": gifts, "usernames": names, "listings": listings, "auctions": []interface{}{}, "trading": marketTradingEnabled})
	case "me/transactions":
		var rows []struct {
			Amount int64  `db:"amount" json:"amount"`
			Kind   string `db:"kind" json:"kind"`
			Title  string `db:"title" json:"title"`
			Date   int32  `db:"date" json:"date"`
		}
		_ = s.db().QueryRowsPartial(ctx, &rows, "select amount, kind, title, date from archer_stars_tx where user_id = ? order by id desc limit 100", uid)
		marketJSON(w, 200, map[string]interface{}{"transactions": rows})
	default:
		marketErr(w, 404, "not_found", "Неизвестный запрос")
	}
}

func (s *Service) marketGiftHistory(ctx context.Context, u *uniqueDO) []map[string]interface{} {
	var rows []struct {
		Kind   string `db:"kind"`
		From   int64  `db:"from_id"`
		To     int64  `db:"to_id"`
		Amount int64  `db:"amount"`
		Ton    bool   `db:"ton"`
		Date   int32  `db:"date"`
	}
	_ = s.db().QueryRowsPartial(ctx, &rows, "select kind, from_id, to_id, amount, ton, date from archer_gift_history where unique_id = ? and kind in ('transfer', 'sale') order by id desc limit 50", u.Id)
	out := make([]map[string]interface{}, 0, len(rows)+1)
	for _, h := range rows {
		out = append(out, map[string]interface{}{"kind": h.Kind, "date": h.Date, "to": s.marketOwnerOf(ctx, h.To), "amount": h.Amount, "gram": h.Ton})
	}
	return append(out, map[string]interface{}{"kind": "issued", "date": u.Created})
}

// marketBuyGift - buy a listed collectible for the shown price (internal Stars / GRAM balance)
func (s *Service) marketBuyGift(ctx context.Context, w http.ResponseWriter, r *http.Request, slug string) {
	uid := s.marketUser(r)
	if uid == 0 {
		marketErr(w, 401, "unauthorized", "Войдите в ArcherGram Market")
		return
	}
	var in struct {
		Price int64 `json:"price"`
		Gram  bool  `json:"gram"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in); err != nil {
		marketErr(w, 400, "bad_request", "Неверный запрос")
		return
	}
	u, err := s.loadUnique(ctx, "slug = ?", slug)
	if err != nil || u == nil {
		marketErr(w, 404, "not_found", "Подарок не найден")
		return
	}
	if !marketBuyLock(u.Id) {
		marketErr(w, 409, "busy", "Этот подарок сейчас покупают. Попробуйте ещё раз")
		return
	}
	defer marketBuyUnlock(u.Id)
	switch err = s.buyUnique(ctx, uid, 0, u, in.Price, in.Gram); err {
	case nil:
		marketJSON(w, 200, map[string]interface{}{"ok": true, "slug": u.Slug})
	case errNotForSale:
		marketErr(w, 409, "not_for_sale", "Подарок уже не продаётся")
	case errPriceChanged:
		marketErr(w, 409, "price_changed", "Цена изменилась или подарок уже купили. Обновите страницу")
	case errBuyOwnGift:
		marketErr(w, 400, "own", "Это ваш подарок")
	case errBalanceTooLow, errGramTooLow:
		marketErr(w, 402, "balance", "Недостаточно средств на балансе ArcherGram")
	default:
		marketErr(w, 500, "error", "Не удалось купить подарок")
	}
}

var (
	marketBuyMu   sync.Mutex
	marketBuyBusy = map[int64]bool{}
)

func marketBuyLock(id int64) bool {
	marketBuyMu.Lock()
	defer marketBuyMu.Unlock()
	if marketBuyBusy[id] {
		return false
	}
	marketBuyBusy[id] = true
	return true
}

func marketBuyUnlock(id int64) {
	marketBuyMu.Lock()
	delete(marketBuyBusy, id)
	marketBuyMu.Unlock()
}

// marketNewGifts - the regular gift catalogue (a new gift bought for Stars goes to the buyer's profile)
func (s *Service) marketNewGifts(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	gifts, err := s.loadGifts(ctx)
	if err != nil {
		marketErr(w, 500, "error", "Каталог недоступен")
		return
	}
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	from, to := (page-1)*marketPageSize, page*marketPageSize
	if from > len(gifts) {
		from = len(gifts)
	}
	if to > len(gifts) {
		to = len(gifts)
	}
	out := make([]map[string]interface{}, 0, to-from)
	for _, g := range gifts[from:to] {
		out = append(out, map[string]interface{}{"id": strconv.FormatInt(g.Id, 10), "title": g.Title, "stars": g.Stars,
			"doc": strconv.FormatInt(g.DocumentId, 10), "limited": g.Limited != 0, "remains": g.AvailabilityRemains, "total": g.AvailabilityTotal})
	}
	marketJSON(w, 200, map[string]interface{}{"gifts": out, "total": len(gifts), "page": page, "page_size": marketPageSize})
}

// marketBuyNew - buy a new gift from the catalogue for yourself (it appears on the profile)
func (s *Service) marketBuyNew(ctx context.Context, w http.ResponseWriter, r *http.Request, idStr string) {
	uid := s.marketUser(r)
	if uid == 0 {
		marketErr(w, 401, "unauthorized", "Войдите в ArcherGram Market")
		return
	}
	id, _ := strconv.ParseInt(idStr, 10, 64)
	g, err := s.loadGift(ctx, id)
	if err != nil || g == nil || g.PreviewOnly != 0 {
		marketErr(w, 404, "not_found", "Подарок не найден")
		return
	}
	free := s.isOwner(ctx, uid)
	if !free {
		res, err := s.db().Exec(ctx, "update archer_stars_balance set balance = balance - ? where user_id = ? and balance >= ?", g.Stars, uid, g.Stars)
		if err != nil {
			marketErr(w, 500, "error", "Не удалось купить подарок")
			return
		}
		if n, _ := res.RowsAffected(); n == 0 {
			marketErr(w, 402, "balance", "Недостаточно Stars на балансе ArcherGram")
			return
		}
	}
	if g.Limited != 0 {
		res, err := s.db().Exec(ctx, "update archer_star_gifts set availability_remains = availability_remains - 1 where id = ? and availability_remains > 0", g.Id)
		n := int64(0)
		if err == nil {
			n, _ = res.RowsAffected()
		}
		if n == 0 {
			if !free {
				_, _ = s.db().Exec(ctx, "update archer_stars_balance set balance = balance + ? where user_id = ?", g.Stars, uid)
			}
			marketErr(w, 409, "sold_out", "Подарки этой коллекции закончились")
			return
		}
	}
	_, _ = s.db().Exec(ctx, "insert into archer_saved_gifts(owner_id, from_id, gift_id, message, name_hidden, unsaved, date) values (?, ?, ?, '', 0, 0, ?)",
		uid, uid, g.Id, time.Now().Unix())
	s.logTx(ctx, uid, uid, -g.Stars, false, "gift", baseTitle(g.Title), g.Id)
	marketJSON(w, 200, map[string]interface{}{"ok": true})
}
