package service

// Stars top-up for rubles through Platega (https://docs.platega.io):
//   * the app: "Buy Stars" lists packages (payments.getStarsTopupOptions); choosing one opens Platega's payment page
//     (payments.getPaymentForm -> paymentForm.url); payments.sendPaymentForm reports the result
//   * ArcherGram Market: /api/topup/options, POST /api/topup {stars, method}, GET /api/topup/<id>
//   * Platega -> POST /api/platega/callback (X-MerchantId + X-Secret checked); every CONFIRMED payment is checked once
//     more with GET /transaction/<id> and credited exactly once; a poller re-checks pending payments every minute in case
//     a callback is lost.
// Credentials: env PLATEGA_MERCHANT_ID / PLATEGA_SECRET (or /app/etc2/platega.env); never logged.
// Packages and prices: plategaPrices.

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/rand"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/proto/mtproto/rpc/metadata"
	syncpb "github.com/teamgram/teamgram-server/app/messenger/sync/sync"
	"github.com/zeromicro/go-zero/core/logx"
)

const (
	plategaAPI          = "https://app.platega.io"
	plategaSBP          = 2
	plategaCard         = 11
)

// packages and prices in kopecks (the same as Telegram's Stars price list in RUB); extended = "more options"
type plategaPack struct {
	stars, kopecks int64
	extended       bool
}

var plategaPrices = []plategaPack{
	{100, 18199, false}, {150, 26499, true}, {250, 42900, false}, {350, 59900, true}, {500, 84900, false},
	{750, 125900, true}, {1000, 167900, false}, {1500, 249900, true}, {2500, 419900, false}, {5000, 829900, true},
	{10000, 1659900, false}, {25000, 4149900, true}, {50000, 8299900, false}, {100000, 16599900, true}, {150000, 24999900, false},
}

var (
	plategaOnce  sync.Once
	plategaHTTP  = &http.Client{Timeout: 30 * time.Second}
)

type plategaCreds struct{ merchant, secret string }

func plategaConfig() plategaCreds {
	c := plategaCreds{merchant: strings.TrimSpace(os.Getenv("PLATEGA_MERCHANT_ID")), secret: strings.TrimSpace(os.Getenv("PLATEGA_SECRET"))}
	if c.merchant == "" || c.secret == "" {
		if b, err := os.ReadFile("/app/etc2/platega.env"); err == nil {
			for _, line := range strings.Split(string(b), "\n") {
				k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
				if !ok {
					continue
				}
				switch strings.TrimSpace(k) {
				case "PLATEGA_MERCHANT_ID":
					c.merchant = strings.TrimSpace(v)
				case "PLATEGA_SECRET":
					c.secret = strings.TrimSpace(v)
				}
			}
		}
	}
	return c
}

func (s *Service) plategaInit() {
	plategaOnce.Do(func() {
		ctx := context.Background()
		_, _ = s.db().Exec(ctx, `create table if not exists archer_platega_tx(id varchar(64) primary key, user_id bigint not null, stars bigint not null,
			amount double not null, method int not null, status varchar(32) not null default 'PENDING', credited tinyint not null default 0,
			redirect varchar(1024) not null default '', form_id bigint not null default 0, created bigint not null, updated bigint not null,
			key(user_id), key(status, created), key(form_id))`)
		_, _ = s.db().Exec(ctx, "alter table archer_platega_tx add column purpose varchar(16) not null default 'stars'")
		_, _ = s.db().Exec(ctx, "alter table archer_platega_tx add column ref bigint not null default 0")
		go func() {
			for {
				time.Sleep(time.Minute)
				s.plategaPoll(context.Background())
			}
		}()
	})
}

// rubles for a package (from the price list)
func (s *Service) plategaAmount(ctx context.Context, stars int64) float64 {
	for _, p := range plategaPrices {
		if p.stars == stars {
			return float64(p.kopecks) / 100
		}
	}
	return 0
}

func validPack(stars int64) bool {
	for _, p := range plategaPrices {
		if p.stars == stars {
			return true
		}
	}
	return false
}

func (s *Service) plategaCall(ctx context.Context, method, path string, body interface{}) (map[string]interface{}, error) {
	c := plategaConfig()
	if c.merchant == "" || c.secret == "" {
		return nil, fmt.Errorf("platega is not configured")
	}
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequestWithContext(ctx, method, plategaAPI+path, rd)
	req.Header.Set("X-MerchantId", c.merchant)
	req.Header.Set("X-Secret", c.secret)
	req.Header.Set("Content-Type", "application/json")
	resp, err := plategaHTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	out := map[string]interface{}{}
	_ = json.Unmarshal(raw, &out)
	if resp.StatusCode != 200 {
		return out, fmt.Errorf("platega %s %s: HTTP %d %v", method, path, resp.StatusCode, out["code"])
	}
	return out, nil
}

func str(m map[string]interface{}, k string) string {
	if v, ok := m[k].(string); ok {
		return v
	}
	return ""
}

// plategaCreate - a new payment for a Stars package; returns the transaction id and the payment page
func (s *Service) plategaCreate(ctx context.Context, uid, stars int64, method int, formId int64) (string, string, error) {
	s.plategaInit()
	if !validPack(stars) {
		return "", "", fmt.Errorf("bad package")
	}
	if method != plategaCard {
		method = plategaSBP
	}
	amount := s.plategaAmount(ctx, stars)
	u := s.bapiUserRow(ctx, uid)
	ret, failed := "https://market.archergram.com/topup?done=1", "https://market.archergram.com/topup?failed=1"
	if formId != 0 {
		// inside the app: a t.me address makes the payment screen move on to its confirmation step
		ret, failed = "https://t.me/ArcherGramPaid", "https://t.me/ArcherGramPaid"
	}
	body := map[string]interface{}{
		"paymentMethod":  method,
		"paymentDetails": map[string]interface{}{"amount": amount, "currency": "RUB"},
		"description":    fmt.Sprintf("ArcherGram: %d звёзд", stars),
		"return":         ret,
		"failedUrl":      failed,
		"payload":        fmt.Sprintf("ag:%d:%d", uid, stars),
		"metadata": map[string]interface{}{
			"userId": strconv.FormatInt(uid, 10), "userName": u.First,
			"user_email": fmt.Sprintf("%d@archergram.com", uid), // one stable value per customer, as the docs ask
		},
	}
	res, err := s.plategaCall(ctx, http.MethodPost, "/transaction/process", body)
	if err != nil {
		logx.WithContext(ctx).Errorf("platega create: %v", err)
		return "", "", err
	}
	id, redirect := str(res, "transactionId"), str(res, "redirect")
	if id == "" || redirect == "" {
		return "", "", fmt.Errorf("platega: empty answer")
	}
	now := time.Now().Unix()
	_, err = s.db().Exec(ctx, "insert into archer_platega_tx(id, user_id, stars, amount, method, redirect, form_id, created, updated) values (?, ?, ?, ?, ?, ?, ?, ?, ?)",
		id, uid, stars, amount, method, redirect, formId, now, now)
	return id, redirect, err
}

type plategaTx struct {
	Purpose  string  `db:"purpose"`
	Ref      int64   `db:"ref"`
	Id       string  `db:"id"`
	UserId   int64   `db:"user_id"`
	Stars    int64   `db:"stars"`
	Amount   float64 `db:"amount"`
	Status   string  `db:"status"`
	Credited int32   `db:"credited"`
	Redirect string  `db:"redirect"`
	FormId   int64   `db:"form_id"`
	Created  int64   `db:"created"`
}

func (s *Service) plategaLoad(ctx context.Context, where string, arg interface{}) *plategaTx {
	var t plategaTx
	if err := s.db().QueryRowPartial(ctx, &t, "select purpose, ref, id, user_id, stars, amount, status, credited, redirect, form_id, created from archer_platega_tx where "+where+" limit 1", arg); err != nil || t.Id == "" {
		return nil
	}
	return &t
}

// plategaSync - ask Platega for the real status and credit the Stars once when it is CONFIRMED
func (s *Service) plategaSync(ctx context.Context, t *plategaTx) string {
	res, err := s.plategaCall(ctx, http.MethodGet, "/transaction/"+t.Id, nil)
	if err != nil {
		return t.Status
	}
	status := strings.ToUpper(str(res, "status"))
	if status == "" {
		return t.Status
	}
	// the amount must be at least the one we asked for (Platega may add its commission on top for the payer)
	if pd, ok := res["paymentDetails"].(map[string]interface{}); ok {
		if a, ok := pd["amount"].(float64); ok && a+0.01 < t.Amount {
			logx.WithContext(ctx).Errorf("platega %s: amount %v, expected %v", t.Id, a, t.Amount)
			return t.Status
		}
	}
	_, _ = s.db().Exec(ctx, "update archer_platega_tx set status = ?, updated = ? where id = ?", status, time.Now().Unix(), t.Id)
	if status == "CONFIRMED" {
		s.plategaCredit(ctx, t)
	}
	return status
}

func (s *Service) plategaCredit(ctx context.Context, t *plategaTx) {
	res, err := s.db().Exec(ctx, "update archer_platega_tx set credited = 1 where id = ? and credited = 0", t.Id)
	if err != nil {
		return
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return // already credited
	}
	if t.Purpose == "gram" {
		s.gramPaid(ctx, t) // GRAM top-up in rubles
		return
	}
	if t.Purpose == "decor" {
		s.decorPaidRub(ctx, t.Ref, t.Id) // the moderation fee of an own avatar frame
		return
	}
	_, _ = s.db().Exec(ctx, "insert into archer_stars_balance(user_id, balance) values (?, ?) on duplicate key update balance = balance + values(balance)", t.UserId, t.Stars)
	s.logTx(ctx, t.UserId, 0, t.Stars, false, "topup", fmt.Sprintf("Пополнение через Platega, %.0f ₽", t.Amount), 0)
	logx.WithContext(ctx).Infof("platega %s: +%d stars to %d", t.Id, t.Stars, t.UserId)
	if s.svcCtx.Dao.SyncClient != nil {
		_, _ = s.svcCtx.Dao.SyncClient.SyncPushUpdates(ctx, &syncpb.TLSyncPushUpdates{
			UserId: t.UserId,
			Updates: mtproto.MakeUpdatesByUpdates(mtproto.MakeTLUpdateStarsBalance(&mtproto.Update{
				Balance_STARSAMOUNT: starsAmount(s.balance(ctx, t.UserId))}).To_Update()),
		})
	}
	if marketBotId != 0 {
		s.botSend(ctx, marketBotId, t.UserId, fmt.Sprintf("Оплата получена: зачислено %d ⭐ (%.0f ₽).", t.Stars, t.Amount), nil, nil)
	}
}

// pending payments of the last 2 hours, in case a callback never arrives
func (s *Service) plategaPoll(ctx context.Context) {
	var list []*plategaTx
	_ = s.db().QueryRowsPartial(ctx, &list, "select purpose, ref, id, user_id, stars, amount, status, credited, redirect, form_id, created from archer_platega_tx where status = 'PENDING' and created > ? limit 200", time.Now().Add(-2*time.Hour).Unix())
	for _, t := range list {
		s.plategaSync(ctx, t)
	}
}

// ---------------------------------------------------------------- HTTP: callback and market top-up

func (s *Service) plategaCallback(w http.ResponseWriter, r *http.Request) {
	s.plategaInit()
	c := plategaConfig()
	if r.Method != http.MethodPost || c.merchant == "" ||
		subtle.ConstantTimeCompare([]byte(r.Header.Get("X-MerchantId")), []byte(c.merchant)) != 1 ||
		subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Secret")), []byte(c.secret)) != 1 {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	var body struct {
		Id     string `json:"id"`
		Status string `json:"status"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&body)
	if t := s.plategaLoad(r.Context(), "id = ?", body.Id); t != nil {
		// never trust the callback alone: the status is confirmed with Platega's API
		s.plategaSync(r.Context(), t)
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok"))
}

func (s *Service) marketTopup(ctx context.Context, w http.ResponseWriter, r *http.Request, parts []string) {
	s.plategaInit()
	configured := plategaConfig().merchant != ""
	if len(parts) == 2 && parts[1] == "options" {
		opts := []map[string]interface{}{}
		for _, p := range plategaPrices {
			opts = append(opts, map[string]interface{}{"stars": p.stars, "rub": float64(p.kopecks) / 100, "extended": p.extended})
		}
		marketJSON(w, 200, map[string]interface{}{"enabled": configured, "options": opts, "methods": []map[string]interface{}{{"id": "sbp", "name": "СБП"}}})
		return
	}
	uid := s.marketUser(r)
	if uid == 0 {
		marketErr(w, 401, "login", "Войдите через ArcherGram")
		return
	}
	if len(parts) == 2 && r.Method == http.MethodGet {
		t := s.plategaLoad(ctx, "id = ?", parts[1])
		if t == nil || t.UserId != uid {
			marketErr(w, 404, "not_found", "Платёж не найден")
			return
		}
		status := t.Status
		if status == "PENDING" {
			status = s.plategaSync(ctx, t)
		}
		marketJSON(w, 200, map[string]interface{}{"status": status, "stars": t.Stars, "balance": s.balance(ctx, uid)})
		return
	}
	if len(parts) == 1 && r.Method == http.MethodPost {
		if !configured {
			marketErr(w, 503, "unavailable", "Оплата временно недоступна")
			return
		}
		var in struct {
			Stars  int64  `json:"stars"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in)
		method := plategaSBP // cards are not enabled for the merchant yet
		id, url, err := s.plategaCreate(ctx, uid, in.Stars, method, 0)
		if err != nil {
			marketErr(w, 502, "payment_failed", "Не удалось создать платёж, попробуйте позже")
			return
		}
		marketJSON(w, 200, map[string]interface{}{"id": id, "url": url})
		return
	}
	marketErr(w, 404, "not_found", "Неизвестный запрос")
}

// ---------------------------------------------------------------- MTProto: packages, form, result

func (s *Service) plategaTopupOptions(ctx context.Context) []*mtproto.StarsTopupOption {
	if plategaConfig().merchant == "" {
		return []*mtproto.StarsTopupOption{}
	}
	out := make([]*mtproto.StarsTopupOption, 0, len(plategaPrices))
	for _, p := range plategaPrices {
		out = append(out, mtproto.MakeTLStarsTopupOption(&mtproto.StarsTopupOption{
			Extended: p.extended, Stars: p.stars, Currency: "RUB", Amount: p.kopecks,
		}).To_StarsTopupOption())
	}
	return out
}

// plategaPaymentForm - inputInvoiceStars (top-up): the Platega payment page in the app's payment screen
func (s *Service) plategaPaymentForm(ctx context.Context, uid int64, inv *mtproto.InputInvoice) (*mtproto.Payments_PaymentForm, error) {
	p := inv.GetPurpose()
	if p == nil || p.GetPredicateName() != mtproto.Predicate_inputStorePaymentStarsTopup || !validPack(p.GetStars()) {
		return nil, mtproto.ErrInputRequestInvalid
	}
	formId := rand.Int63()
	_, url, err := s.plategaCreate(ctx, uid, p.GetStars(), plategaSBP, formId)
	if err != nil {
		return nil, mtproto.ErrInternalServerError
	}
	amount := int64(math.Round(s.plategaAmount(ctx, p.GetStars()) * 100))
	users := []*mtproto.User{}
	if marketBotId != 0 {
		users = s.storyUsers(ctx, uid, marketBotId)
	}
	return mtproto.MakeTLPaymentsPaymentForm(&mtproto.Payments_PaymentForm{
		FormId: formId, BotId: marketBotId, ProviderId: marketBotId,
		Title:       "Покупка звёзд ArcherGram",
		Description: fmt.Sprintf("%d звёзд ArcherGram", p.GetStars()),
		Invoice: mtproto.MakeTLInvoice(&mtproto.Invoice{Currency: "RUB", Prices: []*mtproto.LabeledPrice{
			mtproto.MakeTLLabeledPrice(&mtproto.LabeledPrice{Label: fmt.Sprintf("%d звёзд", p.GetStars()), Amount: amount}).To_LabeledPrice()}}).To_Invoice(),
		Url:   url,
		Users: users,
	}).To_Payments_PaymentForm(), nil
}

// PaymentsSendPaymentForm - the app asks whether the Platega payment of this form went through
func (s *Service) PaymentsSendPaymentForm(ctx context.Context, in *mtproto.TLPaymentsSendPaymentForm) (*mtproto.Payments_PaymentResult, error) {
	s.plategaInit()
	md := metadata.RpcMetadataFromIncoming(ctx)
	t := s.plategaLoad(ctx, "form_id = ?", in.GetFormId())
	if t == nil || t.UserId != md.UserId {
		return nil, errFormExpired
	}
	status := t.Status
	if t.Credited == 0 {
		status = s.plategaSync(ctx, t)
		t = s.plategaLoad(ctx, "id = ?", t.Id)
	}
	if t != nil && t.Credited == 1 {
		return mtproto.MakeTLPaymentsPaymentResult(&mtproto.Payments_PaymentResult{
			Updates: mtproto.MakeUpdatesByUpdates(mtproto.MakeTLUpdateStarsBalance(&mtproto.Update{Balance_STARSAMOUNT: starsAmount(s.balance(ctx, md.UserId))}).To_Update()),
		}).To_Payments_PaymentResult(), nil
	}
	if status == "CANCELED" || status == "CHARGEBACKED" {
		return nil, errFormExpired
	}
	// not paid yet: show the payment page again
	return mtproto.MakeTLPaymentsPaymentVerificationNeeded(&mtproto.Payments_PaymentResult{Url: t.Redirect}).To_Payments_PaymentResult(), nil
}

// plategaCreateFor - a ruble payment for something other than Stars (purpose + ref say what it pays for)
func (s *Service) plategaCreateFor(ctx context.Context, uid int64, purpose string, ref int64, amount float64, description string) (string, string, error) {
	s.plategaInit()
	u := s.bapiUserRow(ctx, uid)
	body := map[string]interface{}{
		"paymentMethod":  plategaSBP,
		"paymentDetails": map[string]interface{}{"amount": amount, "currency": "RUB"},
		"description":    description,
		"return":         adminBaseURL + plategaReturnPath(purpose) + "?paid=1",
		"failedUrl":      adminBaseURL + plategaReturnPath(purpose) + "?failed=1",
		"payload":        fmt.Sprintf("ag:%s:%d", purpose, ref),
		"metadata": map[string]interface{}{"userId": strconv.FormatInt(uid, 10), "userName": u.First, "user_email": fmt.Sprintf("%d@archergram.com", uid)},
	}
	res, err := s.plategaCall(ctx, http.MethodPost, "/transaction/process", body)
	if err != nil {
		logx.WithContext(ctx).Errorf("platega create %s: %v", purpose, err)
		return "", "", err
	}
	id, redirect := str(res, "transactionId"), str(res, "redirect")
	if id == "" || redirect == "" {
		return "", "", fmt.Errorf("platega: empty answer")
	}
	now := time.Now().Unix()
	_, err = s.db().Exec(ctx, "insert into archer_platega_tx(id, user_id, stars, amount, method, redirect, form_id, created, updated, purpose, ref) values (?, ?, 0, ?, ?, ?, 0, ?, ?, ?, ?)",
		id, uid, amount, plategaSBP, redirect, now, now, purpose, ref)
	return id, redirect, err
}

// plategaReturnPath - where the buyer lands after paying: GRAM top-ups return to their own page
func plategaReturnPath(purpose string) string {
	if purpose == "gram" {
		return "/gram/topup"
	}
	return "/decor/edit"
}
