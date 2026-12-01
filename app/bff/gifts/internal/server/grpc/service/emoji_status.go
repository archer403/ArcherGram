package service

// Emoji status ("Wear" a collectible gift, like in Telegram): the status next to the name, the gift's backdrop
// and pattern behind the profile. Regular emoji statuses are saved too.

import (
	"context"
	"strconv"
	"strings"

	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/proto/mtproto/rpc/metadata"
	userpb "github.com/teamgram/teamgram-server/app/service/biz/user/user"
	"github.com/zeromicro/go-zero/core/logx"
	"google.golang.org/grpc/status"
)

var errCollectibleInvalid = status.Error(mtproto.ErrBadRequest, "COLLECTIBLE_INVALID")

// uniqueDocs - the model and pattern animations of a collectible
func (s *Service) uniqueDocs(ctx context.Context, u *uniqueDO) (model, pattern *mtproto.Document) {
	g := s.makeUniqueGift(ctx, u)
	for _, a := range g.GetAttributes() {
		switch a.GetPredicateName() {
		case mtproto.Predicate_starGiftAttributeModel:
			model = a.GetDocument()
		case mtproto.Predicate_starGiftAttributePattern:
			pattern = a.GetDocument()
		}
	}
	return
}

func (s *Service) collectibleStatus(ctx context.Context, u *uniqueDO, until int32) *mtproto.EmojiStatus {
	model, pattern := s.uniqueDocs(ctx, u)
	if model == nil {
		return nil
	}
	st := &mtproto.EmojiStatus{
		CollectibleId: u.Id, DocumentId: model.GetId(), Title: u.Title + " #" + itoa(u.Num), Slug: u.Slug,
		CenterColor: u.CenterColor, EdgeColor: u.EdgeColor, PatternColor: u.PatternColor, TextColor: u.TextColor,
	}
	if pattern != nil {
		st.PatternDocumentId = pattern.GetId()
	}
	if until > 0 {
		st.Until_FLAGINT32 = mtproto.MakeFlagsInt32(until)
		st.Until_INT32 = until
	}
	return mtproto.MakeTLEmojiStatusCollectible(st).To_EmojiStatus()
}

func itoa(n int32) string {
	if n == 0 {
		return "0"
	}
	b := []byte{}
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func (s *Service) setStatusDocument(ctx context.Context, userId, docId int64, until int32) error {
	_, err := s.svcCtx.Dao.UserClient.UserUpdateEmojiStatus(ctx, &userpb.TLUserUpdateEmojiStatus{
		UserId: userId, EmojiStatusDocumentId: docId, EmojiStatusUntil: until,
	})
	return err
}

// AccountUpdateEmojiStatus - account.updateEmojiStatus
func (s *Service) AccountUpdateEmojiStatus(ctx context.Context, in *mtproto.TLAccountUpdateEmojiStatus) (*mtproto.Bool, error) {
	md := metadata.RpcMetadataFromIncoming(ctx)
	es := in.GetEmojiStatus()
	until := es.GetUntil_INT32()
	if v := es.GetUntil_FLAGINT32(); v != nil {
		until = v.GetValue()
	}
	switch es.GetPredicateName() {
	case mtproto.Predicate_inputEmojiStatusCollectible, mtproto.Predicate_emojiStatusCollectible:
		u, err := s.loadUnique(ctx, "id = ?", es.GetCollectibleId())
		if err != nil || u == nil || u.OwnerId != md.UserId {
			return nil, errCollectibleInvalid
		}
		model, pattern := s.uniqueDocs(ctx, u)
		if model == nil {
			return nil, errCollectibleInvalid
		}
		var patternId int64
		if pattern != nil {
			patternId = pattern.GetId()
		}
		if _, err = s.db().Exec(ctx,
			"replace into archer_user_collectible(user_id, collectible_id, document_id, title, slug, pattern_document_id, center_color, edge_color, pattern_color, text_color, until) values (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
			md.UserId, u.Id, model.GetId(), u.Title+" #"+itoa(u.Num), u.Slug, patternId, u.CenterColor, u.EdgeColor, u.PatternColor, u.TextColor, until); err != nil {
			logx.WithContext(ctx).Errorf("wear collectible: %v", err)
			return nil, mtproto.ErrInternalServerError
		}
		// the user record keeps the model's document: the status is reloaded from both
		_ = s.setStatusDocument(ctx, md.UserId, 0, 0)
		if err = s.setStatusDocument(ctx, md.UserId, model.GetId(), until); err != nil {
			return nil, mtproto.ErrInternalServerError
		}
	case mtproto.Predicate_emojiStatus:
		_, _ = s.db().Exec(ctx, "delete from archer_user_collectible where user_id = ?", md.UserId)
		if err := s.setStatusDocument(ctx, md.UserId, es.GetDocumentId(), until); err != nil {
			return nil, mtproto.ErrInternalServerError
		}
	default: // emojiStatusEmpty
		_, _ = s.db().Exec(ctx, "delete from archer_user_collectible where user_id = ?", md.UserId)
		if err := s.setStatusDocument(ctx, md.UserId, 0, 0); err != nil {
			return nil, mtproto.ErrInternalServerError
		}
	}
	return mtproto.BoolTrue, nil
}

func emptyStatuses() *mtproto.Account_EmojiStatuses {
	return mtproto.MakeTLAccountEmojiStatuses(&mtproto.Account_EmojiStatuses{Statuses: []*mtproto.EmojiStatus{}}).To_Account_EmojiStatuses()
}

// AccountGetCollectibleEmojiStatuses - the user's collectibles that can be worn
func (s *Service) AccountGetCollectibleEmojiStatuses(ctx context.Context, in *mtproto.TLAccountGetCollectibleEmojiStatuses) (*mtproto.Account_EmojiStatuses, error) {
	md := metadata.RpcMetadataFromIncoming(ctx)
	var list []uniqueDO
	_ = s.db().QueryRowsPartial(ctx, &list, "select "+uniqueCols+" from archer_unique_gifts where owner_id = ? order by created desc", md.UserId)
	out := []*mtproto.EmojiStatus{}
	for i := range list {
		if st := s.collectibleStatus(ctx, &list[i], 0); st != nil {
			out = append(out, st)
		}
	}
	return mtproto.MakeTLAccountEmojiStatuses(&mtproto.Account_EmojiStatuses{Statuses: out}).To_Account_EmojiStatuses(), nil
}

func (s *Service) AccountGetDefaultEmojiStatuses(ctx context.Context, in *mtproto.TLAccountGetDefaultEmojiStatuses) (*mtproto.Account_EmojiStatuses, error) {
	return emptyStatuses(), nil
}

func (s *Service) AccountGetRecentEmojiStatuses(ctx context.Context, in *mtproto.TLAccountGetRecentEmojiStatuses) (*mtproto.Account_EmojiStatuses, error) {
	return emptyStatuses(), nil
}

func (s *Service) AccountClearRecentEmojiStatuses(ctx context.Context, in *mtproto.TLAccountClearRecentEmojiStatuses) (*mtproto.Bool, error) {
	return mtproto.BoolTrue, nil
}

func (s *Service) AccountGetChannelDefaultEmojiStatuses(ctx context.Context, in *mtproto.TLAccountGetChannelDefaultEmojiStatuses) (*mtproto.Account_EmojiStatuses, error) {
	return emptyStatuses(), nil
}

// ---------------------------------------------------------------- custom emoji documents

// MessagesGetCustomEmojiDocuments - the animations behind status / gift emoji ids (gift models and patterns)
func (s *Service) MessagesGetCustomEmojiDocuments(ctx context.Context, in *mtproto.TLMessagesGetCustomEmojiDocuments) (*mtproto.Vector_Document, error) {
	out := []*mtproto.Document{}
	for _, id := range in.GetDocumentId() {
		d := &tgDoc{}
		if err := s.db().QueryRowPartial(ctx, d, "select document_id, access_hash, doc_size from archer_tg_docs where document_id = ? limit 1", id); err == nil {
			var kind struct{ Key string `db:"doc_key"` }
			_ = s.db().QueryRowPartial(ctx, &kind, "select doc_key from archer_tg_docs where document_id = ? limit 1", id)
			if strings.HasPrefix(kind.Key, badgeImgPrefix) {
				out = append(out, webpBadgeDocument(d))
				continue
			}
			out = append(out, tgsDocument(d, "\U0001F381"))
			continue
		}
		// imported emoji first: gifts made from an emoji set share the emoji's document id
		if doc := s.stickerDocById(ctx, id); doc != nil {
			out = append(out, doc)
			continue
		}
		g := &giftDO{}
		if err := s.db().QueryRowPartial(ctx, g, "select "+giftCols+" from archer_star_gifts where document_id = ? limit 1", id); err == nil {
			out = append(out, makeDocument(g))
			continue
		}
		if doc := s.cardMediaDoc(ctx, id); doc != nil {
			out = append(out, doc)
			continue
		}
		// a custom emoji of Telegram we do not have yet: discover its set through the Bot API
		s.queueSticker(ctx, "emoji", strconv.FormatInt(id, 10))
	}
	if len(out) == 0 {
		// ids of Telegram's own emoji (built into the app): an empty answer makes the client ask again forever,
		// an error makes it give up, as before this method existed
		return nil, status.Error(mtproto.ErrBadRequest, "DOCUMENT_INVALID")
	}
	return &mtproto.Vector_Document{Datas: out}, nil
}

func emptyEmojiList() *mtproto.EmojiList {
	return mtproto.MakeTLEmojiList(&mtproto.EmojiList{DocumentId: []int64{}}).To_EmojiList()
}

func (s *Service) AccountGetDefaultProfilePhotoEmojis(ctx context.Context, in *mtproto.TLAccountGetDefaultProfilePhotoEmojis) (*mtproto.EmojiList, error) {
	return emptyEmojiList(), nil
}

func (s *Service) AccountGetDefaultGroupPhotoEmojis(ctx context.Context, in *mtproto.TLAccountGetDefaultGroupPhotoEmojis) (*mtproto.EmojiList, error) {
	return emptyEmojiList(), nil
}

func (s *Service) MessagesSearchCustomEmoji(ctx context.Context, in *mtproto.TLMessagesSearchCustomEmoji) (*mtproto.EmojiList, error) {
	return emptyEmojiList(), nil
}


