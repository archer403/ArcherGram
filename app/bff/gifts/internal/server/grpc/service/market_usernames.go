package service

// Collectible usernames on ArcherGram Market (the Fragment model, paid in GRAM - the internal balance ton_nanos):
//   - an account with a cloud password converts its own username into a collectible (it stays on the profile);
//   - the owner sells it for a fixed price or puts it up for auction (7 days from the first bid, +5% min step,
//     a bid in the last 10 minutes extends to 10 minutes, optional buy-now price); outbid bids are refunded at once;
//   - 5% platform fee on every sale; the username moves to the buyer (assigned if the buyer has none, otherwise
//     kept for them: assign it in "My assets" or simply set it in the app);
//   - an owned collectible is reserved: nobody else can take it in the app (apphook.UsernameTaken);
//   - @ArcherMarketBot notifies about sales, outbids and won auctions.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/teamgram-server/app/archerpw"
	"github.com/teamgram/teamgram-server/app/bff/configuration/apphook"
	syncpb "github.com/teamgram/teamgram-server/app/messenger/sync/sync"
	userpb "github.com/teamgram/teamgram-server/app/service/biz/user/user"
	"github.com/zeromicro/go-zero/core/logx"
)

const (
	unameFeePermille  = 50 // 5%
	unameAuctionLen   = 7 * 24 * 3600
	unameSnipeWindow  = 10 * 60
	unameMinStepPerml = 50 // +5%
	gramNano          = int64(1_000_000_000)
)

type unameLot struct {
	Username  string `db:"username" json:"username"`
	OwnerId   int64  `db:"owner_id" json:"-"`
	Kind      string `db:"kind" json:"kind"` // sale, auction
	Price     int64  `db:"price" json:"price"`
	MinBid    int64  `db:"min_bid" json:"min_bid"`
	BuyNow    int64  `db:"buy_now" json:"buy_now"`
	TopBid    int64  `db:"top_bid" json:"top_bid"`
	TopBidder int64  `db:"top_bidder" json:"-"`
	Bids      int32  `db:"bids" json:"bids"`
	EndsAt    int64  `db:"ends_at" json:"ends_at"`
	Created   int64  `db:"created" json:"created"`
}

const unameLotCols = "username, owner_id, kind, price, min_bid, buy_now, top_bid, top_bidder, bids, ends_at, created"

func (s *Service) startUsernameMarket() {
	ctx := context.Background()
	_, _ = s.db().Exec(ctx, `create table if not exists archer_collectible_usernames(username varchar(32) not null primary key, owner_id bigint not null default 0, created int not null default 0, key idx_owner(owner_id))`)
	_, _ = s.db().Exec(ctx, `create table if not exists archer_username_lots(username varchar(32) not null primary key, owner_id bigint not null,
		kind varchar(16) not null, price bigint not null default 0, min_bid bigint not null default 0, buy_now bigint not null default 0,
		top_bid bigint not null default 0, top_bidder bigint not null default 0, bids int not null default 0, ends_at bigint not null default 0, created bigint not null default 0)`)
	_, _ = s.db().Exec(ctx, `create table if not exists archer_username_events(id bigint auto_increment primary key, username varchar(32) not null,
		kind varchar(16) not null, from_id bigint not null default 0, to_id bigint not null default 0, amount bigint not null default 0, date bigint not null, key(username))`)
	apphook.UsernameTaken = s.usernameReserved
	go func() {
		for {
			time.Sleep(20 * time.Second)
			s.finishAuctions(context.Background())
		}
	}()
}

// usernameReserved - a collectible username belongs to someone else (the app refuses to take it)
func (s *Service) usernameReserved(ctx context.Context, name string, userId int64) bool {
	var c struct {
		Owner int64 `db:"owner_id"`
	}
	if err := s.db().QueryRowPartial(ctx, &c, "select owner_id from archer_collectible_usernames where username = ? limit 1", name); err != nil || c.Owner == 0 {
		return false
	}
	return c.Owner != userId
}

func (s *Service) unameEvent(ctx context.Context, name, kind string, from, to, amount int64) {
	_, _ = s.db().Exec(ctx, "insert into archer_username_events(username, kind, from_id, to_id, amount, date) values (?, ?, ?, ?, ?, ?)", name, kind, from, to, amount, time.Now().Unix())
}

func (s *Service) gramMove(ctx context.Context, uid, delta int64) bool {
	if delta >= 0 {
		_, err := s.db().Exec(ctx, "insert into archer_stars_balance(user_id, ton_nanos) values (?, ?) on duplicate key update ton_nanos = ton_nanos + values(ton_nanos)", uid, delta)
		return err == nil
	}
	res, err := s.db().Exec(ctx, "update archer_stars_balance set ton_nanos = ton_nanos - ? where user_id = ? and ton_nanos >= ?", -delta, uid, -delta)
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n == 1
}

func gramText(n int64) string {
	v := float64(n) / float64(gramNano)
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.2f", v), "0"), ".") + " GRAM"
}

// currentUsername - the user's username now (from the user service, with caches)
func (s *Service) currentUsername(ctx context.Context, uid int64) string {
	u, err := s.svcCtx.Dao.UserClient.UserGetImmutableUser(ctx, &userpb.TLUserGetImmutableUser{Id: uid})
	if err != nil || u == nil {
		return ""
	}
	return u.Username()
}

func (s *Service) pushUsername(ctx context.Context, uid int64, name string) {
	if s.svcCtx.Dao.SyncClient == nil {
		return
	}
	u, err := s.svcCtx.Dao.UserClient.UserGetImmutableUser(ctx, &userpb.TLUserGetImmutableUser{Id: uid})
	if err != nil || u == nil {
		return
	}
	_, _ = s.svcCtx.Dao.SyncClient.SyncPushUpdates(ctx, &syncpb.TLSyncPushUpdates{
		UserId: uid,
		Updates: mtproto.MakeUpdatesByUpdates(mtproto.MakeTLUpdateUserName(&mtproto.Update{
			UserId: uid, FirstName: u.FirstName(), LastName: u.LastName(), Username: u.Username(), Usernames: u.Usernames(),
		}).To_Update()),
	})
}

// setUsername - the user's username becomes name ("" = none), the previous one is released
func (s *Service) setUsername(ctx context.Context, uid int64, name string) error {
	old := s.currentUsername(ctx, uid)
	if old == name {
		return nil
	}
	if name != "" {
		ok, err := s.svcCtx.Dao.UserClient.UserUpdateUsernameByUsername(ctx, &userpb.TLUserUpdateUsernameByUsername{PeerType: mtproto.PEER_USER, PeerId: uid, Username: name})
		if err != nil {
			return err
		}
		if !mtproto.FromBool(ok) {
			return fmt.Errorf("username occupied")
		}
	}
	if old != "" {
		_, _ = s.svcCtx.Dao.UserClient.UserDeleteUsername(ctx, &userpb.TLUserDeleteUsername{Username: old})
	}
	if _, err := s.svcCtx.Dao.UserClient.UserUpdateUsername(ctx, &userpb.TLUserUpdateUsername{UserId: uid, Username: name}); err != nil {
		return err
	}
	s.pushUsername(ctx, uid, name)
	return nil
}

// flushUsernames - the user service drops its cached user (with the usernames list) and the apps get the new list
func (s *Service) flushUsernames(ctx context.Context, uid int64) {
	main := s.currentUsername(ctx, uid)
	_, _ = s.svcCtx.Dao.UserClient.UserUpdateUsername(ctx, &userpb.TLUserUpdateUsername{UserId: uid, Username: main})
	s.pushUsername(ctx, uid, main)
}

// attachCollectible - the collectible shows on the profile: as the main username when there is none,
// otherwise as an extra, non-editable one ("а также @name")
func (s *Service) attachCollectible(ctx context.Context, uid int64, name string) error {
	main := s.currentUsername(ctx, uid)
	if main == "" {
		return s.setUsername(ctx, uid, name)
	}
	if strings.EqualFold(main, name) {
		return nil
	}
	if _, err := s.db().Exec(ctx, `insert into username(username, peer_type, peer_id, editable, active, order2, deleted) values (?, 2, ?, 0, 1, ?, 0)
		on duplicate key update peer_type = 2, peer_id = values(peer_id), editable = 0, active = 1, order2 = values(order2), deleted = 0`, name, uid, time.Now().Unix()); err != nil {
		return err
	}
	s.flushUsernames(ctx, uid)
	return nil
}

// detachUsername - the name leaves the profile it is on (main or extra)
func (s *Service) detachUsername(ctx context.Context, uid int64, name string) {
	if strings.EqualFold(s.currentUsername(ctx, uid), name) {
		_ = s.setUsername(ctx, uid, "")
		return
	}
	if res, err := s.db().Exec(ctx, "delete from username where username = ? and peer_type = 2 and peer_id = ?", name, uid); err == nil {
		if n, _ := res.RowsAffected(); n > 0 {
			s.flushUsernames(ctx, uid)
		}
	}
}

func (s *Service) onProfile(ctx context.Context, uid int64, name string) bool {
	if strings.EqualFold(s.currentUsername(ctx, uid), name) {
		return true
	}
	var r struct {
		Id int64 `db:"peer_id"`
	}
	return s.db().QueryRowPartial(ctx, &r, "select peer_id from username where username = ? and peer_type = 2 and peer_id = ? and deleted = 0 limit 1", name, uid) == nil && r.Id != 0
}

// moveUsername - a collectible goes from seller to buyer
func (s *Service) moveUsername(ctx context.Context, name string, from, to int64) {
	s.detachUsername(ctx, from, name)
	_, _ = s.db().Exec(ctx, "update archer_collectible_usernames set owner_id = ? where username = ?", to, name)
	_, _ = s.db().Exec(ctx, "delete from archer_username_lots where username = ?", name)
	if err := s.attachCollectible(ctx, to, name); err != nil {
		logx.Errorf("username %s -> %d: %v", name, to, err)
	}
}

func (s *Service) marketNotify(ctx context.Context, uid int64, text string) {
	if marketBotId == 0 || uid == 0 {
		return
	}
	s.botSend(ctx, marketBotId, uid, text, nil, inlineMarkup([][]kbBtn{{{Text: "Открыть маркет", Url: "https://market.archergram.com/my?tab=usernames"}}}))
}

func (s *Service) loadLot(ctx context.Context, name string) *unameLot {
	var l unameLot
	if err := s.db().QueryRowPartial(ctx, &l, "select "+unameLotCols+" from archer_username_lots where username = ? limit 1", name); err != nil || l.Username == "" {
		return nil
	}
	return &l
}

// sellLot - pays the seller (minus 5%) and moves the username
func (s *Service) settleLot(ctx context.Context, l *unameLot, buyer, amount int64, kind string) {
	gain := amount - amount*unameFeePermille/1000
	s.gramMove(ctx, l.OwnerId, gain)
	s.logTx(ctx, l.OwnerId, buyer, gain, true, "sell", "@"+l.Username, 0)
	s.logTx(ctx, buyer, l.OwnerId, -amount, true, "buy", "@"+l.Username, 0)
	s.unameEvent(ctx, l.Username, kind, l.OwnerId, buyer, amount)
	s.moveUsername(ctx, l.Username, l.OwnerId, buyer)
	s.marketNotify(ctx, l.OwnerId, fmt.Sprintf("Имя @%s продано за %s. Вам зачислено %s (комиссия 5%%).", l.Username, gramText(amount), gramText(gain)))
	s.marketNotify(ctx, buyer, fmt.Sprintf("Коллекционное имя @%s теперь ваше и уже добавлено в ваш профиль.", l.Username))
}

func (s *Service) finishAuctions(ctx context.Context) {
	var lots []*unameLot
	_ = s.db().QueryRowsPartial(ctx, &lots, "select "+unameLotCols+" from archer_username_lots where kind = 'auction' and ends_at > 0 and ends_at <= ? limit 20", time.Now().Unix())
	for _, l := range lots {
		res, err := s.db().Exec(ctx, "delete from archer_username_lots where username = ? and ends_at = ?", l.Username, l.EndsAt)
		if err != nil {
			continue
		}
		if n, _ := res.RowsAffected(); n != 1 {
			continue
		}
		if l.TopBidder != 0 {
			s.settleLot(ctx, l, l.TopBidder, l.TopBid, "auction")
		}
	}
}

// ---------------------------------------------------------------- API

type unameIn struct {
	Username string  `json:"username"`
	Price    float64 `json:"price"`
	MinBid   float64 `json:"min_bid"`
	BuyNow   float64 `json:"buy_now"`
	Amount   float64 `json:"amount"`
}

func nanos(v float64) int64 { return int64(v*1e9 + 0.5) }

func (s *Service) marketUsernameAPI(ctx context.Context, w http.ResponseWriter, r *http.Request, action string) {
	uid := s.marketUser(r)
	if uid == 0 {
		marketErr(w, 401, "login", "Войдите через ArcherGram")
		return
	}
	var in unameIn
	_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in)
	name := strings.TrimPrefix(strings.TrimSpace(in.Username), "@")
	if !reUsername.MatchString(name) {
		marketErr(w, 400, "bad", "Неверное имя пользователя")
		return
	}
	var c struct {
		Owner int64 `db:"owner_id"`
	}
	owned := s.db().QueryRowPartial(ctx, &c, "select owner_id from archer_collectible_usernames where username = ? limit 1", name) == nil && c.Owner != 0
	mine := owned && c.Owner == uid
	l := s.loadLot(ctx, name)
	now := time.Now().Unix()

	switch action {
	case "convert":
		if owned {
			marketErr(w, 400, "exists", "Это имя уже коллекционное")
			return
		}
		if !strings.EqualFold(s.currentUsername(ctx, uid), name) {
			marketErr(w, 403, "not_yours", "Сделать коллекционным можно только своё текущее имя")
			return
		}
		if !archerpw.Has(ctx, uid) {
			marketErr(w, 403, "password", "Включите облачный пароль в ArcherGram: Настройки → Конфиденциальность → Облачный пароль")
			return
		}
		_, _ = s.db().Exec(ctx, "insert ignore into archer_collectible_usernames(username, owner_id, created) values (?, ?, ?)", s.currentUsername(ctx, uid), uid, now)
		s.unameEvent(ctx, name, "convert", 0, uid, 0)
	case "sell", "auction":
		if !mine {
			marketErr(w, 403, "not_yours", "Это имя вам не принадлежит")
			return
		}
		if l != nil && l.Bids > 0 {
			marketErr(w, 400, "bids", "На аукционе уже есть ставки")
			return
		}
		if action == "sell" {
			if in.Price < 1 {
				marketErr(w, 400, "price", "Минимальная цена — 1 GRAM")
				return
			}
			_, _ = s.db().Exec(ctx, "replace into archer_username_lots(username, owner_id, kind, price, created) values (?, ?, 'sale', ?, ?)", name, uid, nanos(in.Price), now)
		} else {
			if in.MinBid < 1 {
				marketErr(w, 400, "price", "Минимальная ставка — от 1 GRAM")
				return
			}
			if in.BuyNow > 0 && in.BuyNow <= in.MinBid {
				marketErr(w, 400, "price", "Цена мгновенной покупки должна быть больше минимальной ставки")
				return
			}
			_, _ = s.db().Exec(ctx, "replace into archer_username_lots(username, owner_id, kind, min_bid, buy_now, created) values (?, ?, 'auction', ?, ?, ?)", name, uid, nanos(in.MinBid), nanos(in.BuyNow), now)
		}
		s.unameEvent(ctx, name, "list", uid, 0, 0)
	case "cancel":
		if !mine || l == nil {
			marketErr(w, 400, "no_lot", "Имя не выставлено")
			return
		}
		if l.Bids > 0 {
			marketErr(w, 400, "bids", "После первой ставки аукцион отменить нельзя")
			return
		}
		_, _ = s.db().Exec(ctx, "delete from archer_username_lots where username = ?", name)
	case "assign":
		if !mine {
			marketErr(w, 403, "not_yours", "Это имя вам не принадлежит")
			return
		}
		if l != nil {
			marketErr(w, 400, "listed", "Снимите имя с продажи, чтобы назначить его")
			return
		}
		if err := s.attachCollectible(ctx, uid, name); err != nil {
			marketErr(w, 400, "assign", "Не удалось добавить имя в профиль")
			return
		}
	case "buy":
		if l == nil || l.Kind != "sale" {
			marketErr(w, 400, "no_lot", "Имя не продаётся")
			return
		}
		if l.OwnerId == uid {
			marketErr(w, 400, "own", "Это ваше имя")
			return
		}
		res, err := s.db().Exec(ctx, "delete from archer_username_lots where username = ? and kind = 'sale' and price = ?", name, l.Price)
		if err != nil {
			marketErr(w, 500, "error", "Ошибка, попробуйте ещё раз")
			return
		}
		if n, _ := res.RowsAffected(); n != 1 {
			marketErr(w, 409, "gone", "Имя уже купили")
			return
		}
		if !s.gramMove(ctx, uid, -l.Price) {
			_, _ = s.db().Exec(ctx, "insert ignore into archer_username_lots(username, owner_id, kind, price, created) values (?, ?, 'sale', ?, ?)", name, l.OwnerId, l.Price, l.Created)
			marketErr(w, 402, "balance", "Недостаточно GRAM на балансе ArcherGram")
			return
		}
		s.settleLot(ctx, l, uid, l.Price, "sale")
	case "bid":
		if l == nil || l.Kind != "auction" {
			marketErr(w, 400, "no_lot", "Аукциона нет")
			return
		}
		if l.OwnerId == uid {
			marketErr(w, 400, "own", "Нельзя делать ставки на своё имя")
			return
		}
		if l.EndsAt > 0 && l.EndsAt <= now {
			marketErr(w, 400, "ended", "Аукцион завершён")
			return
		}
		amount := nanos(in.Amount)
		min := l.MinBid
		if l.TopBid > 0 {
			min = l.TopBid + l.TopBid*unameMinStepPerml/1000
		}
		if amount < min {
			marketErr(w, 400, "low", "Минимальная ставка — "+gramText(min))
			return
		}
		if !s.gramMove(ctx, uid, -amount) {
			marketErr(w, 402, "balance", "Недостаточно GRAM на балансе ArcherGram")
			return
		}
		ends := l.EndsAt
		if ends == 0 {
			ends = now + unameAuctionLen
		} else if ends-now < unameSnipeWindow {
			ends = now + unameSnipeWindow
		}
		res, err := s.db().Exec(ctx, "update archer_username_lots set top_bid = ?, top_bidder = ?, bids = bids + 1, ends_at = ? where username = ? and top_bid = ? and bids = ?",
			amount, uid, ends, name, l.TopBid, l.Bids)
		if n, _ := res.RowsAffected(); err != nil || n != 1 {
			s.gramMove(ctx, uid, amount)
			marketErr(w, 409, "outbid", "Ставку только что перебили — обновите страницу")
			return
		}
		s.unameEvent(ctx, name, "bid", 0, uid, amount)
		s.logTx(ctx, uid, l.OwnerId, -amount, true, "bid", "@"+name, 0)
		if l.TopBidder != 0 {
			s.gramMove(ctx, l.TopBidder, l.TopBid)
			s.logTx(ctx, l.TopBidder, l.OwnerId, l.TopBid, true, "refund", "@"+name, 0)
			s.marketNotify(ctx, l.TopBidder, fmt.Sprintf("Вашу ставку на @%s перебили: новая ставка %s. %s вернулись на баланс.", name, gramText(amount), gramText(l.TopBid)))
		}
		s.marketNotify(ctx, l.OwnerId, fmt.Sprintf("Новая ставка на @%s: %s.", name, gramText(amount)))
		if l.BuyNow > 0 && amount >= l.BuyNow {
			if res, err := s.db().Exec(ctx, "delete from archer_username_lots where username = ?", name); err == nil {
				if n, _ := res.RowsAffected(); n == 1 {
					l.TopBid, l.TopBidder = amount, uid
					s.settleLot(ctx, l, uid, amount, "auction")
				}
			}
		}
	default:
		marketErr(w, 404, "not_found", "Неизвестное действие")
		return
	}
	marketJSON(w, 200, map[string]bool{"ok": true})
}

// GET usernames?status=auction|sale|sold&sort=price_desc|price|ending|new
func (s *Service) marketUsernameLots(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	status := q.Get("status")
	type row struct {
		Username string        `json:"username"`
		Status   string        `json:"status"`
		Lot      *unameLot     `json:"lot,omitempty"`
		Amount   int64         `json:"amount,omitempty"`
		Date     int64         `json:"date,omitempty"`
		Owner    interface{}   `json:"owner,omitempty"`
		Extra    []interface{} `json:"-"`
	}
	out := []row{}
	if status == "sold" {
		var ev []struct {
			Username string `db:"username"`
			Amount   int64  `db:"amount"`
			Date     int64  `db:"date"`
			To       int64  `db:"to_id"`
		}
		_ = s.db().QueryRowsPartial(ctx, &ev, "select username, amount, date, to_id from archer_username_events where kind in ('sale', 'auction') order by id desc limit 100")
		for _, e := range ev {
			out = append(out, row{Username: e.Username, Status: "sold", Amount: e.Amount, Date: e.Date, Owner: s.marketOwnerOf(ctx, e.To)})
		}
	} else {
		where := "1"
		if status == "auction" || status == "sale" {
			where = "kind = '" + status + "'"
		}
		order := "greatest(price, top_bid, min_bid) desc"
		switch q.Get("sort") {
		case "price":
			order = "greatest(price, top_bid, min_bid) asc"
		case "ending":
			order = "ends_at = 0, ends_at asc"
		case "new":
			order = "created desc"
		}
		var lots []*unameLot
		_ = s.db().QueryRowsPartial(ctx, &lots, "select "+unameLotCols+" from archer_username_lots where "+where+" order by "+order+" limit 100")
		for _, l := range lots {
			st := "on_sale"
			if l.Kind == "auction" {
				st = "on_auction"
			}
			out = append(out, row{Username: l.Username, Status: st, Lot: l, Owner: s.marketOwnerOf(ctx, l.OwnerId)})
		}
	}
	marketJSON(w, 200, map[string]interface{}{"usernames": out, "trading": marketTradingEnabled, "now": time.Now().Unix()})
}

// username page data: lot, events
func (s *Service) marketUsernameExtra(ctx context.Context, name string, uid int64) map[string]interface{} {
	res := map[string]interface{}{}
	if l := s.loadLot(ctx, name); l != nil {
		res["lot"] = l
		res["mine"] = l.OwnerId == uid
		res["leading"] = l.TopBidder != 0 && l.TopBidder == uid
	}
	var ev []struct {
		Kind   string `db:"kind"`
		From   int64  `db:"from_id"`
		To     int64  `db:"to_id"`
		Amount int64  `db:"amount"`
		Date   int64  `db:"date"`
	}
	_ = s.db().QueryRowsPartial(ctx, &ev, "select kind, from_id, to_id, amount, date from archer_username_events where username = ? order by id desc limit 50", name)
	list := []map[string]interface{}{}
	for _, e := range ev {
		m := map[string]interface{}{"kind": e.Kind, "amount": e.Amount, "date": e.Date}
		if e.To != 0 {
			m["to"] = s.marketOwnerOf(ctx, e.To)
		}
		list = append(list, m)
	}
	res["events"] = list
	return res
}

// my usernames: the current basic username + owned collectibles with their lots
func (s *Service) marketMyUsernames(ctx context.Context, uid int64) map[string]interface{} {
	cur := s.currentUsername(ctx, uid)
	var names []struct {
		Username string `db:"username"`
		Created  int64  `db:"created"`
	}
	_ = s.db().QueryRowsPartial(ctx, &names, "select username, created from archer_collectible_usernames where owner_id = ? order by created desc", uid)
	list := []map[string]interface{}{}
	curCollectible := false
	for _, n := range names {
		m := map[string]interface{}{"username": n.Username, "created": n.Created, "assigned": s.onProfile(ctx, uid, n.Username)}
		if strings.EqualFold(n.Username, cur) {
			curCollectible = true
		}
		if l := s.loadLot(ctx, n.Username); l != nil {
			m["lot"] = l
		}
		list = append(list, m)
	}
	res := map[string]interface{}{"collectibles": list, "password": archerpw.Has(ctx, uid)}
	if cur != "" && !curCollectible {
		res["basic"] = cur
	}
	return res
}

// FragmentGetCollectibleInfo
// fragment.getCollectibleInfo collectible:InputCollectible = fragment.CollectibleInfo;
// The "collectible username" sheet: when and for how much it was bought on ArcherGram Market (in GRAM)
func (s *Service) FragmentGetCollectibleInfo(ctx context.Context, in *mtproto.TLFragmentGetCollectibleInfo) (*mtproto.Fragment_CollectibleInfo, error) {
	name := strings.TrimPrefix(in.GetCollectible().GetUsername(), "@")
	var c struct {
		Created int64 `db:"created"`
	}
	if name == "" || s.db().QueryRowPartial(ctx, &c, "select created from archer_collectible_usernames where username = ? limit 1", name) != nil {
		return nil, mtproto.ErrUsernameNotOccupied
	}
	var e struct {
		Amount int64 `db:"amount"`
		Date   int64 `db:"date"`
	}
	date, amount := c.Created, int64(0)
	if s.db().QueryRowPartial(ctx, &e, "select amount, date from archer_username_events where username = ? and kind in ('sale', 'auction') order by id desc limit 1", name) == nil && e.Date > 0 {
		date, amount = e.Date, e.Amount
	}
	return mtproto.MakeTLFragmentCollectibleInfo(&mtproto.Fragment_CollectibleInfo{
		PurchaseDate:   int32(date),
		CryptoCurrency: "TON", // shown as GRAM by the app
		CryptoAmount:   amount,
		Url:            "https://market.archergram.com/username/" + name,
	}).To_Fragment_CollectibleInfo(), nil
}
