package service

// Stars and TON history ("All operations / Incoming / Outgoing" in the Stars screen), TON balance,
// the badges (verification icons) and the owner list with exclusions.

import (
	"bytes"
	"compress/gzip"
	"context"
	_ "embed"
	"fmt"
	"strconv"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/proto/mtproto/rpc/metadata"
	userpb "github.com/teamgram/teamgram-server/app/service/biz/user/user"
	"github.com/zeromicro/go-zero/core/logx"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

const systemUserId = 777000 // the "ArcherGram" service account: admin grants come from it

// logTx - one line of the Stars (ton=false) or TON (ton=true, nanotons) history
func (s *Service) logTx(ctx context.Context, userId, peerId, amount int64, ton bool, kind, title string, giftId int64) {
	t := 0
	if ton {
		t = 1
	}
	if _, err := s.db().Exec(ctx,
		"insert into archer_stars_tx(user_id, peer_id, amount, ton, kind, title, gift_id, date) values (?, ?, ?, ?, ?, ?, ?, ?)",
		userId, peerId, amount, t, kind, title, giftId, time.Now().Unix()); err != nil {
		logx.WithContext(ctx).Errorf("stars tx: %v", err)
	}
}

func (s *Service) tonBalance(ctx context.Context, userId int64) int64 {
	var b struct {
		Ton int64 `db:"ton_nanos"`
	}
	if err := s.db().QueryRowPartial(ctx, &b, "select ton_nanos from archer_stars_balance where user_id = ? limit 1", userId); err != nil {
		return 0
	}
	return b.Ton
}

func tonAmount(nanos int64) *mtproto.StarsAmount {
	return mtproto.MakeTLStarsTonAmount(&mtproto.StarsAmount{Amount: nanos}).To_StarsAmount()
}

type txDO struct {
	Id     int64  `db:"id"`
	PeerId int64  `db:"peer_id"`
	Amount int64  `db:"amount"`
	Kind   string `db:"kind"`
	Title  string `db:"title"`
	GiftId int64  `db:"gift_id"`
	Date   int32  `db:"date"`
}

// history - the user's operations, newest first; offset = id to continue below
func (s *Service) history(ctx context.Context, userId int64, ton, inbound, outbound bool, offset string, limit int32) ([]*mtproto.StarsTransaction, []*mtproto.User, string) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	q := "select id, peer_id, amount, kind, title, gift_id, date from archer_stars_tx where user_id = ? and ton = ?"
	t := 0
	if ton {
		t = 1
	}
	args := []interface{}{userId, t}
	if inbound && !outbound {
		q += " and amount > 0"
	} else if outbound && !inbound {
		q += " and amount < 0"
	}
	if off, err := strconv.ParseInt(offset, 10, 64); err == nil && off > 0 {
		q += " and id < ?"
		args = append(args, off)
	}
	q += fmt.Sprintf(" order by id desc limit %d", limit+1)
	var rows []txDO
	_ = s.db().QueryRowsPartial(ctx, &rows, q, args...)
	next := ""
	if len(rows) > int(limit) {
		rows = rows[:limit]
		next = strconv.FormatInt(rows[len(rows)-1].Id, 10)
	}
	out := []*mtproto.StarsTransaction{}
	peers := []int64{}
	seen := map[int64]bool{}
	for _, r := range rows {
		peerId := r.PeerId
		if peerId == 0 {
			peerId = systemUserId
		}
		if !seen[peerId] {
			seen[peerId] = true
			peers = append(peers, peerId)
		}
		amt := starsAmount(r.Amount)
		if ton {
			amt = tonAmount(r.Amount)
		}
		tx := &mtproto.StarsTransaction{
			Id:     strconv.FormatInt(r.Id, 10),
			Amount: amt,
			Date:   r.Date,
			Peer: mtproto.MakeTLStarsTransactionPeer(&mtproto.StarsTransactionPeer{
				Peer: mtproto.MakePeerUser(peerId),
			}).To_StarsTransactionPeer(),
			Gift:            r.Kind == "gift" || r.Kind == "convert",
			StargiftUpgrade: r.Kind == "upgrade",
		}
		if r.Title != "" {
			tx.Title = wrapperspb.String(r.Title)
		}
		out = append(out, mtproto.MakeTLStarsTransaction(tx).To_StarsTransaction())
	}
	users := []*mtproto.User{}
	if len(peers) > 0 {
		if m, err := s.svcCtx.Dao.UserClient.UserGetMutableUsers(ctx, &userpb.TLUserGetMutableUsers{Id: append(peers, userId)}); err == nil {
			users = m.GetUserListByIdList(userId, peers...)
		}
	}
	return out, users, next
}

func (s *Service) statusWithHistory(ctx context.Context, ton, inbound, outbound bool, offset string, limit int32) *mtproto.Payments_StarsStatus {
	md := metadata.RpcMetadataFromIncoming(ctx)
	var bal *mtproto.StarsAmount
	if ton {
		bal = tonAmount(s.tonBalance(ctx, md.UserId))
	} else {
		b := s.balance(ctx, md.UserId)
		if s.isOwner(ctx, md.UserId) {
			b = ownerUnlimited
		}
		bal = starsAmount(b)
	}
	hist, users, next := s.history(ctx, md.UserId, ton, inbound, outbound, offset, limit)
	st := &mtproto.Payments_StarsStatus{
		Balance_STARSAMOUNT: bal,
		History:             hist,
		Chats:               []*mtproto.Chat{},
		Users:               users,
	}
	if next != "" {
		st.NextOffset = wrapperspb.String(next)
	}
	return mtproto.MakeTLPaymentsStarsStatus(st).To_Payments_StarsStatus()
}

// ---------------------------------------------------------------- badges (verification icons)

//go:embed badge_dev_blue.json
var badgeDevBlue []byte

//go:embed badge_dev_white.json
var badgeDevWhite []byte

//go:embed badge_crown.json
var badgeCrown []byte

//go:embed badge_snowflake.json
var badgeSnowflake []byte

//go:embed badge_frozen.json
var badgeFrozen []byte

// the role badges (Lottie traced from the badge pictures, 512x512, a soft 2 s "breathing" loop)
//
//go:embed badge_owner_dev.json
var badgeOwnerDev []byte

//go:embed badge_verified.json
var badgeVerified []byte

//go:embed badge_official_bot.json
var badgeOfficialBot []byte

//go:embed badge_founder.json
var badgeFounder []byte

//go:embed badge_admin.json
var badgeAdmin []byte

// Badge - one icon the admin panel can give
type Badge struct {
	Key   string `json:"key"`
	Name  string `json:"name"`
	DocId int64  `json:"doc_id"`
}

var badgeDefs = []struct {
	key, name string
	data      *[]byte
}{
	{"dev_blue", "Разработчик (синий)", &badgeDevBlue},
	{"dev_white", "Разработчик (белый)", &badgeDevWhite},
	{"crown", "Владелец (корона)", &badgeCrown},
	{"frozen_spin", "Заморожен (снежинка)", &badgeFrozen},
	{"snowflake", "Снежинка: заморожен / удалён", &badgeSnowflake},
	{"owner_dev", "Владелец и разработчик", &badgeOwnerDev},
	{"verified", "Verified", &badgeVerified},
	{"official_bot", "Официальный бот", &badgeOfficialBot},
	{"founder", "Основатель", &badgeFounder},
	{"admin", "Администратор", &badgeAdmin},
}

// ensureBadges - the badge animations as documents (TGS = gzipped Lottie JSON), served like gift animations
func (s *Service) ensureBadgesTGS(ctx context.Context) []Badge {
	out := []Badge{}
	if s.gc == nil || s.gc.minio == nil {
		return out
	}
	for _, b := range badgeDefs {
		key := "badge:" + b.key
		if d := s.gc.cachedDoc(ctx, key); d != nil {
			out = append(out, Badge{b.key, b.name, d.DocumentId})
			continue
		}
		var z bytes.Buffer
		w := gzip.NewWriter(&z)
		_, _ = w.Write(*b.data)
		_ = w.Close()
		id := docIdFor(key)
		if _, err := s.gc.minio.PutObject(ctx, s.gc.bucket, fmt.Sprintf("%d.dat", id), bytes.NewReader(z.Bytes()), int64(z.Len()),
			minio.PutObjectOptions{ContentType: "application/x-tgsticker"}); err != nil {
			logx.Errorf("badge %s: %v", b.key, err)
			continue
		}
		_, _ = s.db().Exec(ctx, "insert ignore into archer_tg_docs(doc_key, document_id, access_hash, doc_size, created) values (?, ?, ?, ?, ?)",
			key, id, int64(storageUnknown)<<32|int64(id&0x7fffffff), z.Len(), time.Now().Unix())
		out = append(out, Badge{b.key, b.name, id})
	}
	return out
}

// ---------------------------------------------------------------- owners

// ownerSQL - users that have the founder's rights: a bot number of the founder and not excluded in the admin panel
const ownerSQL = "select u.id from users u join archer_owner_phones p on p.phone = u.phone where u.phone not in (select phone from archer_owner_excluded)"
