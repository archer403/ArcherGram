package service

// Gifts on a profile, like in Telegram: pin to top (up to 6), hide / show, convert to Stars.

import (
	"context"

	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/proto/mtproto/rpc/metadata"
	"github.com/zeromicro/go-zero/core/logx"
	"google.golang.org/grpc/status"
)

const maxPinnedGifts = 6

var errSavedGiftInvalid = status.Error(mtproto.ErrBadRequest, "SAVED_ID_EMPTY")

// savedGiftId finds our row for an InputSavedStarGift of the current user
func (s *Service) savedGiftId(ctx context.Context, owner int64, in *mtproto.InputSavedStarGift, legacyMsgId int32) int64 {
	var r struct {
		Id int64 `db:"id"`
	}
	msgId := legacyMsgId
	if in != nil {
		switch in.GetPredicateName() {
		case mtproto.Predicate_inputSavedStarGiftChat:
			r.Id = in.GetSavedId()
			if err := s.db().QueryRowPartial(ctx, &r, "select id from archer_saved_gifts where id = ? and owner_id = ? limit 1", r.Id, owner); err != nil {
				return 0
			}
			return r.Id
		case mtproto.Predicate_inputSavedStarGiftSlug:
			if err := s.db().QueryRowPartial(ctx, &r, "select s.id from archer_saved_gifts s join archer_unique_gifts u on u.id = s.unique_id where u.slug = ? and s.owner_id = ? limit 1", in.GetSlug(), owner); err != nil {
				return 0
			}
			return r.Id
		case mtproto.Predicate_inputSavedStarGiftUser:
			msgId = in.GetMsgId()
		}
	}
	if msgId == 0 {
		return 0
	}
	if err := s.db().QueryRowPartial(ctx, &r, "select id from archer_saved_gifts where owner_id = ? and msg_id = ? limit 1", owner, msgId); err != nil {
		return 0
	}
	return r.Id
}

// PaymentsSaveStarGift - show (unsave=false) or hide (unsave=true) a received gift on the profile
func (s *Service) PaymentsSaveStarGift(ctx context.Context, in *mtproto.TLPaymentsSaveStarGift) (*mtproto.Bool, error) {
	md := metadata.RpcMetadataFromIncoming(ctx)
	id := s.savedGiftId(ctx, md.UserId, in.GetStargift(), in.GetMsgId())
	if id == 0 {
		return nil, errSavedGiftInvalid
	}
	unsaved := 0
	if in.GetUnsave() {
		unsaved = 1
	}
	if _, err := s.db().Exec(ctx, "update archer_saved_gifts set unsaved = ?, pinned = if(? = 1, 0, pinned) where id = ?", unsaved, unsaved, id); err != nil {
		return nil, mtproto.ErrInternalServerError
	}
	return mtproto.BoolTrue, nil
}

// PaymentsToggleStarGiftsPinnedToTop - the pinned gifts, in the given order (first = top)
func (s *Service) PaymentsToggleStarGiftsPinnedToTop(ctx context.Context, in *mtproto.TLPaymentsToggleStarGiftsPinnedToTop) (*mtproto.Bool, error) {
	md := metadata.RpcMetadataFromIncoming(ctx)
	list := in.GetStargift()
	if len(list) > maxPinnedGifts {
		list = list[:maxPinnedGifts]
	}
	if _, err := s.db().Exec(ctx, "update archer_saved_gifts set pinned = 0 where owner_id = ?", md.UserId); err != nil {
		return nil, mtproto.ErrInternalServerError
	}
	for i, g := range list {
		id := s.savedGiftId(ctx, md.UserId, g, 0)
		if id == 0 {
			continue
		}
		// higher value = closer to the top; pinned gifts are always shown
		if _, err := s.db().Exec(ctx, "update archer_saved_gifts set pinned = ?, unsaved = 0 where id = ?", len(list)-i, id); err != nil {
			logx.WithContext(ctx).Errorf("pin gift %d: %v", id, err)
		}
	}
	return mtproto.BoolTrue, nil
}

// PaymentsConvertStarGift - exchange a received gift for Stars (it disappears from the profile)
func (s *Service) PaymentsConvertStarGift(ctx context.Context, in *mtproto.TLPaymentsConvertStarGift) (*mtproto.Bool, error) {
	md := metadata.RpcMetadataFromIncoming(ctx)
	id := s.savedGiftId(ctx, md.UserId, in.GetStargift(), in.GetMsgId())
	if id == 0 {
		return nil, errSavedGiftInvalid
	}
	var r struct {
		GiftId   int64 `db:"gift_id"`
		UniqueId int64 `db:"unique_id"`
	}
	if err := s.db().QueryRowPartial(ctx, &r, "select gift_id, unique_id from archer_saved_gifts where id = ? limit 1", id); err != nil {
		return nil, errSavedGiftInvalid
	}
	if r.UniqueId != 0 {
		return nil, errAlreadyUnique // collectibles are not exchanged for Stars
	}
	g, _ := s.loadGift(ctx, r.GiftId)
	res, err := s.db().Exec(ctx, "delete from archer_saved_gifts where id = ? and owner_id = ?", id, md.UserId)
	if err != nil {
		return nil, mtproto.ErrInternalServerError
	}
	if n, _ := res.RowsAffected(); n == 1 && g != nil && g.ConvertStars > 0 {
		s.logTx(ctx, md.UserId, 0, g.ConvertStars, false, "convert", baseTitle(g.Title), g.Id)
		_, _ = s.db().Exec(ctx,
			"insert into archer_stars_balance(user_id, balance) values (?, ?) on duplicate key update balance = balance + values(balance)",
			md.UserId, g.ConvertStars)
	}
	return mtproto.BoolTrue, nil
}
