package service

// ArcherGram admin panel (admin.archergram.com): opened inside the app from Settings by the founder's accounts.
// Login: help.getAppConfig gives owner accounts a signed one-time link; the page then works with a signed cookie.
// Every API call checks again that the account still has the founder's rights.

import (
	"github.com/teamgram/teamgram-server/app/archerbadge"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/teamgram-server/app/bff/configuration/apphook"
	userpb "github.com/teamgram/teamgram-server/app/service/biz/user/user"
	"github.com/zeromicro/go-zero/core/logx"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// adminBaseURL - public address of this panel (env ARCHER_PUBLIC_URL; the test server on a PC uses its LAN address)
var adminBaseURL = func() string {
	if v := strings.TrimRight(strings.TrimSpace(os.Getenv("ARCHER_PUBLIC_URL")), "/"); v != "" {
		return v
	}
	return "https://admin.archergram.com"
}()

//go:embed admin.html
var adminHTML []byte

const (
	adminAddr   = ":8090"
	adminCookie = "ag_admin"
)

var adminSecret []byte

// loadAdminSecret - the signing key lives in archer_kv; it is created on the host with the mysql client
// (never through this service: its SQL log would print the value). Without it the panel stays closed.
func (s *Service) loadAdminSecret(ctx context.Context) {
	var r struct {
		V string `db:"v"`
	}
	if err := s.db().QueryRowPartial(ctx, &r, "select v from archer_kv where k = 'admin_secret' limit 1"); err == nil && len(r.V) >= 64 {
		adminSecret, _ = hex.DecodeString(r.V)
		return
	}
	logx.Errorf("admin panel: no admin_secret in archer_kv, the panel is closed")
}

func adminSign(userId, exp int64) string {
	payload := fmt.Sprintf("%d.%d", userId, exp)
	m := hmac.New(sha256.New, adminSecret)
	m.Write([]byte(payload))
	return payload + "." + base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func adminVerify(tok string) (int64, bool) {
	p := strings.Split(tok, ".")
	if len(p) != 3 || len(adminSecret) == 0 {
		return 0, false
	}
	uid, err1 := strconv.ParseInt(p[0], 10, 64)
	exp, err2 := strconv.ParseInt(p[1], 10, 64)
	if err1 != nil || err2 != nil || time.Now().Unix() > exp {
		return 0, false
	}
	if !hmac.Equal([]byte(adminSign(uid, exp)), []byte(tok)) {
		return 0, false
	}
	return uid, true
}

// startAdmin - the panel's HTTP server and its link in the app config
func (s *Service) startAdmin() {
	ctx := context.Background()
	s.loadAdminSecret(ctx)
	apphook.AppConfigExtra = s.appConfigFor
	mux := http.NewServeMux()
	mux.HandleFunc("/auth", s.adminAuth)
	mux.HandleFunc("/appeal", s.appealHandler)
	mux.HandleFunc("/card/edit", s.cardEdit)
	mux.HandleFunc("/card/api/", s.cardAPI)
	mux.HandleFunc("/card/media/", s.cardMedia)
	mux.HandleFunc("/card/", s.cardPublic)
	mux.HandleFunc("/botfather/", s.botFatherApp)
	mux.HandleFunc("/gram/topup", s.gramPage)
	mux.HandleFunc("/gram/api/", s.gramAPI)
	mux.HandleFunc("/decor/edit", s.decorEdit)
	mux.HandleFunc("/decor/api/", s.decorAPI)
	mux.HandleFunc("/decor/u", s.decorUsers)
	mux.HandleFunc("/decor/f/", s.decorFile)
	mux.HandleFunc("/decor/template.png", s.decorTemplate)
	mux.HandleFunc("/decor/cover", s.coverAPI)
	mux.HandleFunc("/market/api/", s.marketAPI)
	mux.HandleFunc("/market/", s.marketPage)
	mux.HandleFunc("/api/", s.adminAPI)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.adminUser(r); !ok {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("<!doctype html><meta charset=utf-8><meta name=viewport content='width=device-width'><body style='background:#111;color:#ddd;font-family:sans-serif;padding:24px'>Откройте админ-панель из ArcherGram: Настройки → Админ-панель.</body>"))
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(adminHTML)
	})
	// market.archergram.com (and market.* on test servers) is a separate site served by the same process
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isBotAPIPath(r.URL.Path) {
			s.botAPIHTTP(w, r) // Bot API for bots' own programs (any host)
			return
		}
		if strings.HasPrefix(strings.ToLower(r.Host), "market.") {
			if strings.HasPrefix(r.URL.Path, "/botfather/") {
				s.botFatherApp(w, r) // BotFather's mini app
				return
			}
			if strings.HasPrefix(r.URL.Path, "/api/") {
				r.URL.Path = "/market" + r.URL.Path
				s.marketAPI(w, r)
				return
			}
			s.marketPage(w, r)
			return
		}
		mux.ServeHTTP(w, r)
	})
	srv := &http.Server{Addr: adminAddr, Handler: handler, ReadTimeout: 120 * time.Second, WriteTimeout: 90 * time.Second} // getUpdates long polling, uploads
	go func() {
		if err := srv.ListenAndServe(); err != nil {
			logx.Errorf("admin panel: %v", err)
		}
	}()
}

func (s *Service) adminUser(r *http.Request) (int64, bool) {
	tok := r.URL.Query().Get("t") // the native admin screen of the app signs requests with its token
	if tok == "" {
		c, err := r.Cookie(adminCookie)
		if err != nil {
			return 0, false
		}
		tok = c.Value
	}
	uid, ok := adminVerify(tok)
	if !ok || !s.isOwner(r.Context(), uid) {
		return 0, false
	}
	return uid, true
}

func (s *Service) adminAuth(w http.ResponseWriter, r *http.Request) {
	uid, ok := adminVerify(r.URL.Query().Get("t"))
	if !ok || !s.isOwner(r.Context(), uid) {
		http.Error(w, "link expired", http.StatusUnauthorized)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: adminCookie, Value: adminSign(uid, time.Now().Add(12*time.Hour).Unix()), Path: "/",
		HttpOnly: true, Secure: strings.HasPrefix(adminBaseURL, "https:"), SameSite: http.SameSiteLaxMode, MaxAge: 12 * 3600,
	})
	http.Redirect(w, r, "/", http.StatusFound)
}

type adminUserRow struct {
	Id          int64  `db:"id" json:"id"`
	FirstName   string `db:"first_name" json:"first_name"`
	LastName    string `db:"last_name" json:"last_name"`
	Username    string `db:"username" json:"username"`
	Phone       string `db:"phone" json:"phone"`
	Verified    bool   `db:"verified" json:"verified"`
	Premium     bool   `db:"premium" json:"premium"`
	Deleted     bool   `db:"deleted" json:"deleted"`
	Stars       int64  `db:"stars" json:"stars"`
	TonNanos    int64  `db:"ton_nanos" json:"ton_nanos"`
	RatingBonus int64  `db:"rating_bonus" json:"rating_bonus"`
	BadgeIcon   int64  `db:"badge_icon" json:"badge_icon"`
	BadgeText   string `db:"badge_text" json:"badge_text"`
	OwnerPhone  bool   `db:"owner_phone" json:"owner_phone"`
	Excluded    bool   `db:"excluded" json:"excluded"`
	Spent       int64  `db:"spent" json:"spent"`
	Gifts       int64  `db:"gifts" json:"gifts"`
	FrozenUntil int64  `db:"frozen_until" json:"frozen_until"`
	Banned      bool   `db:"banned" json:"banned"`
}

const adminUserSelect = `select u.id, u.first_name, u.last_name, u.username, u.phone, u.verified, u.premium, u.deleted,
 coalesce(b.balance, 0) stars, coalesce(b.ton_nanos, 0) ton_nanos, coalesce(e.rating_bonus, 0) rating_bonus,
 coalesce(g.icon, 0) badge_icon, coalesce(g.text, '') badge_text,
 exists(select 1 from archer_owner_phones p where p.phone = u.phone) owner_phone,
 exists(select 1 from archer_owner_excluded x where x.phone = u.phone) excluded,
 coalesce((select -sum(amount) from archer_stars_tx t where t.user_id = u.id and t.ton = 0 and t.kind in ('gift','upgrade') and t.amount < 0), 0) spent,
 (select count(*) from archer_saved_gifts s where s.owner_id = u.id) gifts,
 coalesce((select f.until_date from archer_frozen f where f.user_id = u.id and f.until_date > unix_timestamp()), 0) frozen_until,
 exists(select 1 from archer_bans bn where bn.user_id = u.id) banned
 from users u
 left join archer_stars_balance b on b.user_id = u.id
 left join archer_user_extra e on e.user_id = u.id
 left join archer_user_badge g on g.user_id = u.id`

func writeJSON(w http.ResponseWriter, v interface{}) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Service) adminAPI(w http.ResponseWriter, r *http.Request) {
	adminId, ok := s.adminUser(r)
	if !ok {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}
	ctx := r.Context()
	path := strings.TrimPrefix(r.URL.Path, "/api/")
	switch {
	case path == "me" && r.Method == http.MethodGet:
		var u adminUserRow
		_ = s.db().QueryRowPartial(ctx, &u, adminUserSelect+" where u.id = ? limit 1", adminId)
		writeJSON(w, map[string]interface{}{"me": u, "badges": s.ensureBadges(ctx), "levels": adminLevels})
	case path == "stats" && r.Method == http.MethodGet:
		var st struct {
			Users   int64 `db:"users" json:"users"`
			Deleted int64 `db:"deleted" json:"deleted"`
			Gifts   int64 `db:"gifts" json:"gifts"`
			Unique  int64 `db:"uniq" json:"unique"`
			Online  int64 `db:"online" json:"online"`
		}
		_ = s.db().QueryRowPartial(ctx, &st, `select (select count(*) from users where id <> 777000 and deleted = 0) users,
 (select count(*) from users where deleted = 1) deleted, (select count(*) from archer_saved_gifts) gifts,
 (select count(*) from archer_unique_gifts) uniq, 0 online`)
		writeJSON(w, st)
	case path == "users" && r.Method == http.MethodGet:
		q := strings.TrimSpace(r.URL.Query().Get("q"))
		var rows []adminUserRow
		where := " where u.id <> 777000"
		args := []interface{}{}
		if q != "" {
			like := "%" + strings.TrimPrefix(q, "@") + "%"
			where += " and (u.phone like ? or u.username like ? or u.first_name like ? or u.last_name like ? or u.id = ?)"
			id, _ := strconv.ParseInt(q, 10, 64)
			args = append(args, "%"+strings.TrimPrefix(q, "+")+"%", like, like, like, id)
		}
		_ = s.db().QueryRowsPartial(ctx, &rows, adminUserSelect+where+" order by u.id desc limit 200", args...)
		if rows == nil {
			rows = []adminUserRow{}
		}
		writeJSON(w, rows)
	case path == "decor" || strings.HasPrefix(path, "decor/"):
		s.decorAdmin(ctx, w, r, adminId, path)
	case path == "appeals" && r.Method == http.MethodGet:
		writeJSON(w, s.listAppeals(ctx))
	case strings.HasPrefix(path, "appeal/") && r.Method == http.MethodPost:
		parts := strings.Split(strings.TrimPrefix(path, "appeal/"), "/")
		id, _ := strconv.ParseInt(parts[0], 10, 64)
		if len(parts) != 2 || id == 0 {
			http.NotFound(w, r)
			return
		}
		if err := s.decideAppeal(ctx, id, parts[1] == "accept"); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			writeJSON(w, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, s.listAppeals(ctx))
	case path == "service" && r.Method == http.MethodGet:
		var acc struct {
			FirstName string `db:"first_name" json:"first_name"`
			About     string `db:"about" json:"about"`
		}
		_ = s.db().QueryRowPartial(ctx, &acc, "select first_name, about from users where id = ? limit 1", systemUserId)
		type logRow struct {
			Target int64  `db:"target" json:"target"`
			Name   string `db:"name" json:"name"`
			Title  string `db:"title" json:"title"`
			Text   string `db:"text" json:"text"`
			Date   int64  `db:"date" json:"date"`
		}
		var log []logRow
		_ = s.db().QueryRowsPartial(ctx, &log, "select l.target, coalesce(concat(u.first_name, ' ', u.last_name), '') name, l.title, l.text, l.date from archer_service_log l left join users u on u.id = l.target order by l.id desc limit 30")
		if log == nil {
			log = []logRow{}
		}
		writeJSON(w, map[string]interface{}{"account": acc, "log": log})
	case (path == "service" || path == "broadcast") && r.Method == http.MethodPost:
		var body struct {
			FirstName string `json:"first_name"`
			About     string `json:"about"`
			Title     string `json:"title"`
			Text      string `json:"text"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&body)
		if path == "service" {
			if err := s.setServiceProfile(ctx, body.FirstName, body.About); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				writeJSON(w, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, map[string]string{"ok": "1"})
			return
		}
		if strings.TrimSpace(body.Text) == "" || len([]rune(body.Text)) > 4000 {
			w.WriteHeader(http.StatusBadRequest)
			writeJSON(w, map[string]string{"error": "текст от 1 до 4000 символов"})
			return
		}
		n, err := s.broadcast(ctx, adminId, body.Title, body.Text)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			writeJSON(w, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, map[string]int{"recipients": n})
	case strings.HasPrefix(path, "user/") && r.Method == http.MethodPost:
		parts := strings.Split(strings.TrimPrefix(path, "user/"), "/")
		if len(parts) != 2 {
			http.NotFound(w, r)
			return
		}
		uid, err := strconv.ParseInt(parts[0], 10, 64)
		if err != nil || uid == 0 || uid == 777000 {
			http.Error(w, `{"error":"bad user"}`, http.StatusBadRequest)
			return
		}
		var body struct {
			Delta float64 `json:"delta"`
			On    bool    `json:"on"`
			Key   string  `json:"key"`
			Text  string  `json:"text"`
			Value int64   `json:"value"`
			Title string  `json:"title"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&body)
		var err2 error
		if parts[1] == "notify" {
			err2 = s.notifyOne(ctx, adminId, uid, body.Title, body.Text)
		} else {
			err2 = s.adminAction(ctx, adminId, uid, parts[1], body.Delta, body.On, body.Key, body.Text, body.Value)
		}
		if err := err2; err != nil {
			w.WriteHeader(http.StatusBadRequest)
			writeJSON(w, map[string]string{"error": err.Error()})
			return
		}
		var u adminUserRow
		_ = s.db().QueryRowPartial(ctx, &u, adminUserSelect+" where u.id = ? limit 1", uid)
		writeJSON(w, u)
	default:
		http.NotFound(w, r)
	}
}

// same table as ArcherRatingLevels (bff/users): levels 1..10, then +1 000 000 stars per level up to 100
var adminLevels = func() []int64 {
	l := []int64{0, 1, 3000, 12000, 30000, 70000, 150000, 300000, 600000, 1000000, 2000000}
	for len(l) <= 100 {
		l = append(l, l[len(l)-1]+1000000)
	}
	return l
}()

// flushUser - re-reads the user record into the cache (the user service drops the cached copy on any update)
func (s *Service) flushUser(ctx context.Context, uid int64) {
	var v struct {
		Verified bool `db:"verified"`
	}
	if err := s.db().QueryRowPartial(ctx, &v, "select verified from users where id = ? limit 1", uid); err == nil {
		_, _ = s.svcCtx.Dao.UserClient.UserUpdateVerified(ctx, &userpb.TLUserUpdateVerified{UserId: uid, Verified: mtproto.ToBool(v.Verified)})
	}
}

func (s *Service) adminAction(ctx context.Context, adminId, uid int64, action string, delta float64, on bool, key, text string, value int64) error {
	logx.Infof("admin %d: %s user %d delta=%v on=%v key=%s value=%d", adminId, action, uid, delta, on, key, value)
	switch action {
	case "stars":
		d := int64(math.Round(delta))
		if d == 0 || d > 1e9 || d < -1e9 {
			return fmt.Errorf("неверное количество")
		}
		if _, err := s.db().Exec(ctx, "insert into archer_stars_balance(user_id, balance) values (?, greatest(?, 0)) on duplicate key update balance = greatest(balance + ?, 0)", uid, d, d); err != nil {
			return err
		}
		title := "Начисление от ArcherGram"
		if d < 0 {
			title = "Списание ArcherGram"
		}
		s.logTx(ctx, uid, 0, d, false, "admin", title, 0)
	case "ton":
		n := int64(math.Round(delta * 1e9))
		if n == 0 || delta > 1e6 || delta < -1e6 {
			return fmt.Errorf("неверное количество")
		}
		if _, err := s.db().Exec(ctx, "insert into archer_stars_balance(user_id, balance, ton_nanos) values (?, 0, greatest(?, 0)) on duplicate key update ton_nanos = greatest(ton_nanos + ?, 0)", uid, n, n); err != nil {
			return err
		}
		title := "Начисление GRAM от ArcherGram"
		if n < 0 {
			title = "Списание GRAM"
		}
		s.logTx(ctx, uid, 0, n, true, "admin", title, 0)
	case "badge":
		if key == "" {
			_, err := s.db().Exec(ctx, "delete from archer_user_badge where user_id = ?", uid)
			archerbadge.Refresh(s.db())
			return err
		}
		var icon int64
		for _, b := range s.ensureBadges(ctx) {
			if b.Key == key {
				icon = b.DocId
			}
		}
		if icon == 0 {
			return fmt.Errorf("нет такого значка")
		}
		if text == "" {
			text = "Аккаунт верифицирован ArcherGram"
		}
		if len([]rune(text)) > 70 {
			text = string([]rune(text)[:70])
		}
		_, err := s.db().Exec(ctx, "replace into archer_user_badge(user_id, icon, text, badge_key) values (?, ?, ?, ?)", uid, icon, text, key)
		archerbadge.Refresh(s.db())
		return err
	case "verified":
		_, err := s.svcCtx.Dao.UserClient.UserUpdateVerified(ctx, &userpb.TLUserUpdateVerified{UserId: uid, Verified: mtproto.ToBool(on)})
		return err
	case "premium":
		if !on {
			_, err := s.svcCtx.Dao.UserClient.UserUpdatePremium(ctx, &userpb.TLUserUpdatePremium{UserId: uid, Premium: mtproto.BoolFalse})
			return err
		}
		months := int32(value)
		if months <= 0 {
			months = 1200
		}
		_, _ = s.svcCtx.Dao.UserClient.UserUpdatePremium(ctx, &userpb.TLUserUpdatePremium{UserId: uid, Premium: mtproto.BoolFalse})
		_, err := s.svcCtx.Dao.UserClient.UserUpdatePremium(ctx, &userpb.TLUserUpdatePremium{UserId: uid, Premium: mtproto.BoolTrue, Months: wrapperspb.Int32(months)})
		return err
	case "rating":
		if value < 0 || value > 1e10 {
			return fmt.Errorf("неверный рейтинг")
		}
		_, err := s.db().Exec(ctx, "insert into archer_user_extra(user_id, rating_bonus) values (?, ?) on duplicate key update rating_bonus = values(rating_bonus)", uid, value)
		return err
	case "owner":
		if uid == adminId && !on {
			return fmt.Errorf("нельзя забрать права у себя")
		}
		var p struct {
			Phone string `db:"phone"`
		}
		if err := s.db().QueryRowPartial(ctx, &p, "select phone from users where id = ? limit 1", uid); err != nil || p.Phone == "" {
			return fmt.Errorf("нет номера")
		}
		if on {
			_, _ = s.db().Exec(ctx, "delete from archer_owner_excluded where phone = ?", p.Phone)
			_, err := s.db().Exec(ctx, "insert ignore into archer_owner_phones(phone, created) values (?, ?)", p.Phone, time.Now().Unix())
			return err
		}
		_, err := s.db().Exec(ctx, "insert ignore into archer_owner_excluded(phone, created) values (?, ?)", p.Phone, time.Now().Unix())
		return err
	case "delete":
		if uid == adminId || s.isOwner(ctx, uid) {
			return fmt.Errorf("нельзя удалить аккаунт владельца")
		}
		return s.banUser(ctx, adminId, uid, text)
	case "restore":
		return s.unbanUser(ctx, uid)
	case "freeze":
		if on && (uid == adminId || s.isOwner(ctx, uid)) {
			return fmt.Errorf("нельзя заморозить аккаунт владельца")
		}
		return s.freezeUser(ctx, uid, on, value)
	default:
		return fmt.Errorf("неизвестное действие")
	}
	return nil
}
