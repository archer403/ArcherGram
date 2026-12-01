package service

// Gift crafting (like Telegram): up to 4 unique gifts of one collection are melted into a new, "crafted" gift.
// The chance of every gift comes from the rarity of its attributes (permille); the chances add up (max 100%).
// Success: the gifts are replaced by one crafted gift with the best attributes of the inputs.
// Failure: the gifts are lost and the app gets updateStarGiftCraftFail.

import (
	"context"
	"fmt"
	"math/rand"
	"strconv"
	"time"

	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/proto/mtproto/rpc/metadata"
	msgpb "github.com/teamgram/teamgram-server/app/messenger/msg/msg/msg"
	userpb "github.com/teamgram/teamgram-server/app/service/biz/user/user"
	"github.com/zeromicro/go-zero/core/logx"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

func (s *Service) craftInit() {
	_, _ = s.db().Exec(context.Background(), "alter table archer_unique_gifts add column crafted tinyint not null default 0")
}

// craftChance - the permille chance one gift adds: rarer attributes (small permille) give more
func craftChance(u *uniqueDO) int32 {
	sum := int32(u.ModelPermille + u.PatternPermille + u.BackdropPermille)
	c := 150 + (3000-sum)/30 // 150..250
	if c < 50 {
		c = 50
	}
	return c
}

func (s *Service) isCrafted(ctx context.Context, id int64) bool {
	var r struct {
		C int32 `db:"c"`
	}
	_ = s.db().QueryRowPartial(ctx, &r, "select crafted c from archer_unique_gifts where id = ?", id)
	return r.C != 0
}

func (s *Service) PaymentsGetCraftStarGifts(ctx context.Context, in *mtproto.TLPaymentsGetCraftStarGifts) (*mtproto.Payments_SavedStarGifts, error) {
	md := metadata.RpcMetadataFromIncoming(ctx)
	limit := in.GetLimit()
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	offset, _ := strconv.Atoi(in.GetOffset())
	where := "s.owner_id = ? and s.unique_id <> 0 and u.gift_id = ?"
	var cnt struct {
		C int32 `db:"c"`
	}
	_ = s.db().QueryRowPartial(ctx, &cnt, "select count(*) c from archer_saved_gifts s join archer_unique_gifts u on u.id = s.unique_id where "+where, md.UserId, in.GetGiftId())
	var rows []savedDO
	err := s.db().QueryRowsPartial(ctx, &rows,
		"select s.id, s.owner_id, s.from_id, s.gift_id, s.message, s.name_hidden, s.unsaved, s.date, s.msg_id, s.pinned, s.unique_id, s.prepaid_upgrade from archer_saved_gifts s join archer_unique_gifts u on u.id = s.unique_id where "+where+" order by s.id desc limit ? offset ?",
		md.UserId, in.GetGiftId(), limit, offset)
	if err != nil {
		logx.WithContext(ctx).Errorf("payments.getCraftStarGifts - %v", err)
		return nil, mtproto.ErrInternalServerError
	}
	list, userIds := s.buildSavedGifts(ctx, md.UserId, md.UserId, rows)
	users := []*mtproto.User{}
	if len(userIds) > 0 {
		if mUsers, err := s.svcCtx.Dao.UserClient.UserGetMutableUsers(ctx, &userpb.TLUserGetMutableUsers{Id: userIds}); err == nil {
			users = mUsers.GetUserListByIdList(md.UserId, userIds...)
		}
	}
	res := &mtproto.Payments_SavedStarGifts{Count: cnt.C, Gifts: list, Chats: []*mtproto.Chat{}, Users: users}
	if next := offset + len(rows); int32(next) < cnt.C {
		res.NextOffset = wrapperspb.String(strconv.Itoa(next))
	}
	return mtproto.MakeTLPaymentsSavedStarGifts(res).To_Payments_SavedStarGifts(), nil
}

func (s *Service) PaymentsCraftStarGift(ctx context.Context, in *mtproto.TLPaymentsCraftStarGift) (*mtproto.Updates, error) {
	md := metadata.RpcMetadataFromIncoming(ctx)
	if n := len(in.GetStargift()); n < 1 || n > 4 {
		return nil, status.Error(mtproto.ErrBadRequest, "STARGIFT_CRAFT_COUNT_INVALID")
	}
	var saved []int64
	var gifts []*uniqueDO
	seen := map[int64]bool{}
	for _, ref := range in.GetStargift() {
		id := s.savedGiftId(ctx, md.UserId, ref, 0)
		if id == 0 || seen[id] {
			return nil, errSavedGiftInvalid
		}
		seen[id] = true
		var sv savedDO
		if err := s.db().QueryRowPartial(ctx, &sv, "select id, owner_id, from_id, gift_id, message, name_hidden, unsaved, date, msg_id, pinned, unique_id, prepaid_upgrade from archer_saved_gifts where id = ? limit 1", id); err != nil || sv.OwnerId != md.UserId || sv.UniqueId == 0 {
			return nil, errSavedGiftInvalid
		}
		u, err := s.loadUnique(ctx, "id = ?", sv.UniqueId)
		if err != nil || u == nil || u.OwnerId != md.UserId {
			return nil, errSavedGiftInvalid
		}
		if len(gifts) > 0 && gifts[0].GiftId != u.GiftId {
			return nil, status.Error(mtproto.ErrBadRequest, "STARGIFT_CRAFT_COLLECTION_INVALID")
		}
		saved = append(saved, id)
		gifts = append(gifts, u)
	}
	chance := int32(0)
	for _, u := range gifts {
		chance += craftChance(u)
	}
	if chance > 1000 {
		chance = 1000
	}
	if rand.Int31n(1000) >= chance {
		// failure: the gifts burn
		for i, u := range gifts {
			_, _ = s.db().Exec(ctx, "delete from archer_unique_gifts where id = ?", u.Id)
			_, _ = s.db().Exec(ctx, "delete from archer_saved_gifts where id = ?", saved[i])
		}
		logx.WithContext(ctx).Infof("craft: user %d lost %d gifts (chance %d)", md.UserId, len(gifts), chance)
		return mtproto.MakeUpdatesByUpdates(mtproto.MakeTLUpdateStarGiftCraftFail(&mtproto.Update{}).To_Update()), nil
	}
	// success: the rarest attributes of the inputs, a new number
	best := *gifts[0]
	for _, u := range gifts[1:] {
		if u.ModelPermille < best.ModelPermille {
			best.ModelName, best.ModelPermille = u.ModelName, u.ModelPermille
		}
		if u.PatternPermille < best.PatternPermille {
			best.PatternName, best.PatternPermille = u.PatternName, u.PatternPermille
		}
		if u.BackdropPermille < best.BackdropPermille {
			best.BackdropName, best.BackdropId, best.CenterColor, best.EdgeColor, best.PatternColor, best.TextColor, best.BackdropPermille =
				u.BackdropName, u.BackdropId, u.CenterColor, u.EdgeColor, u.PatternColor, u.TextColor, u.BackdropPermille
		}
	}
	var mx struct {
		N int32 `db:"n"`
	}
	_ = s.db().QueryRowPartial(ctx, &mx, "select coalesce(max(num),0) n from archer_unique_gifts where gift_id = ?", best.GiftId)
	best.Id, best.Num, best.OwnerId, best.SavedId, best.Created = rand.Int63n(1<<62)+1, mx.N+1, md.UserId, saved[0], int32(time.Now().Unix())
	best.Slug = uniqueSlug(best.Title, best.Num)
	for _, u := range gifts {
		_, _ = s.db().Exec(ctx, "delete from archer_unique_gifts where id = ?", u.Id)
	}
	for _, id := range saved[1:] {
		_, _ = s.db().Exec(ctx, "delete from archer_saved_gifts where id = ?", id)
	}
	if _, err := s.db().Exec(ctx, "insert into archer_unique_gifts ("+uniqueCols+", crafted) values (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1)",
		best.Id, best.GiftId, best.Num, best.Slug, best.Title, best.OwnerId, best.SavedId, best.ModelName, best.ModelPermille, best.PatternName, best.PatternPermille,
		best.BackdropName, best.BackdropId, best.CenterColor, best.EdgeColor, best.PatternColor, best.TextColor, best.BackdropPermille, best.Created); err != nil {
		logx.WithContext(ctx).Errorf("craft: %v", err)
		return nil, mtproto.ErrInternalServerError
	}
	_, _ = s.db().Exec(ctx, "update archer_saved_gifts set unique_id = ?, prepaid_upgrade = 0 where id = ?", best.Id, saved[0])
	message := mtproto.MakeTLMessageService(&mtproto.Message{
		Out: true, FromId: mtproto.MakePeerUser(md.UserId), PeerId: mtproto.MakePeerUser(md.UserId), Date: int32(time.Now().Unix()),
		Action: mtproto.MakeTLMessageActionStarGiftUnique(&mtproto.MessageAction{Upgrade: true, Saved: true, Gift: s.makeUniqueGift(ctx, &best)}).To_MessageAction(),
	}).To_Message()
	upd, err := s.svcCtx.Dao.MsgClient.MsgSendMessageV2(ctx, &msgpb.TLMsgSendMessageV2{
		UserId: md.UserId, AuthKeyId: md.PermAuthKeyId, PeerType: mtproto.PEER_USER, PeerId: md.UserId,
		Message: []*msgpb.OutboxMessage{msgpb.MakeTLOutboxMessage(&msgpb.OutboxMessage{NoWebpage: true, RandomId: rand.Int63(), Message: message}).To_OutboxMessage()},
	})
	if err != nil {
		return mtproto.MakeUpdatesByUpdates(), nil
	}
	return upd, nil
}

var _ = fmt.Sprintf
