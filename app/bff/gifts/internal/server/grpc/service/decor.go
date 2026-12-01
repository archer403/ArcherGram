package service

// Avatar decorations (frames drawn over the round avatar, like Discord's).
//
//   GET  /decor/edit?t=<token>      the catalogue inside the app (signed link from help.getAppConfig "archergram_decor_url")
//   GET  /decor/api/state           catalogue, what I own, what I wear, my submissions, upload price and quotes
//   POST /decor/api/buy             {id}            buy a paid frame for Stars (kept forever)
//   POST /decor/api/apply           {id}            wear a frame (0 = none)
//   POST /decor/api/upload          multipart file  my own frame: checked, stored, waits for payment
//   POST /decor/api/pay             {id, method}    pay the moderation fee: stars | gram | rub (Platega)
//   GET  /decor/u?ids=1,2,3         public: what every user wears (the app draws it everywhere)
//   GET  /decor/f/<file id>.<ext>   public: the image files
//   GET  /decor/template.png        the 512x512 template with the transparent avatar circle
// Admin (the existing admin panel, owner only): /api/decor/* in admin.go's adminAPI.
//
// A frame is a 512x512 RGBA image; the avatar takes the middle 80% (a 410 px circle), which must stay transparent.

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"image/png"
	"io"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zeromicro/go-zero/core/logx"
	"golang.org/x/image/webp"
)

//go:embed decor_app.html
var decorAppHTML []byte

const (
	decorCookie      = "ag_decor"
	decorStaticMax   = 2 << 20 // 2 MB
	decorTgsMax      = 256 << 10 // an animated TGS frame
	decorAvatarShare = 0.80    // the avatar's diameter as a share of the frame
)

var (
	decorOnce   sync.Once
	decorCats   = []string{"free", "premium", "neon", "royal", "gaming", "anime", "nature", "exclusive"}
	decorSlugRe = regexp.MustCompile(`^[a-z0-9_-]{2,40}$`)
)

type decorDO struct {
	Id          int64  `db:"id" json:"id,string"`
	Slug        string `db:"slug" json:"slug"`
	Name        string `db:"name" json:"name"`
	Description string `db:"description" json:"description"`
	Category    string `db:"category" json:"category"`
	Access      string `db:"access" json:"access"` // free | paid | premium | private
	PriceStars  int64  `db:"price_stars" json:"price_stars"`
	StaticFile  int64  `db:"static_file" json:"static_file,string"`
	AnimFile    int64  `db:"anim_file" json:"anim_file,string"`
	OwnerId     int64  `db:"owner_id" json:"owner_id,string"`
	Author      string `db:"author" json:"author"`
	License     string `db:"license" json:"license"`
	SourceUrl   string `db:"source_url" json:"source_url"`
	Published   bool   `db:"published" json:"published"`
	Sort        int32  `db:"sort" json:"sort"`
	Created     int64  `db:"created" json:"created"`
	Share       float64 `db:"avatar_share" json:"share"`
}

const decorCols = "id, slug, name, description, category, access, price_stars, static_file, anim_file, owner_id, author, license, source_url, published, sort, created, avatar_share"

type decorSubDO struct {
	Id         int64   `db:"id" json:"id,string"`
	UserId     int64   `db:"user_id" json:"user_id,string"`
	FileId     int64   `db:"file_id" json:"file_id,string"`
	Name       string  `db:"name" json:"name"`
	Status     string  `db:"status" json:"status"` // awaiting_payment | paying | moderation | approved | rejected | deleted
	Reason     string  `db:"reason" json:"reason"`
	PayMethod  string  `db:"pay_method" json:"pay_method"`
	PayAmount  float64 `db:"pay_amount" json:"pay_amount"`
	PayCur     string  `db:"pay_currency" json:"pay_currency"`
	RateInfo   string  `db:"rate_info" json:"rate_info"`
	PayRef     string  `db:"pay_ref" json:"pay_ref"`
	DecorId    int64   `db:"decor_id" json:"decor_id,string"`
	Created    int64   `db:"created" json:"created"`
	PaidAt     int64   `db:"paid_at" json:"paid_at"`
	DecidedAt  int64   `db:"decided_at" json:"decided_at"`
	DecidedBy  int64   `db:"decided_by" json:"decided_by,string"`
	PublishReq bool    `db:"publish_req" json:"publish_req"`
}

const decorSubCols = "id, user_id, file_id, name, status, reason, pay_method, pay_amount, pay_currency, rate_info, pay_ref, decor_id, created, paid_at, decided_at, decided_by, publish_req"

func (s *Service) decorInit() {
	decorOnce.Do(func() {
		ctx := context.Background()
		stmts := []string{
			`create table if not exists archer_decor_file(id bigint auto_increment primary key, mime varchar(32) not null, data mediumblob not null,
				sha256 char(64) not null, size int not null, w int not null, h int not null, frames int not null default 1, created bigint not null, key(sha256))`,
			`create table if not exists archer_decor(id bigint auto_increment primary key, slug varchar(64) not null, name varchar(64) not null,
				description varchar(255) not null default '', category varchar(16) not null default 'free', access varchar(12) not null default 'free',
				price_stars bigint not null default 0, static_file bigint not null, anim_file bigint not null default 0, owner_id bigint not null default 0,
				author varchar(128) not null default '', license varchar(128) not null default '', source_url varchar(255) not null default '',
				published tinyint not null default 1, deleted tinyint not null default 0, sort int not null default 0, created bigint not null,
				avatar_share double not null default 0.8, unique key(slug), key(owner_id)) default charset=utf8mb4`,
			`create table if not exists archer_decor_owned(user_id bigint not null, decor_id bigint not null, source varchar(16) not null,
				price bigint not null default 0, currency varchar(8) not null default '', created bigint not null, primary key(user_id, decor_id))`,
			`create table if not exists archer_decor_selected(user_id bigint primary key, decor_id bigint not null, updated bigint not null)`,
			`create table if not exists archer_decor_submissions(id bigint auto_increment primary key, user_id bigint not null, file_id bigint not null,
				name varchar(64) not null default '', status varchar(20) not null, reason varchar(255) not null default '', pay_method varchar(8) not null default '',
				pay_amount double not null default 0, pay_currency varchar(8) not null default '', rate_info varchar(255) not null default '',
				pay_ref varchar(64) not null default '', decor_id bigint not null default 0, created bigint not null, paid_at bigint not null default 0,
				decided_at bigint not null default 0, decided_by bigint not null default 0, publish_req tinyint not null default 0,
				key(user_id), key(status)) default charset=utf8mb4`,
			`create table if not exists archer_decor_admin_log(id bigint auto_increment primary key, admin_id bigint not null, action varchar(32) not null,
				target varchar(64) not null default '', details varchar(512) not null default '', created bigint not null, key(created)) default charset=utf8mb4`,
		}
		for _, q := range stmts {
			if _, err := s.db().Exec(ctx, q); err != nil {
				logx.Errorf("decor init: %v", err)
			}
		}
		// Platega payments carry what they pay for (Stars top-up or a decoration's moderation)
		_, _ = s.db().Exec(ctx, "alter table archer_decor add column avatar_share double not null default 0.8")
		_, _ = s.db().Exec(ctx, "alter table archer_platega_tx add column purpose varchar(16) not null default 'stars'")
		_, _ = s.db().Exec(ctx, "alter table archer_platega_tx add column ref bigint not null default 0")
		s.decorSeed(ctx)
	})
}

// ---------------------------------------------------------------- settings (admin can change them)

func (s *Service) kvGet(ctx context.Context, k, def string) string {
	var r struct {
		V string `db:"v"`
	}
	if err := s.db().QueryRowPartial(ctx, &r, "select v from archer_kv where k = ? limit 1", k); err == nil && r.V != "" {
		return r.V
	}
	return def
}

func (s *Service) kvSet(ctx context.Context, k, v string) {
	_, _ = s.db().Exec(ctx, "insert into archer_kv(k, v) values (?, ?) on duplicate key update v = values(v)", k, v)
}

func (s *Service) decorUploadRub(ctx context.Context) float64 {
	v, err := strconv.ParseFloat(s.kvGet(ctx, "decor_upload_rub", "500"), 64)
	if err != nil || v <= 0 {
		return 500
	}
	return v
}

func (s *Service) decorMethods(ctx context.Context) map[string]bool {
	out := map[string]bool{}
	for _, m := range strings.Split(s.kvGet(ctx, "decor_methods", "rub,stars,gram"), ",") {
		out[strings.TrimSpace(m)] = true
	}
	return out
}

func (s *Service) decorRefundPolicy(ctx context.Context) string {
	return s.kvGet(ctx, "decor_refund_policy", "Плата берётся за проверку рамки модератором. Если рамку отклонят, оплата не возвращается.")
}

// ---------------------------------------------------------------- rates (never made up: no fresh rate = method off)

type decorRate struct {
	ok       bool
	perUnit  float64 // rubles for 1 Star / 1 TON
	source   string
	computed int64
}

var (
	tonRateMu  sync.Mutex
	tonRateVal decorRate
)

// Stars: the Stars price list the app sells Stars at (Platega, plategaPrices): the price of the 100 Stars pack
func starsRubRate() decorRate {
	for _, p := range plategaPrices {
		if p.stars == 100 {
			return decorRate{ok: true, perUnit: float64(p.kopecks) / 100 / 100, source: "прайс-лист звёзд ArcherGram: 100 ★ = " + rubText(float64(p.kopecks)/100), computed: time.Now().Unix()}
		}
	}
	return decorRate{}
}

// TON: TON/USD from fragment.com (the same figure Fragment shows) x USD/RUB from the Bank of Russia, cached 10 minutes
func (s *Service) tonRubRate(ctx context.Context) decorRate {
	tonRateMu.Lock()
	defer tonRateMu.Unlock()
	if tonRateVal.ok && time.Since(time.Unix(tonRateVal.computed, 0)) < 10*time.Minute {
		return tonRateVal
	}
	cli := &http.Client{Timeout: 15 * time.Second}
	get := func(u string) string {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; ArcherGram)")
		resp, err := cli.Do(req)
		if err != nil {
			return ""
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if resp.StatusCode != 200 {
			return ""
		}
		return string(b)
	}
	usdTon := 0.0
	if m := regexp.MustCompile(`"tonRate":([0-9.]+)`).FindStringSubmatch(get("https://fragment.com/gifts")); len(m) == 2 {
		usdTon, _ = strconv.ParseFloat(m[1], 64)
	}
	rubUsd := 0.0
	if m := regexp.MustCompile(`<CharCode>USD</CharCode>.*?<VunitRate>([0-9,]+)</VunitRate>`).FindStringSubmatch(strings.ReplaceAll(get("https://www.cbr.ru/scripts/XML_daily.asp"), "\n", "")); len(m) == 2 {
		rubUsd, _ = strconv.ParseFloat(strings.Replace(m[1], ",", ".", 1), 64)
	}
	if usdTon <= 0 || rubUsd <= 0 {
		if tonRateVal.ok && time.Since(time.Unix(tonRateVal.computed, 0)) < time.Hour {
			return tonRateVal // a rate up to an hour old is still shown with its time
		}
		return decorRate{}
	}
	tonRateVal = decorRate{ok: true, perUnit: usdTon * rubUsd, computed: time.Now().Unix(),
		source: fmt.Sprintf("TON/USD %.4f (fragment.com) × USD/RUB %.4f (Банк России)", usdTon, rubUsd)}
	return tonRateVal
}

func rubText(v float64) string {
	return strings.Replace(strconv.FormatFloat(v, 'f', 2, 64), ".", ",", 1) + " ₽"
}

type decorQuote struct {
	Method   string  `json:"method"`
	Enabled  bool    `json:"enabled"`
	Amount   float64 `json:"amount"`
	Currency string  `json:"currency"`
	Rate     string  `json:"rate"`
	Computed int64   `json:"computed"`
	Note     string  `json:"note,omitempty"`
}

func (s *Service) decorQuotes(ctx context.Context) []decorQuote {
	rub := s.decorUploadRub(ctx)
	methods := s.decorMethods(ctx)
	out := []decorQuote{}
	now := time.Now().Unix()
	q := decorQuote{Method: "rub", Enabled: methods["rub"] && plategaConfig().merchant != "", Amount: rub, Currency: "RUB", Rate: "оплата в рублях по СБП (Platega)", Computed: now,
		Note: "Платёжная система может добавить свою комиссию — итог показан на странице оплаты."}
	out = append(out, q)
	sr := starsRubRate()
	q = decorQuote{Method: "stars", Enabled: methods["stars"] && sr.ok, Currency: "STARS"}
	if sr.ok {
		q.Amount, q.Rate, q.Computed = math.Ceil(rub/sr.perUnit), sr.source, sr.computed
	}
	out = append(out, q)
	tr := s.tonRubRate(ctx)
	q = decorQuote{Method: "gram", Enabled: methods["gram"] && tr.ok, Currency: "GRAM"}
	if tr.ok {
		q.Amount, q.Rate, q.Computed = math.Ceil(rub/tr.perUnit*100)/100, tr.source+" · 1 GRAM = 1 TON", tr.computed
	} else {
		q.Note = "Курс TON сейчас недоступен — способ временно отключён."
	}
	out = append(out, q)
	return out
}

// ---------------------------------------------------------------- files

func (s *Service) decorSaveFile(ctx context.Context, data []byte, mime string, w, h, frames int) (int64, error) {
	sum := sha256.Sum256(data)
	hs := hex.EncodeToString(sum[:])
	var ex struct {
		Id int64 `db:"id"`
	}
	if err := s.db().QueryRowPartial(ctx, &ex, "select id from archer_decor_file where sha256 = ? limit 1", hs); err == nil && ex.Id != 0 {
		return ex.Id, nil
	}
	res, err := s.db().Exec(ctx, "insert into archer_decor_file(mime, data, sha256, size, w, h, frames, created) values (?, ?, ?, ?, ?, ?, ?, ?)",
		mime, data, hs, len(data), w, h, frames, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// decorFile - GET /decor/f/<id>.<ext> (public, cached for a long time: a file never changes)
func (s *Service) decorFile(w http.ResponseWriter, r *http.Request) {
	s.decorInit()
	name := strings.TrimPrefix(r.URL.Path, "/decor/f/")
	if i := strings.IndexByte(name, '.'); i > 0 {
		name = name[:i]
	}
	id, _ := strconv.ParseInt(name, 10, 64)
	var f struct {
		Mime string `db:"mime"`
		Data []byte `db:"data"`
		Sha  string `db:"sha256"`
	}
	if id == 0 || s.db().QueryRowPartial(r.Context(), &f, "select mime, data, sha256 from archer_decor_file where id = ? limit 1", id) != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", f.Mime)
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	w.Header().Set("ETag", `"`+f.Sha+`"`)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	_, _ = w.Write(f.Data)
}

func decorFileURL(id int64, mime string) string {
	ext := "png"
	switch mime {
	case "image/webp":
		ext = "webp"
	case "image/gif":
		ext = "gif"
	}
	if mime == "application/x-tgsticker" {
		ext = "tgs"
	}
	return fmt.Sprintf("%s/decor/f/%d.%s", adminBaseURL, id, ext)
}

func (s *Service) fileMime(ctx context.Context, id int64) string {
	var f struct {
		M string `db:"mime"`
	}
	_ = s.db().QueryRowPartial(ctx, &f, "select mime from archer_decor_file where id = ? limit 1", id)
	return f.M
}

// decorCheckImage - only real PNG / WebP / GIF files, square 256..1024, transparent avatar circle; never SVG or anything else
func decorCheckImage(data []byte, animatedAllowed bool, share float64) (mime string, w, h, frames int, err error) {
	if share <= 0 {
		share = decorAvatarShare
	}
	var img image.Image
	frames = 1
	// an animated Telegram sticker (TGS = gzipped Lottie): 512x512, at most 5 s, at most 256 KB
	if len(data) > 2 && data[0] == 0x1f && data[1] == 0x8b {
		if len(data) > decorTgsMax {
			return "", 0, 0, 0, fmt.Errorf("TGS-рамка больше 256 КБ")
		}
		zr, zerr := gzip.NewReader(bytes.NewReader(data))
		if zerr != nil {
			return "", 0, 0, 0, fmt.Errorf("файл TGS повреждён")
		}
		raw, _ := io.ReadAll(io.LimitReader(zr, 4<<20))
		var lt struct {
			W  int     `json:"w"`
			H  int     `json:"h"`
			Fr float64 `json:"fr"`
			Ip float64 `json:"ip"`
			Op float64 `json:"op"`
		}
		if json.Unmarshal(raw, &lt) != nil || lt.Fr <= 0 {
			return "", 0, 0, 0, fmt.Errorf("файл TGS повреждён")
		}
		if lt.W != 512 || lt.H != 512 {
			return "", 0, 0, 0, fmt.Errorf("TGS-рамка должна быть 512×512")
		}
		if (lt.Op-lt.Ip)/lt.Fr > 5.01 {
			return "", 0, 0, 0, fmt.Errorf("анимация TGS — не длиннее 5 секунд")
		}
		return "application/x-tgsticker", 512, 512, int(lt.Op - lt.Ip), nil
	}
	switch {
	case len(data) > 8 && bytes.Equal(data[:8], []byte("\x89PNG\r\n\x1a\n")):
		mime = "image/png"
		if bytes.Contains(data[:min(len(data), 4096)], []byte("acTL")) && !animatedAllowed {
			return "", 0, 0, 0, fmt.Errorf("анимированный PNG пока не поддерживается — загрузите статичный PNG")
		}
		img, err = png.Decode(bytes.NewReader(data))
	case len(data) > 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		mime = "image/webp"
		if bytes.Contains(data[:min(len(data), 64)], []byte("ANIM")) || bytes.Contains(data[:min(len(data), 4096)], []byte("ANMF")) {
			if !animatedAllowed {
				return "", 0, 0, 0, fmt.Errorf("анимированный WebP пока не поддерживается — загрузите статичный PNG или WebP")
			}
			// animated WebP (the catalogue preview of a frame whose static PNG is checked separately): the VP8X canvas
			if len(data) < 30 || string(data[12:16]) != "VP8X" {
				return "", 0, 0, 0, fmt.Errorf("повреждённый анимированный WebP")
			}
			h = 1 + (int(data[27]) | int(data[28])<<8 | int(data[29])<<16)
			w = 1 + (int(data[24]) | int(data[25])<<8 | int(data[26])<<16)
			frames = bytes.Count(data, []byte("ANMF"))
			if w != h || w < 256 || w > 1024 || frames < 1 || frames > 120 {
				return "", 0, 0, 0, fmt.Errorf("анимация: нужен квадрат 256–1024 px и не больше 120 кадров")
			}
			return mime, w, h, frames, nil
		}
		img, err = webp.Decode(bytes.NewReader(data))
	case len(data) > 6 && (string(data[:6]) == "GIF89a" || string(data[:6]) == "GIF87a"):
		if !animatedAllowed {
			return "", 0, 0, 0, fmt.Errorf("GIF пока не поддерживается — загрузите статичный PNG")
		}
		mime = "image/gif"
		var g *gif.GIF
		g, err = gif.DecodeAll(bytes.NewReader(data))
		if err == nil {
			frames = len(g.Image)
			img = g.Image[0]
		}
	default:
		return "", 0, 0, 0, fmt.Errorf("нужен файл PNG (SVG, JPEG и другие форматы не принимаются)")
	}
	if err != nil || img == nil {
		return "", 0, 0, 0, fmt.Errorf("файл повреждён или это не изображение")
	}
	b := img.Bounds()
	w, h = b.Dx(), b.Dy()
	if w != h {
		return "", 0, 0, 0, fmt.Errorf("изображение должно быть квадратным (1:1), сейчас %d×%d", w, h)
	}
	if w < 256 || w > 1024 {
		return "", 0, 0, 0, fmt.Errorf("размер должен быть от 256×256 до 1024×1024 (рекомендуем 512×512), сейчас %d×%d", w, h)
	}
	// the face area (the middle 85% of the avatar circle) must stay transparent: at most 6% of it may be covered
	r := float64(w) * share / 2 * 0.85
	cx, cy := float64(b.Min.X)+float64(w)/2, float64(b.Min.Y)+float64(h)/2
	total, opaque := 0, 0
	for y := b.Min.Y; y < b.Max.Y; y += 2 {
		for x := b.Min.X; x < b.Max.X; x += 2 {
			dx, dy := float64(x)+0.5-cx, float64(y)+0.5-cy
			if dx*dx+dy*dy < r*r {
				total++
				_, _, _, a := img.At(x, y).RGBA()
				if a > 0x3000 {
					opaque++
				}
			}
		}
	}
	if total > 0 && float64(opaque)/float64(total) > 0.06 {
		return "", 0, 0, 0, fmt.Errorf("центр рамки должен быть прозрачным: сейчас закрыто %.0f%% области аватара (допускается до 6%%)", 100*float64(opaque)/float64(total))
	}
	return mime, w, h, frames, nil
}

// decorTemplate - GET /decor/template.png: 512x512, transparent, the avatar circle outlined, the frame zone tinted
func (s *Service) decorTemplate(w http.ResponseWriter, r *http.Request) {
	const S = 512
	img := image.NewNRGBA(image.Rect(0, 0, S, S))
	draw.Draw(img, img.Bounds(), image.Transparent, image.Point{}, draw.Src)
	c := float64(S) / 2
	inner := float64(S) * decorAvatarShare / 2
	for y := 0; y < S; y++ {
		for x := 0; x < S; x++ {
			d := math.Hypot(float64(x)+0.5-c, float64(y)+0.5-c)
			switch {
			case math.Abs(d-inner) < 1.2: // the avatar's edge
				img.SetNRGBA(x, y, color.NRGBA{0x33, 0x90, 0xec, 0xff})
			case d > inner && d <= c: // where the decoration goes
				img.SetNRGBA(x, y, color.NRGBA{0x33, 0x90, 0xec, 0x22})
			}
		}
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Content-Disposition", `attachment; filename="archergram-frame-template-512.png"`)
	_ = png.Encode(w, img)
}

// ---------------------------------------------------------------- access

func (s *Service) premiumActive(ctx context.Context, uid int64) bool {
	var r struct {
		P bool  `db:"premium"`
		E int64 `db:"premium_expire_date"`
	}
	if err := s.db().QueryRowPartial(ctx, &r, "select premium, premium_expire_date from users where id = ? limit 1", uid); err != nil {
		return false
	}
	return r.P && (r.E == 0 || r.E > time.Now().Unix())
}

func (s *Service) decorLoad(ctx context.Context, id int64) *decorDO {
	var d decorDO
	if err := s.db().QueryRowPartial(ctx, &d, "select "+decorCols+" from archer_decor where id = ? and deleted = 0 limit 1", id); err != nil || d.Id == 0 {
		return nil
	}
	return &d
}

func (s *Service) decorOwns(ctx context.Context, uid, id int64) bool {
	var r struct {
		N int `db:"n"`
	}
	_ = s.db().QueryRowPartial(ctx, &r, "select count(*) n from archer_decor_owned where user_id = ? and decor_id = ?", uid, id)
	return r.N > 0
}

// decorCanWear - checked on every apply and on every read of what a user wears
func (s *Service) decorCanWear(ctx context.Context, uid int64, d *decorDO, premium bool) (bool, string) {
	switch d.Access {
	case "free":
		return true, ""
	case "paid":
		if s.decorOwns(ctx, uid, d.Id) {
			return true, ""
		}
		return false, "Сначала купите эту рамку"
	case "premium":
		if premium {
			return true, ""
		}
		return false, "Рамка доступна только с ArcherGram Premium"
	case "private":
		if d.OwnerId == uid || s.decorOwns(ctx, uid, d.Id) {
			return true, ""
		}
	}
	return false, "Рамка недоступна"
}

// ---------------------------------------------------------------- public: what users wear

// decorUsers - GET /decor/u?ids=1,2,3 -> {"1":{"id":"5","url":"...png"}, ...}; only frames the user may wear right now
func (s *Service) decorUsers(w http.ResponseWriter, r *http.Request) {
	s.decorInit()
	ctx := r.Context()
	out := map[string]interface{}{}
	ids := []string{}
	for _, p := range strings.Split(r.URL.Query().Get("ids"), ",") {
		if id, err := strconv.ParseInt(strings.TrimSpace(p), 10, 64); err == nil && id > 0 && len(ids) < 200 {
			ids = append(ids, strconv.FormatInt(id, 10))
		}
	}
	if len(ids) > 0 {
		var rows []struct {
			U int64 `db:"user_id"`
			D int64 `db:"decor_id"`
		}
		_ = s.db().QueryRowsPartial(ctx, &rows, "select user_id, decor_id from archer_decor_selected where decor_id <> 0 and user_id in ("+strings.Join(ids, ",")+")")
		for _, row := range rows {
			d := s.decorLoad(ctx, row.D)
			if d == nil {
				continue
			}
			if ok, _ := s.decorCanWear(ctx, row.U, d, d.Access == "premium" && s.premiumActive(ctx, row.U)); !ok {
				continue // e.g. Premium ended: the frame is not shown until it is renewed
			}
			out[strconv.FormatInt(row.U, 10)] = map[string]interface{}{"id": strconv.FormatInt(d.Id, 10), "url": decorFileURL(d.StaticFile, s.fileMime(ctx, d.StaticFile)), "share": d.Share}
		}
		// ArcherGram: the profile cover (a picture behind the profile header), archer_profile_cover -> archer_decor_file
		_, _ = s.db().Exec(ctx, "create table if not exists archer_profile_cover(user_id bigint not null primary key, file_id bigint not null, updated int not null default 0)")
		var covers []struct {
			U int64 `db:"user_id"`
			F int64 `db:"file_id"`
		}
		_ = s.db().QueryRowsPartial(ctx, &covers, "select user_id, file_id from archer_profile_cover where user_id in ("+strings.Join(ids, ",")+")")
		for _, c := range covers {
			k := strconv.FormatInt(c.U, 10)
			m, _ := out[k].(map[string]interface{})
			if m == nil {
				m = map[string]interface{}{}
				out[k] = m
			}
			m["cover"] = decorFileURL(c.F, s.fileMime(ctx, c.F))
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=60")
	_ = json.NewEncoder(w).Encode(out)
}

// ---------------------------------------------------------------- the catalogue app

func (s *Service) decorUser(r *http.Request) (int64, bool) {
	// the native frames screen of the app sends the token of help.getAppConfig "archergram_decor_url"
	if t := r.URL.Query().Get("t"); t != "" {
		return adminVerify(t)
	}
	c, err := r.Cookie(decorCookie)
	if err != nil {
		return 0, false
	}
	return adminVerify(c.Value)
}

// decorEdit - GET /decor/edit?t=... : the catalogue inside the app
func (s *Service) decorEdit(w http.ResponseWriter, r *http.Request) {
	s.decorInit()
	if t := r.URL.Query().Get("t"); t != "" {
		uid, ok := adminVerify(t)
		if !ok {
			http.Error(w, "Ссылка устарела — откройте «Украшение аватара» в ArcherGram ещё раз", http.StatusUnauthorized)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: decorCookie, Value: adminSign(uid, time.Now().Add(6*time.Hour).Unix()), Path: "/decor/",
			HttpOnly: true, Secure: strings.HasPrefix(adminBaseURL, "https:"), SameSite: http.SameSiteLaxMode, MaxAge: 6 * 3600})
		http.Redirect(w, r, "/decor/edit", http.StatusFound)
		return
	}
	if _, ok := s.decorUser(r); !ok {
		http.Error(w, "Откройте «Украшение аватара» из ArcherGram", http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(decorAppHTML)
}

func decorErr(w http.ResponseWriter, code int, text string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": text})
}

func (s *Service) decorAPI(w http.ResponseWriter, r *http.Request) {
	s.decorInit()
	uid, ok := s.decorUser(r)
	if !ok {
		decorErr(w, 401, "Откройте «Украшение аватара» из ArcherGram")
		return
	}
	ctx := r.Context()
	if s.isFrozen(ctx, uid) {
		decorErr(w, 403, "Аккаунт заморожен")
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/decor/api/")
	var in struct {
		Id     int64  `json:"id,string"`
		Method string `json:"method"`
	}
	if r.Method == http.MethodPost && !strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
		_ = json.NewDecoder(io.LimitReader(r.Body, 8192)).Decode(&in)
	}
	switch {
	case path == "state" && r.Method == http.MethodGet:
		jsonOut(w, 200, s.decorState(ctx, uid))
	case path == "quotes" && r.Method == http.MethodGet:
		jsonOut(w, 200, map[string]interface{}{"quotes": s.decorQuotes(ctx), "refund": s.decorRefundPolicy(ctx)})
	case path == "buy" && r.Method == http.MethodPost:
		if err := s.decorBuy(ctx, uid, in.Id); err != nil {
			decorErr(w, 400, err.Error())
			return
		}
		jsonOut(w, 200, s.decorState(ctx, uid))
	case path == "apply" && r.Method == http.MethodPost:
		if in.Id != 0 {
			d := s.decorLoad(ctx, in.Id)
			if d == nil {
				decorErr(w, 404, "Рамка не найдена")
				return
			}
			if ok, why := s.decorCanWear(ctx, uid, d, s.premiumActive(ctx, uid)); !ok {
				decorErr(w, 403, why)
				return
			}
		}
		_, _ = s.db().Exec(ctx, "insert into archer_decor_selected(user_id, decor_id, updated) values (?, ?, ?) on duplicate key update decor_id = values(decor_id), updated = values(updated)", uid, in.Id, time.Now().Unix())
		jsonOut(w, 200, s.decorState(ctx, uid))
	case path == "upload" && r.Method == http.MethodPost:
		sub, err := s.decorUpload(ctx, uid, r)
		if err != nil {
			decorErr(w, 400, err.Error())
			return
		}
		jsonOut(w, 200, map[string]interface{}{"submission": sub, "quotes": s.decorQuotes(ctx), "refund": s.decorRefundPolicy(ctx)})
	case path == "pay" && r.Method == http.MethodPost:
		res, err := s.decorPay(ctx, uid, in.Id, in.Method)
		if err != nil {
			decorErr(w, 400, err.Error())
			return
		}
		jsonOut(w, 200, res)
	case path == "cancel" && r.Method == http.MethodPost:
		_, _ = s.db().Exec(ctx, "update archer_decor_submissions set status = 'deleted' where id = ? and user_id = ? and status = 'awaiting_payment'", in.Id, uid)
		jsonOut(w, 200, s.decorState(ctx, uid))
	default:
		decorErr(w, 404, "Неизвестный запрос")
	}
}

func (s *Service) isFrozen(ctx context.Context, uid int64) bool {
	var r struct {
		N int `db:"n"`
	}
	_ = s.db().QueryRowPartial(ctx, &r, "select count(*) n from archer_frozen where user_id = ? and until_date > unix_timestamp()", uid)
	return r.N > 0
}

type decorCard struct {
	decorDO
	Static   string `json:"static"`
	Anim     string `json:"anim,omitempty"`
	Owned    bool   `json:"owned"`
	CanWear  bool   `json:"can_wear"`
	Reason   string `json:"reason,omitempty"`
	Selected bool   `json:"selected"`
}

func (s *Service) decorState(ctx context.Context, uid int64) map[string]interface{} {
	premium := s.premiumActive(ctx, uid)
	var list []*decorDO
	_ = s.db().QueryRowsPartial(ctx, &list, "select "+decorCols+" from archer_decor where deleted = 0 and ((access <> 'private' and published = 1) or owner_id = ?) order by sort, id", uid)
	var sel struct {
		D int64 `db:"decor_id"`
	}
	_ = s.db().QueryRowPartial(ctx, &sel, "select decor_id from archer_decor_selected where user_id = ? limit 1", uid)
	cards := []decorCard{}
	for _, d := range list {
		c := decorCard{decorDO: *d, Static: decorFileURL(d.StaticFile, s.fileMime(ctx, d.StaticFile)), Owned: s.decorOwns(ctx, uid, d.Id) || d.OwnerId == uid}
		if d.AnimFile != 0 {
			c.Anim = decorFileURL(d.AnimFile, s.fileMime(ctx, d.AnimFile))
		}
		c.CanWear, c.Reason = s.decorCanWear(ctx, uid, d, premium)
		c.Selected = sel.D == d.Id
		cards = append(cards, c)
	}
	var subs []*decorSubDO
	_ = s.db().QueryRowsPartial(ctx, &subs, "select "+decorSubCols+" from archer_decor_submissions where user_id = ? and status <> 'deleted' order by id desc limit 50", uid)
	subOut := []map[string]interface{}{}
	for _, sb := range subs {
		subOut = append(subOut, map[string]interface{}{"id": strconv.FormatInt(sb.Id, 10), "name": sb.Name, "status": sb.Status, "reason": sb.Reason,
			"image": decorFileURL(sb.FileId, s.fileMime(ctx, sb.FileId)), "created": sb.Created, "pay_currency": sb.PayCur, "pay_amount": sb.PayAmount})
	}
	u := s.bapiUserRow(ctx, uid)
	return map[string]interface{}{
		"items": cards, "selected": strconv.FormatInt(sel.D, 10), "premium": premium, "balance": s.balance(ctx, uid), "gram": s.gramBalance(ctx, uid),
		"submissions": subOut, "upload_rub": s.decorUploadRub(ctx), "refund": s.decorRefundPolicy(ctx), "categories": decorCats,
		"me": map[string]interface{}{"id": strconv.FormatInt(uid, 10), "name": u.First},
		"limits": map[string]interface{}{"formats": []string{"TGS (анимация)", "PNG", "WebP (статичный)"}, "tgs_max_bytes": decorTgsMax, "max_bytes": decorStaticMax, "min": 256, "max": 1024, "recommended": 512, "avatar_share": decorAvatarShare},
	}
}

func (s *Service) gramBalance(ctx context.Context, uid int64) float64 {
	var r struct {
		T int64 `db:"ton_nanos"`
	}
	_ = s.db().QueryRowPartial(ctx, &r, "select ton_nanos from archer_stars_balance where user_id = ? limit 1", uid)
	return float64(r.T) / 1e9
}

// decorBuy - a paid frame for Stars: owned rows are unique, so a repeated request never charges twice
func (s *Service) decorBuy(ctx context.Context, uid, id int64) error {
	d := s.decorLoad(ctx, id)
	if d == nil || d.Access != "paid" || !d.Published {
		return fmt.Errorf("Эту рамку нельзя купить")
	}
	if d.PriceStars <= 0 {
		return fmt.Errorf("Цена ещё не установлена администрацией")
	}
	res, err := s.db().Exec(ctx, "insert ignore into archer_decor_owned(user_id, decor_id, source, price, currency, created) values (?, ?, 'buy', ?, 'STARS', ?)", uid, id, d.PriceStars, time.Now().Unix())
	if err != nil {
		return fmt.Errorf("Ошибка, попробуйте позже")
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("Рамка уже ваша")
	}
	if !s.isOwner(ctx, uid) {
		r2, err := s.db().Exec(ctx, "update archer_stars_balance set balance = balance - ? where user_id = ? and balance >= ?", d.PriceStars, uid, d.PriceStars)
		if n, _ := r2.RowsAffected(); err != nil || n == 0 {
			_, _ = s.db().Exec(ctx, "delete from archer_decor_owned where user_id = ? and decor_id = ? and source = 'buy'", uid, id)
			return fmt.Errorf("Недостаточно звёзд: нужно %d ★", d.PriceStars)
		}
	}
	s.logTx(ctx, uid, 0, -d.PriceStars, false, "decor", "Рамка «"+d.Name+"»", 0)
	return nil
}

// decorUpload - my own frame: checked here, stored privately, then paid for and moderated
func (s *Service) decorUpload(ctx context.Context, uid int64, r *http.Request) (map[string]interface{}, error) {
	var pending struct {
		N int `db:"n"`
	}
	_ = s.db().QueryRowPartial(ctx, &pending, "select count(*) n from archer_decor_submissions where user_id = ? and status in ('awaiting_payment', 'paying', 'moderation')", uid)
	if pending.N >= 3 {
		return nil, fmt.Errorf("У вас уже 3 рамки ждут оплаты или проверки")
	}
	r.Body = http.MaxBytesReader(nil, r.Body, decorStaticMax+(64<<10))
	if err := r.ParseMultipartForm(decorStaticMax + (32 << 10)); err != nil {
		return nil, fmt.Errorf("Файл больше 2 МБ")
	}
	f, _, err := r.FormFile("file")
	if err != nil {
		return nil, fmt.Errorf("Выберите файл")
	}
	defer f.Close()
	data, _ := io.ReadAll(io.LimitReader(f, decorStaticMax+1))
	if len(data) > decorStaticMax {
		return nil, fmt.Errorf("Файл больше 2 МБ")
	}
	mime, w, h, frames, err := decorCheckImage(data, true, decorAvatarShare) // animated WebP / GIF frames are welcome too
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(r.FormValue("name"))
	if len([]rune(name)) > 40 {
		name = string([]rune(name)[:40])
	}
	if name == "" {
		name = "Моя рамка"
	}
	fileId, err := s.decorSaveFile(ctx, data, mime, w, h, frames)
	if err != nil {
		return nil, fmt.Errorf("Не удалось сохранить файл")
	}
	publish := 0
	if r.FormValue("publish") == "1" {
		publish = 1
	}
	res, err := s.db().Exec(ctx, "insert into archer_decor_submissions(user_id, file_id, name, status, created, publish_req) values (?, ?, ?, 'awaiting_payment', ?, ?)",
		uid, fileId, name, time.Now().Unix(), publish)
	if err != nil {
		return nil, fmt.Errorf("Не удалось сохранить заявку")
	}
	id, _ := res.LastInsertId()
	if s.isOwner(ctx, uid) {
		// the owner's own frame: no fee, no moderation - it is his at once (private, only he can wear it)
		now := time.Now().Unix()
		dres, derr := s.db().Exec(ctx, "insert into archer_decor(slug, name, description, category, access, price_stars, static_file, owner_id, author, license, published, created) values (?, ?, '', 'exclusive', 'private', 0, ?, ?, ?, 'загружено владельцем', 0, ?)",
			fmt.Sprintf("user-%d", id), name, fileId, uid, s.bapiUserRow(ctx, uid).First, now)
		if derr == nil {
			did, _ := dres.LastInsertId()
			_, _ = s.db().Exec(ctx, "insert ignore into archer_decor_owned(user_id, decor_id, source, created) values (?, ?, 'upload', ?)", uid, did, now)
			_, _ = s.db().Exec(ctx, "update archer_decor_submissions set status = 'approved', decor_id = ?, paid_at = ?, decided_at = ?, decided_by = ? where id = ?", did, now, now, uid, id)
			return map[string]interface{}{"id": strconv.FormatInt(id, 10), "name": name, "image": decorFileURL(fileId, mime), "status": "approved", "decor_id": strconv.FormatInt(did, 10)}, nil
		}
	}
	return map[string]interface{}{"id": strconv.FormatInt(id, 10), "name": name, "image": decorFileURL(fileId, mime), "status": "awaiting_payment"}, nil
}

// decorPay - the moderation fee. Stars / GRAM are taken here; rubles go through Platega and are confirmed by its callback.
// The status moves awaiting_payment -> paying -> moderation with conditional updates, so nothing is charged twice.
func (s *Service) decorPay(ctx context.Context, uid, subId int64, method string) (map[string]interface{}, error) {
	var sb decorSubDO
	if err := s.db().QueryRowPartial(ctx, &sb, "select "+decorSubCols+" from archer_decor_submissions where id = ? and user_id = ? limit 1", subId, uid); err != nil || sb.Id == 0 {
		return nil, fmt.Errorf("Заявка не найдена")
	}
	if sb.Status != "awaiting_payment" {
		return nil, fmt.Errorf("Заявка уже оплачена или закрыта")
	}
	var q *decorQuote
	for _, x := range s.decorQuotes(ctx) {
		if x.Method == method {
			x := x
			q = &x
		}
	}
	if q == nil || !q.Enabled || q.Amount <= 0 {
		return nil, fmt.Errorf("Этот способ оплаты сейчас недоступен")
	}
	if method == "rub" {
		formRef := sb.Id
		txId, url, err := s.plategaCreateFor(ctx, uid, "decor", formRef, q.Amount, fmt.Sprintf("ArcherGram: модерация рамки №%d", sb.Id))
		if err != nil {
			return nil, fmt.Errorf("Не удалось создать платёж, попробуйте позже")
		}
		_, _ = s.db().Exec(ctx, "update archer_decor_submissions set pay_method = 'rub', pay_amount = ?, pay_currency = 'RUB', rate_info = ?, pay_ref = ? where id = ? and status = 'awaiting_payment'",
			q.Amount, q.Rate, txId, sb.Id)
		return map[string]interface{}{"url": url}, nil
	}
	res, err := s.db().Exec(ctx, "update archer_decor_submissions set status = 'paying' where id = ? and user_id = ? and status = 'awaiting_payment'", sb.Id, uid)
	if n, _ := res.RowsAffected(); err != nil || n == 0 {
		return nil, fmt.Errorf("Заявка уже оплачивается")
	}
	revert := func() {
		_, _ = s.db().Exec(ctx, "update archer_decor_submissions set status = 'awaiting_payment' where id = ? and status = 'paying'", sb.Id)
	}
	if !s.isOwner(ctx, uid) {
		var r2 interface{ RowsAffected() (int64, error) }
		var err2 error
		if method == "stars" {
			r2, err2 = s.db().Exec(ctx, "update archer_stars_balance set balance = balance - ? where user_id = ? and balance >= ?", int64(q.Amount), uid, int64(q.Amount))
		} else {
			nanos := int64(math.Round(q.Amount * 1e9))
			r2, err2 = s.db().Exec(ctx, "update archer_stars_balance set ton_nanos = ton_nanos - ? where user_id = ? and ton_nanos >= ?", nanos, uid, nanos)
		}
		if err2 != nil {
			revert()
			return nil, fmt.Errorf("Ошибка оплаты")
		}
		if n, _ := r2.RowsAffected(); n == 0 {
			revert()
			if method == "stars" {
				return nil, fmt.Errorf("Недостаточно звёзд: нужно %.0f ★", q.Amount)
			}
			return nil, fmt.Errorf("Недостаточно GRAM: нужно %.2f", q.Amount)
		}
	}
	cur := "STARS"
	if method == "gram" {
		cur = "GRAM"
		s.logTx(ctx, uid, 0, -int64(math.Round(q.Amount*1e9)), true, "decor", "Модерация рамки", 0)
	} else {
		s.logTx(ctx, uid, 0, -int64(q.Amount), false, "decor", "Модерация рамки", 0)
	}
	_, _ = s.db().Exec(ctx, "update archer_decor_submissions set status = 'moderation', pay_method = ?, pay_amount = ?, pay_currency = ?, rate_info = ?, paid_at = ? where id = ? and status = 'paying'",
		method, q.Amount, cur, fmt.Sprintf("%s (курс на %s)", q.Rate, time.Unix(q.Computed, 0).In(time.FixedZone("MSK", 3*3600)).Format("02.01.2006 15:04 МСК")), time.Now().Unix(), sb.Id)
	s.decorNotifyAdmins(ctx, sb.Id)
	return map[string]interface{}{"ok": true, "state": s.decorState(ctx, uid)}, nil
}

// decorPaidRub - Platega confirmed a moderation fee
func (s *Service) decorPaidRub(ctx context.Context, subId int64, txId string) {
	res, err := s.db().Exec(ctx, "update archer_decor_submissions set status = 'moderation', paid_at = ? where id = ? and status = 'awaiting_payment' and pay_ref = ?", time.Now().Unix(), subId, txId)
	if err != nil {
		return
	}
	if n, _ := res.RowsAffected(); n == 1 {
		s.decorNotifyAdmins(ctx, subId)
	}
}

func (s *Service) decorNotifyAdmins(ctx context.Context, subId int64) {
	if marketBotId == 0 {
		return
	}
	var owners []struct {
		Id int64 `db:"id"`
	}
	_ = s.db().QueryRowsPartial(ctx, &owners, ownerSQL)
	for _, o := range owners {
		s.botSend(ctx, marketBotId, o.Id, fmt.Sprintf("Новая рамка на модерации: заявка №%d. Откройте админ-панель → «Украшения».", subId), nil, nil)
	}
}

// ---------------------------------------------------------------- admin (owner only, called from adminAPI)

func (s *Service) decorAdminLog(ctx context.Context, adminId int64, action, target, details string) {
	_, _ = s.db().Exec(ctx, "insert into archer_decor_admin_log(admin_id, action, target, details, created) values (?, ?, ?, ?, ?)", adminId, action, target, details, time.Now().Unix())
}

func (s *Service) decorAdmin(ctx context.Context, w http.ResponseWriter, r *http.Request, adminId int64, path string) {
	s.decorInit()
	if r.Method == http.MethodGet && path == "decor" {
		var list []*decorDO
		_ = s.db().QueryRowsPartial(ctx, &list, "select "+decorCols+" from archer_decor where deleted = 0 order by sort, id")
		items := []map[string]interface{}{}
		for _, d := range list {
			var c struct {
				N int64 `db:"n"`
			}
			_ = s.db().QueryRowPartial(ctx, &c, "select count(*) n from archer_decor_owned where decor_id = ?", d.Id)
			items = append(items, map[string]interface{}{"decor": d, "static": decorFileURL(d.StaticFile, s.fileMime(ctx, d.StaticFile)), "owners": c.N})
		}
		var subs []*decorSubDO
		_ = s.db().QueryRowsPartial(ctx, &subs, "select "+decorSubCols+" from archer_decor_submissions where status <> 'deleted' order by status = 'moderation' desc, id desc limit 200")
		subOut := []map[string]interface{}{}
		for _, sb := range subs {
			u := s.bapiUserRow(ctx, sb.UserId)
			subOut = append(subOut, map[string]interface{}{"sub": sb, "image": decorFileURL(sb.FileId, s.fileMime(ctx, sb.FileId)), "author": u.First, "username": u.Username})
		}
		var sales []struct {
			U     int64  `db:"user_id" json:"user_id,string"`
			D     int64  `db:"decor_id" json:"decor_id,string"`
			Src   string `db:"source" json:"source"`
			Price int64  `db:"price" json:"price"`
			Cur   string `db:"currency" json:"currency"`
			At    int64  `db:"created" json:"created"`
		}
		_ = s.db().QueryRowsPartial(ctx, &sales, "select user_id, decor_id, source, price, currency, created from archer_decor_owned order by created desc limit 200")
		var logs []struct {
			A   int64  `db:"admin_id" json:"admin_id,string"`
			Act string `db:"action" json:"action"`
			T   string `db:"target" json:"target"`
			D   string `db:"details" json:"details"`
			At  int64  `db:"created" json:"created"`
		}
		_ = s.db().QueryRowsPartial(ctx, &logs, "select admin_id, action, target, details, created from archer_decor_admin_log order by id desc limit 100")
		jsonOut(w, 200, map[string]interface{}{"items": items, "submissions": subOut, "sales": sales, "log": logs, "categories": decorCats,
			"settings": map[string]interface{}{"upload_rub": s.decorUploadRub(ctx), "methods": s.kvGet(ctx, "decor_methods", "rub,stars,gram"), "refund": s.decorRefundPolicy(ctx)},
			"quotes": s.decorQuotes(ctx)})
		return
	}
	if r.Method != http.MethodPost {
		decorErr(w, 405, "method")
		return
	}
	if path == "decor/upload" {
		s.decorAdminUpload(ctx, w, r, adminId)
		return
	}
	var in struct {
		Id          int64  `json:"id,string"`
		Name        string `json:"name"`
		Description string `json:"description"`
		Category    string `json:"category"`
		Access      string `json:"access"`
		PriceStars  int64  `json:"price_stars"`
		Published   *bool  `json:"published"`
		Sort        int32  `json:"sort"`
		UserId      int64  `json:"user_id,string"`
		Reason      string `json:"reason"`
		Publish     bool   `json:"publish"`
		UploadRub   float64 `json:"upload_rub"`
		Methods     string `json:"methods"`
		Refund      string `json:"refund"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 16384)).Decode(&in)
	switch path {
	case "decor/save":
		d := s.decorLoad(ctx, in.Id)
		if d == nil {
			decorErr(w, 404, "Рамка не найдена")
			return
		}
		if !inList(decorCats, in.Category) || !inList([]string{"free", "paid", "premium", "private"}, in.Access) || in.PriceStars < 0 || in.PriceStars > 10_000_000 || strings.TrimSpace(in.Name) == "" {
			decorErr(w, 400, "Проверьте поля")
			return
		}
		pub := d.Published
		if in.Published != nil {
			pub = *in.Published
		}
		_, _ = s.db().Exec(ctx, "update archer_decor set name = ?, description = ?, category = ?, access = ?, price_stars = ?, published = ?, sort = ? where id = ?",
			strings.TrimSpace(in.Name), strings.TrimSpace(in.Description), in.Category, in.Access, in.PriceStars, pub, in.Sort, d.Id)
		s.decorAdminLog(ctx, adminId, "save", "decor:"+strconv.FormatInt(d.Id, 10), fmt.Sprintf("%s %s %d★ published=%v", in.Access, in.Category, in.PriceStars, pub))
	case "decor/delete":
		_, _ = s.db().Exec(ctx, "update archer_decor set deleted = 1, published = 0 where id = ?", in.Id)
		_, _ = s.db().Exec(ctx, "update archer_decor_selected set decor_id = 0 where decor_id = ?", in.Id)
		s.decorAdminLog(ctx, adminId, "delete", "decor:"+strconv.FormatInt(in.Id, 10), "")
	case "decor/grant":
		if s.decorLoad(ctx, in.Id) == nil || in.UserId == 0 {
			decorErr(w, 400, "Укажите рамку и ID пользователя")
			return
		}
		_, _ = s.db().Exec(ctx, "insert ignore into archer_decor_owned(user_id, decor_id, source, created) values (?, ?, 'grant', ?)", in.UserId, in.Id, time.Now().Unix())
		s.decorAdminLog(ctx, adminId, "grant", "user:"+strconv.FormatInt(in.UserId, 10), "decor:"+strconv.FormatInt(in.Id, 10))
	case "decor/approve", "decor/reject", "decor/remove":
		var sb decorSubDO
		if err := s.db().QueryRowPartial(ctx, &sb, "select "+decorSubCols+" from archer_decor_submissions where id = ? limit 1", in.Id); err != nil || sb.Id == 0 {
			decorErr(w, 404, "Заявка не найдена")
			return
		}
		now := time.Now().Unix()
		switch path {
		case "decor/approve":
			if sb.Status != "moderation" {
				decorErr(w, 400, "Одобрить можно только оплаченную заявку на модерации")
				return
			}
			access, published := "private", false
			if in.Publish {
				access, published = "paid", false // goes to the shop only after the admin sets a price and publishes it
			}
			res, err := s.db().Exec(ctx, "insert into archer_decor(slug, name, description, category, access, price_stars, static_file, owner_id, author, license, published, created) values (?, ?, '', 'exclusive', ?, 0, ?, ?, ?, ?, ?, ?)",
				fmt.Sprintf("user-%d", sb.Id), sb.Name, access, sb.FileId, sb.UserId, s.bapiUserRow(ctx, sb.UserId).First, "загружено автором (права подтверждены автором)", published, now)
			if err != nil {
				decorErr(w, 500, "Не удалось создать рамку")
				return
			}
			did, _ := res.LastInsertId()
			_, _ = s.db().Exec(ctx, "insert ignore into archer_decor_owned(user_id, decor_id, source, created) values (?, ?, 'upload', ?)", sb.UserId, did, now)
			_, _ = s.db().Exec(ctx, "update archer_decor_submissions set status = 'approved', decor_id = ?, decided_at = ?, decided_by = ? where id = ? and status = 'moderation'", did, now, adminId, sb.Id)
			s.decorAdminLog(ctx, adminId, "approve", "sub:"+strconv.FormatInt(sb.Id, 10), fmt.Sprintf("decor:%d publish=%v", did, in.Publish))
			if marketBotId != 0 {
				s.botSend(ctx, marketBotId, sb.UserId, fmt.Sprintf("Ваша рамка «%s» одобрена. Она уже в разделе «Мои рамки»: Настройки → Украшение аватара.", sb.Name), nil, nil)
			}
		case "decor/reject":
			reason := strings.TrimSpace(in.Reason)
			if reason == "" {
				decorErr(w, 400, "Укажите причину отказа")
				return
			}
			if sb.Status != "moderation" {
				decorErr(w, 400, "Отклонить можно только заявку на модерации")
				return
			}
			_, _ = s.db().Exec(ctx, "update archer_decor_submissions set status = 'rejected', reason = ?, decided_at = ?, decided_by = ? where id = ? and status = 'moderation'", reason, now, adminId, sb.Id)
			s.decorAdminLog(ctx, adminId, "reject", "sub:"+strconv.FormatInt(sb.Id, 10), reason)
			if marketBotId != 0 {
				s.botSend(ctx, marketBotId, sb.UserId, fmt.Sprintf("Рамка «%s» не прошла модерацию. Причина: %s\n%s", sb.Name, reason, s.decorRefundPolicy(ctx)), nil, nil)
			}
		case "decor/remove":
			_, _ = s.db().Exec(ctx, "update archer_decor_submissions set status = 'deleted', decided_at = ?, decided_by = ? where id = ?", now, adminId, sb.Id)
			_, _ = s.db().Exec(ctx, "delete from archer_decor_file where id = ? and id not in (select static_file from archer_decor)", sb.FileId)
			s.decorAdminLog(ctx, adminId, "remove", "sub:"+strconv.FormatInt(sb.Id, 10), "")
		}
	case "decor/settings":
		if in.UploadRub < 1 || in.UploadRub > 100000 {
			decorErr(w, 400, "Цена от 1 до 100 000 ₽")
			return
		}
		ms := []string{}
		for _, m := range strings.Split(in.Methods, ",") {
			if m = strings.TrimSpace(m); inList([]string{"rub", "stars", "gram"}, m) {
				ms = append(ms, m)
			}
		}
		s.kvSet(ctx, "decor_upload_rub", strconv.FormatFloat(in.UploadRub, 'f', 2, 64))
		s.kvSet(ctx, "decor_methods", strings.Join(ms, ","))
		if t := strings.TrimSpace(in.Refund); t != "" {
			s.kvSet(ctx, "decor_refund_policy", t)
		}
		s.decorAdminLog(ctx, adminId, "settings", "", fmt.Sprintf("upload %.2f ₽, methods %s", in.UploadRub, strings.Join(ms, ",")))
	default:
		decorErr(w, 404, "Неизвестный запрос")
		return
	}
	jsonOut(w, 200, map[string]bool{"ok": true})
}

func inList(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// decorAdminUpload - a ready frame (PNG, plus an optional animated WebP for the catalogue preview)
func (s *Service) decorAdminUpload(ctx context.Context, w http.ResponseWriter, r *http.Request, adminId int64) {
	r.Body = http.MaxBytesReader(nil, r.Body, 12<<20)
	if err := r.ParseMultipartForm(12 << 20); err != nil {
		decorErr(w, 400, "Файлы слишком большие")
		return
	}
	read := func(field string, max int) ([]byte, error) {
		f, _, err := r.FormFile(field)
		if err != nil {
			return nil, nil
		}
		defer f.Close()
		b, _ := io.ReadAll(io.LimitReader(f, int64(max)+1))
		if len(b) > max {
			return nil, fmt.Errorf("%s: файл слишком большой", field)
		}
		return b, nil
	}
	st, err := read("static", decorStaticMax)
	if err != nil || st == nil {
		decorErr(w, 400, "Нужен PNG рамки до 2 МБ")
		return
	}
	share, _ := strconv.ParseFloat(r.FormValue("share"), 64)
	if share < 0.4 || share > 0.9 {
		share = decorAvatarShare
	}
	mime, wd, ht, fr, err := decorCheckImage(st, false, share)
	if err != nil {
		decorErr(w, 400, err.Error())
		return
	}
	sid, err := s.decorSaveFile(ctx, st, mime, wd, ht, fr)
	if err != nil {
		decorErr(w, 500, "Не удалось сохранить файл")
		return
	}
	var aid int64
	if an, err := read("anim", 5<<20); err == nil && an != nil {
		am, aw, ah, af, err := decorCheckImage(an, true, share)
		if err != nil {
			decorErr(w, 400, "Анимация: "+err.Error())
			return
		}
		aid, _ = s.decorSaveFile(ctx, an, am, aw, ah, af)
	}
	slug := strings.ToLower(strings.TrimSpace(r.FormValue("slug")))
	if !decorSlugRe.MatchString(slug) {
		slug = fmt.Sprintf("frame-%d", time.Now().UnixNano()%1e9)
	}
	cat, access := r.FormValue("category"), r.FormValue("access")
	if !inList(decorCats, cat) {
		cat = "free"
	}
	if !inList([]string{"free", "paid", "premium"}, access) {
		access = "free"
	}
	price, _ := strconv.ParseInt(r.FormValue("price_stars"), 10, 64)
	res, err := s.db().Exec(ctx, "insert into archer_decor(slug, name, description, category, access, price_stars, static_file, anim_file, author, license, source_url, published, sort, created, avatar_share) values (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, 100, ?, ?)",
		slug, strings.TrimSpace(r.FormValue("name")), strings.TrimSpace(r.FormValue("description")), cat, access, price, sid, aid,
		strings.TrimSpace(r.FormValue("author")), strings.TrimSpace(r.FormValue("license")), strings.TrimSpace(r.FormValue("source_url")), time.Now().Unix(), share)
	if err != nil {
		decorErr(w, 400, "Не удалось добавить рамку (возможно, такой slug уже есть)")
		return
	}
	id, _ := res.LastInsertId()
	s.decorAdminLog(ctx, adminId, "add", "decor:"+strconv.FormatInt(id, 10), slug)
	jsonOut(w, 200, map[string]interface{}{"ok": true, "id": strconv.FormatInt(id, 10)})
}
