package service

// Trading of collectible gifts: transfer to another user, a resale price (Stars or GRAM) and buying a listed gift.
// Shared by the Android client (payments.transferStarGift / payments.updateStarGiftPrice) and ArcherGram Market.
//
// Safety: ownership is checked on the server; the owner change is one conditional UPDATE (owner + price must still
// match), so a gift can never be sold twice; the buyer is charged first and refunded if the gift is gone.

import (
	"context"
	"errors"
	"math/rand"
	"time"

	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/proto/mtproto/rpc/metadata"
	msgpb "github.com/teamgram/teamgram-server/app/messenger/msg/msg/msg"
	"github.com/zeromicro/go-zero/core/logx"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

const resaleSellerPermille = 800 // the seller gets 80% (shown by the client as "you will receive")

var (
	errNotOwner        = status.Error(mtproto.ErrBadRequest, "STARGIFT_OWNER_INVALID")
	errNotUnique       = status.Error(mtproto.ErrBadRequest, "STARGIFT_NOT_UNIQUE")
	errPeerInvalid     = status.Error(mtproto.ErrBadRequest, "PEER_ID_INVALID")
	errResellAmount    = status.Error(mtproto.ErrBadRequest, "STARGIFT_RESELL_AMOUNT_INVALID")
	errNotForSale      = status.Error(mtproto.ErrBadRequest, "STARGIFT_NOT_FOR_SALE")
	errPriceChanged    = status.Error(mtproto.ErrBadRequest, "STARGIFT_RESELL_PRICE_CHANGED")
	errGramTooLow      = status.Error(mtproto.ErrBadRequest, "BALANCE_TOO_LOW")
	errBuyOwnGift      = status.Error(mtproto.ErrBadRequest, "STARGIFT_BUY_OWN")
	errTradeNotAllowed = errors.New("trade not allowed")
)

type resellDO struct {
	Amount int64 `db:"resell_amount"`
	Ton    bool  `db:"resell_ton"`
}

func (s *Service) resellOf(ctx context.Context, uniqueId int64) resellDO {
	var r resellDO
	_ = s.db().QueryRowPartial(ctx, &r, "select resell_amount, resell_ton from archer_unique_gifts where id = ? limit 1", uniqueId)
	return r
}

// resellAmounts - the price list of a listed collectible as the client expects it
func resellAmounts(r resellDO) []*mtproto.StarsAmount {
	if r.Amount <= 0 {
		return nil
	}
	if r.Ton {
		return []*mtproto.StarsAmount{tonAmount(r.Amount)}
	}
	return []*mtproto.StarsAmount{starsAmount(r.Amount)}
}

func (s *Service) giftHistory(ctx context.Context, uniqueId int64, kind string, from, to, amount int64, ton bool) {
	_, _ = s.db().Exec(ctx, "insert into archer_gift_history(unique_id, kind, from_id, to_id, amount, ton, date) values (?, ?, ?, ?, ?, ?, ?)",
		uniqueId, kind, from, to, amount, ton, time.Now().Unix())
}

// ownedUnique - the collectible behind a saved gift of the current user
func (s *Service) ownedUnique(ctx context.Context, userId int64, in *mtproto.InputSavedStarGift, legacyMsgId int32) (*uniqueDO, error) {
	savedId := s.savedGiftId(ctx, userId, in, legacyMsgId)
	if savedId == 0 {
		return nil, errSavedGiftInvalid
	}
	var sv struct {
		UniqueId int64 `db:"unique_id"`
	}
	if err := s.db().QueryRowPartial(ctx, &sv, "select unique_id from archer_saved_gifts where id = ? and owner_id = ? limit 1", savedId, userId); err != nil {
		return nil, errSavedGiftInvalid
	}
	if sv.UniqueId == 0 {
		return nil, errNotUnique
	}
	u, err := s.loadUnique(ctx, "id = ?", sv.UniqueId)
	if err != nil || u == nil {
		return nil, errNotUnique
	}
	if u.OwnerId != userId {
		return nil, errNotOwner
	}
	return u, nil
}

// PaymentsUpdateStarGiftPrice - put a collectible on sale (Stars or GRAM) or take it off sale (amount 0)
func (s *Service) PaymentsUpdateStarGiftPrice(ctx context.Context, in *mtproto.TLPaymentsUpdateStarGiftPrice) (*mtproto.Updates, error) {
	md := metadata.RpcMetadataFromIncoming(ctx)
	u, err := s.ownedUnique(ctx, md.UserId, in.GetStargift(), 0)
	if err != nil {
		return nil, err
	}
	amount, ton := in.GetResellStars(), false
	if a := in.GetResellAmount(); a != nil {
		amount = a.GetAmount()
		ton = a.GetPredicateName() == mtproto.Predicate_starsTonAmount
	}
	if amount < 0 || amount > 1_000_000_000_000_000 {
		return nil, errResellAmount
	}
	if _, err = s.db().Exec(ctx, "update archer_unique_gifts set resell_amount = ?, resell_ton = ? where id = ? and owner_id = ?",
		amount, ton, u.Id, md.UserId); err != nil {
		return nil, mtproto.ErrInternalServerError
	}
	kind := "list"
	if amount == 0 {
		kind = "unlist"
	}
	s.giftHistory(ctx, u.Id, kind, md.UserId, 0, amount, ton)
	return mtproto.MakeTLUpdates(&mtproto.Updates{Updates: []*mtproto.Update{}, Users: []*mtproto.User{}, Chats: []*mtproto.Chat{},
		Date: int32(time.Now().Unix())}).To_Updates(), nil
}

func inputPeerUserId(p *mtproto.InputPeer, u *mtproto.InputUser) int64 {
	if p != nil {
		switch p.GetPredicateName() {
		case mtproto.Predicate_inputPeerUser, mtproto.Predicate_inputPeerUserFromMessage:
			return p.GetUserId()
		}
	}
	if u != nil && u.GetPredicateName() == mtproto.Predicate_inputUser {
		return u.GetUserId()
	}
	return 0
}

// PaymentsTransferStarGift - give a collectible to another user (free in ArcherGram)
func (s *Service) PaymentsTransferStarGift(ctx context.Context, in *mtproto.TLPaymentsTransferStarGift) (*mtproto.Updates, error) {
	md := metadata.RpcMetadataFromIncoming(ctx)
	u, err := s.ownedUnique(ctx, md.UserId, in.GetStargift(), in.GetMsgId())
	if err != nil {
		return nil, err
	}
	to := inputPeerUserId(in.GetToId_INPUTPEER(), in.GetToId_INPUTUSER())
	if to == 0 || to == md.UserId || s.marketOwnerOf(ctx, to) == nil {
		return nil, errPeerInvalid
	}
	if err = s.moveUnique(ctx, u, md.UserId, to, 0, false); err != nil {
		return nil, err
	}
	s.giftHistory(ctx, u.Id, "transfer", md.UserId, to, 0, false)
	return s.deliverUnique(ctx, md.UserId, md.PermAuthKeyId, to, u, &mtproto.MessageAction{Transferred: true, Saved: true})
}

// moveUnique - the owner change itself: conditional, so a concurrent sale / transfer cannot both succeed
func (s *Service) moveUnique(ctx context.Context, u *uniqueDO, from, to int64, priceMustBe int64, ton bool) error {
	res, err := s.db().Exec(ctx, `update archer_unique_gifts set owner_id = ?, resell_amount = 0, resell_ton = 0
		where id = ? and owner_id = ? and resell_amount = ? and resell_ton = ?`, to, u.Id, from, priceMustBe, ton)
	if err != nil {
		return mtproto.ErrInternalServerError
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errPriceChanged
	}
	// the recipient's saved gift (shown on the profile), the old one goes away
	now := time.Now().Unix()
	if r, err := s.db().Exec(ctx, "insert into archer_saved_gifts(owner_id, from_id, gift_id, message, name_hidden, unsaved, date, unique_id) values (?, ?, ?, '', 0, 0, ?, ?)",
		to, from, u.GiftId, now, u.Id); err == nil {
		if id, _ := r.LastInsertId(); id > 0 {
			_, _ = s.db().Exec(ctx, "update archer_unique_gifts set saved_id = ? where id = ?", id, u.Id)
			u.SavedId = id
		}
	}
	_, _ = s.db().Exec(ctx, "delete from archer_saved_gifts where owner_id = ? and unique_id = ?", from, u.Id)
	// the previous owner can no longer wear it
	var w struct {
		N int64 `db:"n"`
	}
	if s.db().QueryRowPartial(ctx, &w, "select count(*) n from archer_user_collectible where user_id = ? and collectible_id = ?", from, u.Id) == nil && w.N > 0 {
		_, _ = s.db().Exec(ctx, "delete from archer_user_collectible where user_id = ? and collectible_id = ?", from, u.Id)
		_ = s.setStatusDocument(ctx, from, 0, 0)
	}
	u.OwnerId = to
	return nil
}

// deliverUnique - the "collectible gift" message in the chat between the old and the new owner
func (s *Service) deliverUnique(ctx context.Context, from, authKeyId, to int64, u *uniqueDO, action *mtproto.MessageAction) (*mtproto.Updates, error) {
	action.Gift = s.makeUniqueGift(ctx, u)
	action.FromId = mtproto.MakePeerUser(from)
	message := mtproto.MakeTLMessageService(&mtproto.Message{
		Out: true, FromId: mtproto.MakePeerUser(from), PeerId: mtproto.MakePeerUser(to), Date: int32(time.Now().Unix()),
		Action: mtproto.MakeTLMessageActionStarGiftUnique(action).To_MessageAction(),
	}).To_Message()
	randomId := rand.Int63()
	out := msgpb.MakeTLOutboxMessage(&msgpb.OutboxMessage{NoWebpage: true, RandomId: randomId, Message: message}).To_OutboxMessage()
	var upd *mtproto.Updates
	var err error
	if authKeyId != 0 {
		upd, err = s.svcCtx.Dao.MsgClient.MsgSendMessageV2(ctx, &msgpb.TLMsgSendMessageV2{
			UserId: from, AuthKeyId: authKeyId, PeerType: mtproto.PEER_USER, PeerId: to, Message: []*msgpb.OutboxMessage{out},
		})
	} else {
		_, err = s.svcCtx.Dao.MsgClient.MsgPushUserMessage(ctx, &msgpb.TLMsgPushUserMessage{
			UserId: from, AuthKeyId: 0, PeerType: mtproto.PEER_USER, PeerId: to, PushType: 1, Message: out,
		})
		upd = mtproto.MakeTLUpdates(&mtproto.Updates{Updates: []*mtproto.Update{}, Users: []*mtproto.User{}, Chats: []*mtproto.Chat{},
			Date: int32(time.Now().Unix())}).To_Updates()
	}
	if err != nil {
		logx.WithContext(ctx).Errorf("deliver collectible: %v", err)
		// the ownership already changed: the gift is on the new owner's profile anyway
		return mtproto.MakeTLUpdates(&mtproto.Updates{Updates: []*mtproto.Update{}, Users: []*mtproto.User{}, Chats: []*mtproto.Chat{},
			Date: int32(time.Now().Unix())}).To_Updates(), nil
	}
	go s.rememberGiftMsgId(to, randomId, u.SavedId)
	return upd, nil
}

// buyUnique - buy a listed collectible for its price (Stars or GRAM); the seller receives 80%
func (s *Service) buyUnique(ctx context.Context, buyer, authKeyId int64, u *uniqueDO, expectAmount int64, expectTon bool) error {
	_, err := s.buyUniqueFor(ctx, buyer, 0, buyer, u, expectAmount, expectTon)
	return err
}

// buyUniqueFor - buyer pays, the collectible goes to recipient (the buyer or a friend it is bought for)
// authKeyId != 0: the purchase message is sent from the buyer's session and its updates are returned
func (s *Service) buyUniqueFor(ctx context.Context, buyer, authKeyId, recipient int64, u *uniqueDO, expectAmount int64, expectTon bool) (*mtproto.Updates, error) {
	r := s.resellOf(ctx, u.Id)
	if r.Amount <= 0 {
		return nil, errNotForSale
	}
	if r.Amount != expectAmount || r.Ton != expectTon {
		return nil, errPriceChanged
	}
	seller := u.OwnerId
	if seller == buyer {
		return nil, errBuyOwnGift
	}
	col := "balance"
	if r.Ton {
		col = "ton_nanos"
	}
	free := s.isOwner(ctx, buyer) // the founder's purchases are not charged, like their gifts
	if !free {
		res, err := s.db().Exec(ctx, "update archer_stars_balance set "+col+" = "+col+" - ? where user_id = ? and "+col+" >= ?", r.Amount, buyer, r.Amount)
		if err != nil {
			return nil, mtproto.ErrInternalServerError
		}
		if n, _ := res.RowsAffected(); n == 0 {
			if r.Ton {
				return nil, errGramTooLow
			}
			return nil, errBalanceTooLow
		}
	}
	if err := s.moveUnique(ctx, u, seller, recipient, r.Amount, r.Ton); err != nil {
		if !free {
			_, _ = s.db().Exec(ctx, "update archer_stars_balance set "+col+" = "+col+" + ? where user_id = ?", r.Amount, buyer)
		}
		return nil, err
	}
	gain := r.Amount * resaleSellerPermille / 1000
	_, _ = s.db().Exec(ctx, "insert into archer_stars_balance(user_id, "+col+") values (?, ?) on duplicate key update "+col+" = "+col+" + values("+col+")", seller, gain)
	s.giftHistory(ctx, u.Id, "sale", seller, buyer, r.Amount, r.Ton)
	s.logTx(ctx, buyer, seller, -r.Amount, r.Ton, "buy", u.Title, u.GiftId)
	s.logTx(ctx, seller, buyer, gain, r.Ton, "sell", u.Title, u.GiftId)
	ra := resellAmounts(r)
	if recipient == buyer {
		if authKeyId != 0 {
			// in the app: "You bought this gift for N Stars" in the chat with the seller
			upd, _ := s.deliverUnique(ctx, buyer, authKeyId, seller, u, &mtproto.MessageAction{Saved: true, ResaleAmount: firstAmount(ra)})
			return upd, nil
		}
		upd, _ := s.deliverUnique(ctx, seller, 0, buyer, u, &mtproto.MessageAction{Saved: true, ResaleAmount: firstAmount(ra)})
		return upd, nil
	}
	// bought as a gift: the buyer sends it
	upd, _ := s.deliverUnique(ctx, buyer, authKeyId, recipient, u, &mtproto.MessageAction{ResaleAmount: firstAmount(ra)})
	return upd, nil
}

func firstAmount(a []*mtproto.StarsAmount) *mtproto.StarsAmount {
	if len(a) == 0 {
		return nil
	}
	return a[0]
}

var _ = wrapperspb.Int64
