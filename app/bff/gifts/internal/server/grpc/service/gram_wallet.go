package service

// ArcherGram wallet ("Деньги"): the card, receive (address / QR), send GRAM to another account, transfer history.
// GRAM is ArcherGram's internal currency (archer_stars_balance.ton_nanos), so transfers happen inside the server.
//
//   GET  /gram/api/wallet?t=<token>   {balance, address, tx:[{id,peer,name,username,amount,title,date}]}
//   POST /gram/api/send?t=<token>     {to: "@username" | "id" | address, gram: 1.5}  -> {ok, balance, to_name}

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/teamgram/proto/mtproto"
	syncpb "github.com/teamgram/teamgram-server/app/messenger/sync/sync"
	"github.com/zeromicro/go-zero/core/logx"
)

// walletAddress - the same algorithm as the app (ArcherWalletCard.addressFor)
func walletAddress(userId int64) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("archergram:gram:%d", userId)))
	raw := make([]byte, 36)
	raw[0], raw[1] = 0x51, 0x00
	copy(raw[2:], h[:])
	raw[34], raw[35] = h[30], h[31]
	return base64.RawURLEncoding.EncodeToString(raw)
}

// gramUserT - the user of a request: the cookie of the top-up page or the app's token (?t=)
func (s *Service) gramUserT(r *http.Request) (int64, bool) {
	if t := r.URL.Query().Get("t"); t != "" {
		return adminVerify(t)
	}
	return s.gramUser(r)
}

func (s *Service) walletPeerName(ctx context.Context, id int64) (name, username string) {
	var u struct {
		First string `db:"first_name"`
		Last  string `db:"last_name"`
	}
	if err := s.db().QueryRowPartial(ctx, &u, "select first_name, last_name from users where id = ? limit 1", id); err == nil {
		name = strings.TrimSpace(u.First + " " + u.Last)
	}
	var n struct {
		U string `db:"username"`
	}
	if err := s.db().QueryRowPartial(ctx, &n, "select username from username where peer_type = 2 and peer_id = ? and deleted = 0 limit 1", id); err == nil {
		username = n.U
	}
	if id == systemUserId || id == 0 {
		name = "ArcherGram"
	}
	return
}

func (s *Service) walletInfo(ctx context.Context, uid int64) map[string]interface{} {
	addr := walletAddress(uid)
	_, _ = s.db().Exec(ctx, "create table if not exists archer_wallet_addr(addr varchar(64) primary key, user_id bigint not null, key(user_id)) default charset=utf8mb4")
	_, _ = s.db().Exec(ctx, "insert ignore into archer_wallet_addr(addr, user_id) values (?, ?)", addr, uid)
	var rows []txDO
	_ = s.db().QueryRowsPartial(ctx, &rows, "select id, peer_id, amount, kind, title, gift_id, date from archer_stars_tx where user_id = ? and ton = 1 order by id desc limit 60", uid)
	tx := make([]map[string]interface{}, 0, len(rows))
	for _, r := range rows {
		name, un := s.walletPeerName(ctx, r.PeerId)
		tx = append(tx, map[string]interface{}{"id": r.Id, "peer": r.PeerId, "name": name, "username": un, "amount": r.Amount, "kind": r.Kind, "title": r.Title, "date": r.Date})
	}
	return map[string]interface{}{"balance": s.tonBalance(ctx, uid), "address": addr, "tx": tx}
}

func (s *Service) walletResolve(ctx context.Context, to string) int64 {
	to = strings.TrimSpace(to)
	if to == "" {
		return 0
	}
	if len(to) > 30 { // an address
		var a struct {
			U int64 `db:"user_id"`
		}
		if err := s.db().QueryRowPartial(ctx, &a, "select user_id from archer_wallet_addr where addr = ? limit 1", strings.ReplaceAll(to, " ", "")); err == nil {
			return a.U
		}
		return 0
	}
	if id, err := strconv.ParseInt(to, 10, 64); err == nil && id > 0 {
		var c struct {
			C int32 `db:"c"`
		}
		_ = s.db().QueryRowPartial(ctx, &c, "select count(*) c from users where id = ? and deleted = 0", id)
		if c.C > 0 {
			return id
		}
		return 0
	}
	var u struct {
		Id int64 `db:"peer_id"`
	}
	if err := s.db().QueryRowPartial(ctx, &u, "select peer_id from username where username = ? and peer_type = 2 and deleted = 0 limit 1", strings.TrimPrefix(to, "@")); err == nil {
		return u.Id
	}
	return 0
}

func (s *Service) walletSend(ctx context.Context, uid int64, to string, gram float64) (map[string]interface{}, string) {
	nanos := int64(math.Round(gram * 1e9))
	if nanos < 100_000_000 || nanos > 1_000_000_000_000_000 {
		return nil, "amount"
	}
	rid := s.walletResolve(ctx, to)
	if rid == 0 {
		return nil, "recipient"
	}
	if rid == uid {
		return nil, "self"
	}
	res, err := s.db().Exec(ctx, "update archer_stars_balance set ton_nanos = ton_nanos - ? where user_id = ? and ton_nanos >= ?", nanos, uid, nanos)
	if err != nil {
		return nil, "internal"
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, "balance"
	}
	if _, err := s.db().Exec(ctx, "insert into archer_stars_balance(user_id, balance, ton_nanos) values (?, 0, ?) on duplicate key update ton_nanos = ton_nanos + values(ton_nanos)", rid, nanos); err != nil {
		_, _ = s.db().Exec(ctx, "update archer_stars_balance set ton_nanos = ton_nanos + ? where user_id = ?", nanos, uid)
		logx.WithContext(ctx).Errorf("wallet send: credit %d: %v", rid, err)
		return nil, "internal"
	}
	s.logTx(ctx, uid, rid, -nanos, true, "transfer", "Исходящий перевод", 0)
	s.logTx(ctx, rid, uid, nanos, true, "transfer", "Входящий перевод", 0)
	for _, id := range []int64{uid, rid} {
		if s.svcCtx.Dao.SyncClient != nil {
			_, _ = s.svcCtx.Dao.SyncClient.SyncPushUpdates(ctx, &syncpb.TLSyncPushUpdates{
				UserId: id,
				Updates: mtproto.MakeUpdatesByUpdates(mtproto.MakeTLUpdateStarsBalance(&mtproto.Update{
					Balance_STARSAMOUNT: tonAmount(s.tonBalance(ctx, id))}).To_Update()),
			})
		}
	}
	name, _ := s.walletPeerName(ctx, rid)
	from, _ := s.walletPeerName(ctx, uid)
	if marketBotId != 0 {
		s.botSend(ctx, marketBotId, rid, fmt.Sprintf("Вам перевели %s GRAM от %s.", strconv.FormatFloat(float64(nanos)/1e9, 'f', -1, 64), from), nil, nil)
	}
	logx.WithContext(ctx).Infof("wallet: %d -> %d: %d nanos", uid, rid, nanos)
	return map[string]interface{}{"ok": true, "balance": s.tonBalance(ctx, uid), "to_name": name}, ""
}

// gramWalletAPI - "wallet" and "send" of /gram/api/
func (s *Service) gramWalletAPI(w http.ResponseWriter, r *http.Request, action string) bool {
	if action != "wallet" && action != "send" {
		return false
	}
	uid, ok := s.gramUserT(r)
	if !ok {
		gramJSON(w, 401, map[string]string{"error": "login"})
		return true
	}
	ctx := r.Context()
	if action == "wallet" {
		gramJSON(w, 200, s.walletInfo(ctx, uid))
		return true
	}
	if r.Method != http.MethodPost {
		gramJSON(w, 405, map[string]string{"error": "method"})
		return true
	}
	var in struct {
		To   string  `json:"to"`
		Gram float64 `json:"gram"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in)
	out, e := s.walletSend(ctx, uid, in.To, in.Gram)
	if e != "" {
		gramJSON(w, 400, map[string]string{"error": e})
		return true
	}
	gramJSON(w, 200, out)
	return true
}
