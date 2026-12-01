package service

import (
	"github.com/teamgram/teamgram-server/app/archerpw"
	"github.com/teamgram/teamgram-server/app/archermail"
	"github.com/teamgram/teamgram-server/app/archerbadge"
	"github.com/teamgram/teamgram-server/app/archerpaid"
	"context"
	"errors"
	"fmt"
	"math/rand"
	"strconv"
	"time"

	"github.com/teamgram/marmota/pkg/stores/sqlx"
	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/proto/mtproto/rpc/metadata"
	"github.com/teamgram/teamgram-server/app/bff/gifts/internal/svc"
	msgpb "github.com/teamgram/teamgram-server/app/messenger/msg/msg/msg"
	userpb "github.com/teamgram/teamgram-server/app/service/biz/user/user"
	"github.com/zeromicro/go-zero/core/logx"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// Service implements the gift / stars / payment-form parts of the Telegram API for ArcherGram.
// Everything not implemented here falls back to the generated "Unimplemented" stubs.
type Service struct {
	mtproto.UnimplementedRPCGiftsServer
	mtproto.UnimplementedRPCStarsServer
	mtproto.UnimplementedRPCPaymentsServer
	mtproto.UnimplementedRPCEmojiStatusServer
	mtproto.UnimplementedRPCCustomEmojisServer
	mtproto.UnimplementedRPCLangpackServer
	mtproto.UnimplementedRPCStickersServer
	mtproto.UnimplementedRPCAccentColorsServer
	mtproto.UnimplementedRPCBotsServer
	mtproto.UnimplementedRPCInlineBotServer
	mtproto.UnimplementedRPCMiniBotAppsServer
	mtproto.UnimplementedRPCMainMiniBotAppsServer
	mtproto.UnimplementedRPCBotMenuButtonServer
	mtproto.UnimplementedRPCTwoFaServer
	mtproto.UnimplementedRPCFragmentCollectiblesServer
	mtproto.UnimplementedRPCVoipCallsServer
	mtproto.UnimplementedRPCStoriesServer
	mtproto.UnimplementedRPCSecretChatsServer
	mtproto.UnimplementedRPCChannelsServer
	mtproto.UnimplementedRPCBusinessChatLinksServer
	mtproto.UnimplementedRPCThemesServer
	mtproto.UnimplementedRPCWallpapersServer
	mtproto.UnimplementedRPCBusinessConnectedBotsServer
	mtproto.UnimplementedRPCBusinessGreetingServer
	mtproto.UnimplementedRPCBusinessIntroServer
	mtproto.UnimplementedRPCBusinessLocationServer
	mtproto.UnimplementedRPCBusinessOpeningHoursServer
	mtproto.UnimplementedRPCBusinessQuickReplyServer
	svcCtx *svc.ServiceContext
	gc     *giftChanges // GiftService: Telegram gifts from the GiftChanges API (view only)
}

func New(ctx *svc.ServiceContext) *Service {
	s := &Service{svcCtx: ctx}
	go s.ownerBadgeLoop()
	m := ctx.Config.Minio
	s.gc = newGiftChanges(ctx.Dao.DB, m.Endpoint, m.AccessKeyID, m.SecretAccessKey, m.Bucket)
	go s.gc.loop()
	s.registerAppUpdate()
	s.startAdmin()
	go s.stickerLoop()
	s.startBotFather()
	go s.ownerCacheLoop()
	s.startSupport()
	go s.giftCatalogReset()
	s.registerMiniApps()
	s.startIDBot()
	s.startBotAPI()
	s.startMarketBot()
	go s.startUsernameMarket()
	go s.storiesInit()
	go s.decorInit()
	go s.grantCollectionLoop()
	go s.channelsInit()
	s.bizInit()
	s.craftInit()
	s.startOfficialBots()
	s.lifecycleInit()
	s.phoneLoginInit()
	s.startTelegramBot()
	s.automodInit()
	s.chatThemeInit()
	archermail.Init(s.db())
	archerpw.Init(s.db())
	archerbadge.Start(s.db())
	archerpaid.Start(s.db())
	go func() {
		time.Sleep(20 * time.Second)
		s.ensureBadges(context.Background())
	}()
	return s
}

// ---------------------------------------------------------------- founder (OWNER_TELEGRAM_ID) rights

// ownerUnlimited is the Stars balance shown to the founder: gifts are free for him
const ownerUnlimited = 999999999

// isOwner - the account logged in with one of the founder's bot numbers
func (s *Service) isOwner(ctx context.Context, userId int64) bool {
	var c struct {
		C int32 `db:"c"`
	}
	err := s.db().QueryRowPartial(ctx, &c,
		"select count(*) c from ("+ownerSQL+") o where o.id = ?", userId)
	return err == nil && c.C > 0
}

// ownerBadgeLoop gives the verified mark to every account of the founder (new numbers included)
func (s *Service) ownerBadgeLoop() {
	time.Sleep(15 * time.Second)
	for {
		ctx := context.Background()
		var ids []struct {
			Id int64 `db:"id"`
		}
		if err := s.db().QueryRowsPartial(ctx, &ids,
			ownerSQL+" and u.verified = 0"); err == nil {
			for _, v := range ids {
				if _, err := s.svcCtx.Dao.UserClient.UserUpdateVerified(ctx, &userpb.TLUserUpdateVerified{
					UserId:   v.Id,
					Verified: mtproto.BoolTrue,
				}); err != nil {
					logx.Errorf("archergram owner badge %d: %v", v.Id, err)
				} else {
					logx.Infof("archergram: owner badge for user %d", v.Id)
				}
			}
		}
		// endless Premium for every account of the founder (100 years)
		var np []struct {
			Id int64 `db:"id"`
		}
		if err := s.db().QueryRowsPartial(ctx, &np,
			ownerSQL+" and (u.premium = 0 or (u.premium_expire_date > 0 and u.premium_expire_date < unix_timestamp() + 365*86400))"); err == nil {
			for _, v := range np {
				_, _ = s.svcCtx.Dao.UserClient.UserUpdatePremium(ctx, &userpb.TLUserUpdatePremium{UserId: v.Id, Premium: mtproto.BoolFalse})
				if _, err := s.svcCtx.Dao.UserClient.UserUpdatePremium(ctx, &userpb.TLUserUpdatePremium{
					UserId: v.Id, Premium: mtproto.BoolTrue, Months: wrapperspb.Int32(1200),
				}); err != nil {
					logx.Errorf("archergram owner premium %d: %v", v.Id, err)
				} else {
					logx.Infof("archergram: endless premium for user %d", v.Id)
				}
			}
		}
		s.backfillGiftMsgIds(ctx)
		s.publishDroppedUpdate(ctx)
		time.Sleep(20 * time.Second)
	}
}

func (s *Service) GetServiceContext() *svc.ServiceContext {
	return s.svcCtx
}

var (
	errBalanceTooLow = status.Error(mtproto.ErrBadRequest, "BALANCE_TOO_LOW")
	errGiftInvalid   = status.Error(mtproto.ErrBadRequest, "STARGIFT_INVALID")
	errFormExpired   = status.Error(mtproto.ErrBadRequest, "FORM_EXPIRED")
	errSoldOut       = status.Error(mtproto.ErrBadRequest, "STARGIFT_USAGE_LIMITED")
)

// ---------------------------------------------------------------- storage

type giftDO struct {
	Id                  int64   `db:"id"`
	Title               string  `db:"title"`
	Stars               int64   `db:"stars"`
	ConvertStars        int64   `db:"convert_stars"`
	Limited             int32   `db:"limited"`
	AvailabilityTotal   int32   `db:"availability_total"`
	AvailabilityRemains int32   `db:"availability_remains"`
	DocumentId          int64   `db:"document_id"`
	AccessHash          int64   `db:"access_hash"`
	DocSize             int64   `db:"doc_size"`
	MimeType            string  `db:"mime_type"`
	Width               int32   `db:"width"`
	Height              int32   `db:"height"`
	Duration            float64 `db:"duration"`
	Emoji               string  `db:"emoji"`
	DateCreated         int32   `db:"date_created"`
	Source              string  `db:"source"`
	PreviewOnly         int32   `db:"preview_only"`
}

const giftCols = "id, title, stars, convert_stars, limited, availability_total, availability_remains, document_id, access_hash, doc_size, mime_type, width, height, duration, emoji, date_created, source, preview_only"

type formDO struct {
	FormId   int64  `db:"form_id"`
	UserId   int64  `db:"user_id"`
	PeerId   int64  `db:"peer_id"`
	GiftId   int64  `db:"gift_id"`
	Message  string `db:"message"`
	HideName int32  `db:"hide_name"`
	Stars    int64  `db:"stars"`
	Used     int32  `db:"used"`
	// "gift" (buy and send) or "upgrade" (make a received gift unique)
	Kind           string `db:"kind"`
	SavedId        int64  `db:"saved_id"`
	IncludeUpgrade int32  `db:"include_upgrade"`
}

type savedDO struct {
	Id         int64  `db:"id"`
	OwnerId    int64  `db:"owner_id"`
	FromId     int64  `db:"from_id"`
	GiftId     int64  `db:"gift_id"`
	Message    string `db:"message"`
	NameHidden int32  `db:"name_hidden"`
	Unsaved    int32  `db:"unsaved"`
	Date       int32  `db:"date"`
	MsgId      int32  `db:"msg_id"`
	Pinned     int32  `db:"pinned"`
	// set once the gift was upgraded to a unique collectible
	UniqueId       int64 `db:"unique_id"`
	PrepaidUpgrade int32 `db:"prepaid_upgrade"`
}

func (s *Service) db() *sqlx.DB { return s.svcCtx.Dao.DB }

func (s *Service) loadGifts(ctx context.Context) ([]giftDO, error) {
	var list []giftDO
	err := s.db().QueryRowsPartial(ctx, &list, "select "+giftCols+" from archer_star_gifts where hidden = 0 order by stars, sort_order, id")
	return list, err
}

func (s *Service) loadGift(ctx context.Context, id int64) (*giftDO, error) {
	g := &giftDO{}
	err := s.db().QueryRowPartial(ctx, g, "select "+giftCols+" from archer_star_gifts where id = ? limit 1", id)
	if err != nil {
		if errors.Is(err, sqlx.ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return g, nil
}

func (s *Service) balance(ctx context.Context, userId int64) int64 {
	var b struct {
		Balance int64 `db:"balance"`
	}
	if err := s.db().QueryRowPartial(ctx, &b, "select balance from archer_stars_balance where user_id = ? limit 1", userId); err != nil {
		return 0
	}
	return b.Balance
}

// ---------------------------------------------------------------- TL builders

func starsAmount(v int64) *mtproto.StarsAmount {
	return mtproto.MakeTLStarsAmount(&mtproto.StarsAmount{Amount: v}).To_StarsAmount()
}

func textWithEntities(text string) *mtproto.TextWithEntities {
	return mtproto.MakeTLTextWithEntities(&mtproto.TextWithEntities{Text: text, Entities: []*mtproto.MessageEntity{}}).To_TextWithEntities()
}

// the gift picture is an animated video sticker (webm) stored by dfs as documents/<id>.dat
func makeDocument(g *giftDO) *mtproto.Document {
	if g.MimeType == "application/x-tgsticker" {
		return tgsDocument(&tgDoc{DocumentId: g.DocumentId, AccessHash: g.AccessHash, DocSize: g.DocSize}, g.Emoji)
	}
	attrs := []*mtproto.DocumentAttribute{}
	if g.MimeType == "video/webm" {
		attrs = append(attrs, mtproto.MakeTLDocumentAttributeVideo(&mtproto.DocumentAttribute{
			W: g.Width, H: g.Height, Duration: g.Duration, Duration_FLOAT64: g.Duration, Duration_INT32: int32(g.Duration),
		}).To_DocumentAttribute())
	} else {
		attrs = append(attrs, mtproto.MakeTLDocumentAttributeImageSize(&mtproto.DocumentAttribute{W: g.Width, H: g.Height}).To_DocumentAttribute())
	}
	attrs = append(attrs,
		mtproto.MakeTLDocumentAttributeSticker(&mtproto.DocumentAttribute{
			Alt:        g.Emoji,
			Stickerset: mtproto.MakeTLInputStickerSetEmpty(nil).To_InputStickerSet(),
		}).To_DocumentAttribute(),
		mtproto.MakeTLDocumentAttributeFilename(&mtproto.DocumentAttribute{
			FileName: fmt.Sprintf("archergram_gift_%d.webm", g.Id),
		}).To_DocumentAttribute(),
	)
	return mtproto.MakeTLDocument(&mtproto.Document{
		Id:            g.DocumentId,
		AccessHash:    g.AccessHash,
		FileReference: []byte{},
		Date:          g.DateCreated,
		MimeType:      g.MimeType,
		Size2:         g.DocSize,
		Size2_INT32:   int32(g.DocSize),
		Size2_INT64:   g.DocSize,
		DcId:          1,
		Attributes:    attrs,
	}).To_Document()
}

func makeStarGift(g *giftDO) *mtproto.StarGift {
	sg := &mtproto.StarGift{
		Id:               g.Id,
		Sticker:          makeDocument(g),
		Stars:            g.Stars,
		ConvertStars:     g.ConvertStars,
		Title_FLAGSTRING: wrapperspb.String(g.Title),
	}
	// ArcherGram: only gifts over 250 Stars become collectible (NFT); cheaper ones stay regular gifts
	if g.Stars > upgradableFrom {
		sg.UpgradeStars = wrapperspb.Int64(gcUpgradeStars)
	}
	if g.Limited != 0 {
		sg.Limited = true
		sg.AvailabilityRemains = wrapperspb.Int32(g.AvailabilityRemains)
		sg.AvailabilityTotal_FLAGINT32 = wrapperspb.Int32(g.AvailabilityTotal)
		if g.AvailabilityRemains <= 0 {
			sg.SoldOut = true
			sg.FirstSaleDate = wrapperspb.Int32(g.DateCreated)
			sg.LastSaleDate = wrapperspb.Int32(int32(time.Now().Unix()))
		}
	}
	return mtproto.MakeTLStarGift(sg).To_StarGift()
}

func peerUserId(selfId int64, peer *mtproto.InputPeer) int64 {
	if peer == nil {
		return selfId
	}
	switch peer.GetPredicateName() {
	case mtproto.Predicate_inputPeerUser, mtproto.Predicate_inputPeerUserFromMessage:
		return peer.GetUserId()
	default:
		return selfId
	}
}

// ---------------------------------------------------------------- RPCGifts

// PaymentsGetStarGifts - the gift catalogue (ArcherGram's own gifts)
func (s *Service) PaymentsGetStarGifts(ctx context.Context, in *mtproto.TLPaymentsGetStarGifts) (*mtproto.Payments_StarGifts, error) {
	gifts, err := s.loadGifts(ctx)
	if err != nil {
		logx.WithContext(ctx).Errorf("payments.getStarGifts - %v", err)
		return nil, mtproto.ErrInternalServerError
	}
	var hash int32 = 1
	resale := s.resaleByGift(ctx)
	list := make([]*mtproto.StarGift, 0, len(gifts))
	for i := range gifts {
		r := resale[gifts[i].Id]
		hash = hash*31 + int32(gifts[i].Id) + gifts[i].AvailabilityRemains + int32(r.N)*7 + int32(r.Min)
		sg := makeStarGift(&gifts[i])
		applyResale(sg, r)
		list = append(list, sg)
	}
	return mtproto.MakeTLPaymentsStarGifts(&mtproto.Payments_StarGifts{
		Hash:  hash,
		Gifts: list,
		Chats: []*mtproto.Chat{},
		Users: []*mtproto.User{},
	}).To_Payments_StarGifts(), nil
}

// PaymentsCheckCanSendGift - every gift can be sent
func (s *Service) PaymentsCheckCanSendGift(ctx context.Context, in *mtproto.TLPaymentsCheckCanSendGift) (*mtproto.Payments_CheckCanSendGiftResult, error) {
	return mtproto.MakeTLPaymentsCheckCanSendGiftResultOk(nil).To_Payments_CheckCanSendGiftResult(), nil
}

// PaymentsGetSavedStarGifts - gifts shown on a profile
func (s *Service) PaymentsGetSavedStarGifts(ctx context.Context, in *mtproto.TLPaymentsGetSavedStarGifts) (*mtproto.Payments_SavedStarGifts, error) {
	md := metadata.RpcMetadataFromIncoming(ctx)
	owner := peerUserId(md.UserId, in.GetPeer())
	limit := in.GetLimit()
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	offset, _ := strconv.Atoi(in.GetOffset())

	where := "owner_id = ?"
	if owner != md.UserId {
		where += " and unsaved = 0"
	}
	var cnt struct {
		C int32 `db:"c"`
	}
	_ = s.db().QueryRowPartial(ctx, &cnt, "select count(*) c from archer_saved_gifts where "+where, owner)

	var rows []savedDO
	err := s.db().QueryRowsPartial(ctx, &rows,
		"select id, owner_id, from_id, gift_id, message, name_hidden, unsaved, date, msg_id, pinned, unique_id, prepaid_upgrade from archer_saved_gifts where "+where+" order by pinned desc, id desc limit ? offset ?",
		owner, limit, offset)
	if err != nil {
		logx.WithContext(ctx).Errorf("payments.getSavedStarGifts - %v", err)
		return nil, mtproto.ErrInternalServerError
	}

	list, userIds := s.buildSavedGifts(ctx, md.UserId, owner, rows)

	users := []*mtproto.User{}
	if len(userIds) > 0 {
		if mUsers, err := s.svcCtx.Dao.UserClient.UserGetMutableUsers(ctx, &userpb.TLUserGetMutableUsers{Id: userIds}); err == nil {
			users = mUsers.GetUserListByIdList(md.UserId, userIds...)
		}
	}

	res := &mtproto.Payments_SavedStarGifts{
		Count: cnt.C,
		Gifts: list,
		Chats: []*mtproto.Chat{},
		Users: users,
	}
	if next := offset + len(rows); int32(next) < cnt.C {
		res.NextOffset = wrapperspb.String(strconv.Itoa(next))
	}
	return mtproto.MakeTLPaymentsSavedStarGifts(res).To_Payments_SavedStarGifts(), nil
}

// ---------------------------------------------------------------- RPCStars

func (s *Service) starsStatus(ctx context.Context) *mtproto.Payments_StarsStatus {
	md := metadata.RpcMetadataFromIncoming(ctx)
	bal := s.balance(ctx, md.UserId)
	if s.isOwner(ctx, md.UserId) {
		bal = ownerUnlimited
	}
	return mtproto.MakeTLPaymentsStarsStatus(&mtproto.Payments_StarsStatus{
		Balance_STARSAMOUNT: starsAmount(bal),
		History:             []*mtproto.StarsTransaction{},
		Chats:               []*mtproto.Chat{},
		Users:               []*mtproto.User{},
	}).To_Payments_StarsStatus()
}

// PaymentsGetStarsStatus - the Stars (or TON) balance with the latest operations
func (s *Service) PaymentsGetStarsStatus(ctx context.Context, in *mtproto.TLPaymentsGetStarsStatus) (*mtproto.Payments_StarsStatus, error) {
	if st, ok := s.peerBalance(ctx, in); ok { // another user's profile: their balance
		return st, nil
	}
	return s.statusWithHistory(ctx, in.GetTon(), false, false, "", 20), nil
}

// PaymentsGetStarsTransactions - "All operations / Incoming / Outgoing"
func (s *Service) PaymentsGetStarsTransactions(ctx context.Context, in *mtproto.TLPaymentsGetStarsTransactions) (*mtproto.Payments_StarsStatus, error) {
	return s.statusWithHistory(ctx, in.GetTon(), in.GetInbound(), in.GetOutbound(), in.GetOffset(), in.GetLimit()), nil
}

// PaymentsSendStarsForm - pays for a gift with Stars and delivers it
func (s *Service) PaymentsSendStarsForm(ctx context.Context, in *mtproto.TLPaymentsSendStarsForm) (*mtproto.Payments_PaymentResult, error) {
	md := metadata.RpcMetadataFromIncoming(ctx)
	f := &formDO{}
	if err := s.db().QueryRowPartial(ctx, f,
		"select form_id, user_id, peer_id, gift_id, message, hide_name, stars, used, kind, saved_id, include_upgrade from archer_payment_forms where form_id = ? limit 1",
		in.GetFormId()); err != nil || f.UserId != md.UserId || f.Used != 0 {
		return nil, errFormExpired
	}
	if f.Kind == "resale" {
		return s.sendResaleForm(ctx, md.UserId, f)
	}
	g, err := s.loadGift(ctx, f.GiftId)
	if err != nil || g == nil {
		return nil, errGiftInvalid
	}

	// the founder's gifts are free; everybody else pays atomically (never below zero)
	owner := s.isOwner(ctx, md.UserId)
	if !owner {
		r, err := s.db().Exec(ctx, "update archer_stars_balance set balance = balance - ? where user_id = ? and balance >= ?", f.Stars, md.UserId, f.Stars)
		if err != nil {
			return nil, mtproto.ErrInternalServerError
		}
		if n, _ := r.RowsAffected(); n == 0 {
			return nil, errBalanceTooLow
		}
	}
	balanceUpdate := func() *mtproto.Update {
		nb := s.balance(ctx, md.UserId)
		if owner {
			nb = ownerUnlimited
		}
		return mtproto.MakeTLUpdateStarsBalance(&mtproto.Update{Balance_STARSAMOUNT: starsAmount(nb)}).To_Update()
	}

	// upgrade of a received gift to a unique collectible
	if f.Kind == "upgrade" {
		_, _ = s.db().Exec(ctx, "update archer_payment_forms set used = 1 where form_id = ?", f.FormId)
		upd, err := s.doUpgrade(ctx, md.UserId, md.PermAuthKeyId, f.SavedId)
		if err != nil {
			_, _ = s.db().Exec(ctx, "update archer_payment_forms set used = 0 where form_id = ?", f.FormId) // the app may retry the same form
			logx.WithContext(ctx).Errorf("upgrade form %d: %v", f.FormId, err)
			if !owner {
				_, _ = s.db().Exec(ctx, "update archer_stars_balance set balance = balance + ? where user_id = ?", f.Stars, md.UserId)
			}
			return nil, err
		}
		s.logTx(ctx, md.UserId, 0, -f.Stars, false, "upgrade", baseTitle(g.Title), g.Id)
		upd.Updates = append(upd.Updates, balanceUpdate())
		return mtproto.MakeTLPaymentsPaymentResult(&mtproto.Payments_PaymentResult{Updates: upd}).To_Payments_PaymentResult(), nil
	}

	if g.Limited != 0 {
		r2, err := s.db().Exec(ctx, "update archer_star_gifts set availability_remains = availability_remains - 1 where id = ? and availability_remains > 0", g.Id)
		if n, _ := r2.RowsAffected(); err != nil || n == 0 {
			if !owner {
				_, _ = s.db().Exec(ctx, "update archer_stars_balance set balance = balance + ? where user_id = ?", f.Stars, md.UserId)
			}
			return nil, errSoldOut
		}
		g.AvailabilityRemains--
	}
	_, _ = s.db().Exec(ctx, "update archer_payment_forms set used = 1 where form_id = ?", f.FormId)

	now := int32(time.Now().Unix())
	var savedRowId int64
	if res, err := s.db().Exec(ctx,
		"insert into archer_saved_gifts(owner_id, from_id, gift_id, message, name_hidden, unsaved, date, prepaid_upgrade) values (?, ?, ?, ?, ?, 0, ?, ?)",
		f.PeerId, md.UserId, g.Id, f.Message, f.HideName, now, f.IncludeUpgrade); err == nil {
		savedRowId, _ = res.LastInsertId()
		s.logTx(ctx, md.UserId, f.PeerId, -f.Stars, false, "gift", baseTitle(g.Title), g.Id)
	}

	action := &mtproto.MessageAction{
		Gift:                   makeStarGift(g),
		ConvertStars_FLAGINT64: wrapperspb.Int64(g.ConvertStars),
		NameHidden:             f.HideName != 0,
		Saved:                  true,
		CanUpgrade:             true,
	}
	if f.IncludeUpgrade != 0 {
		action.UpgradeStars = wrapperspb.Int64(gcUpgradeStars) // the sender paid the upgrade: free for the recipient
	}
	if f.Message != "" {
		action.Message_FLAGTEXTWITHENTITIES = textWithEntities(f.Message)
	}
	message := mtproto.MakeTLMessageService(&mtproto.Message{
		Out:    true,
		FromId: mtproto.MakePeerUser(md.UserId),
		PeerId: mtproto.MakePeerUser(f.PeerId),
		Date:   now,
		Action: mtproto.MakeTLMessageActionStarGift(action).To_MessageAction(),
	}).To_Message()

	randomId := rand.Int63()
	rUpdates, err := s.svcCtx.Dao.MsgClient.MsgSendMessageV2(ctx, &msgpb.TLMsgSendMessageV2{
		UserId:    md.UserId,
		AuthKeyId: md.PermAuthKeyId,
		PeerType:  mtproto.PEER_USER,
		PeerId:    f.PeerId,
		Message: []*msgpb.OutboxMessage{
			msgpb.MakeTLOutboxMessage(&msgpb.OutboxMessage{
				NoWebpage: true,
				RandomId:  randomId,
				Message:   message,
			}).To_OutboxMessage(),
		},
	})
	if err != nil {
		logx.WithContext(ctx).Errorf("payments.sendStarsForm - send gift message: %v", err)
		return nil, err
	}
	if savedRowId > 0 {
		// the recipient's copy is written asynchronously (inbox via Kafka): wait for it a little
		go s.rememberGiftMsgId(f.PeerId, randomId, savedRowId)
	}
	rUpdates.Updates = append(rUpdates.Updates, balanceUpdate())

	return mtproto.MakeTLPaymentsPaymentResult(&mtproto.Payments_PaymentResult{
		Updates: rUpdates,
	}).To_Payments_PaymentResult(), nil
}

// ---------------------------------------------------------------- RPCPayments

// PaymentsGetPaymentForm - a Stars invoice for a gift
func (s *Service) PaymentsGetPaymentForm(ctx context.Context, in *mtproto.TLPaymentsGetPaymentForm) (*mtproto.Payments_PaymentForm, error) {
	md := metadata.RpcMetadataFromIncoming(ctx)
	inv := in.GetInvoice()
	if inv != nil && inv.GetPredicateName() == mtproto.Predicate_inputInvoiceStars {
		return s.plategaPaymentForm(ctx, md.UserId, inv)
	}
	if inv != nil && inv.GetPredicateName() == mtproto.Predicate_inputInvoiceStarGiftResale {
		return s.resalePaymentForm(ctx, md.UserId, inv)
	}
	if inv != nil && inv.GetPredicateName() == mtproto.Predicate_inputInvoiceStarGiftUpgrade {
		return s.upgradePaymentForm(ctx, md.UserId, inv)
	}
	if inv == nil || inv.GetPredicateName() != mtproto.Predicate_inputInvoiceStarGift {
		return nil, mtproto.ErrInputRequestInvalid
	}
	g, err := s.loadGift(ctx, inv.GetGiftId())
	if err != nil || g == nil {
		return nil, errGiftInvalid
	}
	if g.PreviewOnly != 0 {
		return nil, errPreviewOnly // Telegram gifts are only shown, never sold
	}
	if g.Limited != 0 && g.AvailabilityRemains <= 0 {
		return nil, errSoldOut
	}
	formId := rand.Int63()
	hide := 0
	if inv.GetHideName() {
		hide = 1
	}
	price, withUpgrade := g.Stars, 0
	if inv.GetIncludeUpgrade() && g.Stars > upgradableFrom {
		price, withUpgrade = g.Stars+gcUpgradeStars, 1 // "make unique": the sender prepays the upgrade
	}
	_, err = s.db().Exec(ctx,
		"insert into archer_payment_forms(form_id, user_id, peer_id, gift_id, message, hide_name, stars, used, created, kind, include_upgrade) values (?, ?, ?, ?, ?, ?, ?, 0, ?, 'gift', ?)",
		formId, md.UserId, peerUserId(md.UserId, inv.GetPeer()), g.Id, inv.GetMessage().GetText(), hide, price, time.Now().Unix(), withUpgrade)
	if err != nil {
		logx.WithContext(ctx).Errorf("payments.getPaymentForm - %v", err)
		return nil, mtproto.ErrInternalServerError
	}
	return mtproto.MakeTLPaymentsPaymentFormStarGift(&mtproto.Payments_PaymentForm{
		FormId: formId,
		Invoice: mtproto.MakeTLInvoice(&mtproto.Invoice{
			Currency: "XTR",
			Prices: []*mtproto.LabeledPrice{
				mtproto.MakeTLLabeledPrice(&mtproto.LabeledPrice{Label: g.Title, Amount: price}).To_LabeledPrice(),
			},
		}).To_Invoice(),
	}).To_Payments_PaymentForm(), nil
}

// upgradePaymentForm - Stars invoice for upgrading a received Telegram gift to a unique one
func (s *Service) upgradePaymentForm(ctx context.Context, userId int64, inv *mtproto.InputInvoice) (*mtproto.Payments_PaymentForm, error) {
	savedId := s.savedGiftId(ctx, userId, inv.GetStargift(), 0)
	if savedId == 0 {
		return nil, errSavedGiftInvalid
	}
	var sv struct {
		GiftId   int64 `db:"gift_id"`
		UniqueId int64 `db:"unique_id"`
	}
	if err := s.db().QueryRowPartial(ctx, &sv, "select gift_id, unique_id from archer_saved_gifts where id = ? limit 1", savedId); err != nil {
		return nil, errSavedGiftInvalid
	}
	if sv.UniqueId != 0 {
		return nil, errAlreadyUnique
	}
	g, err := s.loadGift(ctx, sv.GiftId)
	if err != nil || g == nil {
		return nil, errUpgradeUnavailable
	}
	formId := rand.Int63()
	if _, err = s.db().Exec(ctx,
		"insert into archer_payment_forms(form_id, user_id, peer_id, gift_id, message, hide_name, stars, used, created, kind, saved_id) values (?, ?, ?, ?, '', 0, ?, 0, ?, 'upgrade', ?)",
		formId, userId, userId, g.Id, int64(gcUpgradeStars), time.Now().Unix(), savedId); err != nil {
		return nil, mtproto.ErrInternalServerError
	}
	return mtproto.MakeTLPaymentsPaymentFormStarGift(&mtproto.Payments_PaymentForm{
		FormId: formId,
		Invoice: mtproto.MakeTLInvoice(&mtproto.Invoice{
			Currency: "XTR",
			Prices: []*mtproto.LabeledPrice{
				mtproto.MakeTLLabeledPrice(&mtproto.LabeledPrice{Label: baseTitle(g.Title), Amount: gcUpgradeStars}).To_LabeledPrice(),
			},
		}).To_Invoice(),
	}).To_Payments_PaymentForm(), nil
}

// rememberGiftMsgId - the message id of the gift in the recipient's chat (needed for pin / hide / upgrade)
func (s *Service) rememberGiftMsgId(ownerId, randomId, savedRowId int64) {
	ctx := context.Background()
	for i := 0; i < 15; i++ {
		time.Sleep(time.Second)
		var box struct {
			Id int32 `db:"user_message_box_id"`
		}
		if err := s.db().QueryRowPartial(ctx, &box, "select user_message_box_id from messages where user_id = ? and random_id = ? limit 1", ownerId, randomId); err == nil {
			_, _ = s.db().Exec(ctx, "update archer_saved_gifts set msg_id = ? where id = ?", box.Id, savedRowId)
			return
		}
	}
}

// backfillGiftMsgIds - safety net for gifts whose message id is still unknown
func (s *Service) backfillGiftMsgIds(ctx context.Context) {
	_, _ = s.db().Exec(ctx, `update archer_saved_gifts s set s.msg_id = coalesce((
		select m.user_message_box_id from messages m
		where m.user_id = s.owner_id and m.sender_user_id = s.from_id
		  and json_unquote(json_extract(m.message_data, '$.action.predicate_name')) = 'messageActionStarGift'
		  and cast(json_unquote(json_extract(m.message_data, '$.action.gift.id')) as signed) = s.gift_id
		order by abs(m.date2 - s.date) limit 1), 0)
		where s.msg_id = 0 and s.date < unix_timestamp() - 5`)
}

// buildSavedGifts - profile gift rows as the app shows them (viewer = who asks, owner = whose profile)
func (s *Service) buildSavedGifts(ctx context.Context, viewer, owner int64, rows []savedDO) ([]*mtproto.SavedStarGift, []int64) {
	md := struct{ UserId int64 }{viewer}
	cache := map[int64]*giftDO{}
	userIds := []int64{}
	list := make([]*mtproto.SavedStarGift, 0, len(rows))
	for _, r := range rows {
		g, ok := cache[r.GiftId]
		if !ok {
			g, _ = s.loadGift(ctx, r.GiftId)
			cache[r.GiftId] = g
		}
		if g == nil {
			continue
		}
		sg := &mtproto.SavedStarGift{
			NameHidden:  r.NameHidden != 0,
			Unsaved:     r.Unsaved != 0,
			Date:        r.Date,
			Gift:        makeStarGift(g),
			PinnedToTop: r.Pinned > 0,
		}
		if r.UniqueId != 0 {
			// upgraded: the collectible with its model / symbol / backdrop
			if u, err := s.loadUnique(ctx, "id = ?", r.UniqueId); err == nil && u != nil {
				sg.Gift = s.makeUniqueGift(ctx, u)
				sg.CanCraftAt = wrapperspb.Int32(1)
			}
		} else {
			sg.ConvertStars = wrapperspb.Int64(g.ConvertStars)
			sg.CanUpgrade = g.Stars > upgradableFrom
			if r.PrepaidUpgrade != 0 {
				sg.UpgradeStars = wrapperspb.Int64(gcUpgradeStars)
			}
		}
		if r.MsgId > 0 {
			sg.MsgId = wrapperspb.Int32(r.MsgId)
		}
		// a gift without a message (granted or upgraded from the catalogue) is referred to by its saved id: pinning needs it
		sg.SavedId = wrapperspb.Int64(r.Id)
		if r.NameHidden == 0 || md.UserId == owner {
			sg.FromId = mtproto.MakePeerUser(r.FromId)
			userIds = append(userIds, r.FromId)
		}
		if r.Message != "" {
			sg.Message = textWithEntities(r.Message)
		}
		list = append(list, mtproto.MakeTLSavedStarGift(sg).To_SavedStarGift())
	}

	return list, userIds
}

// PaymentsGetSavedStarGift - single gifts by their references (the "View" button of a gift message)
func (s *Service) PaymentsGetSavedStarGift(ctx context.Context, in *mtproto.TLPaymentsGetSavedStarGift) (*mtproto.Payments_SavedStarGifts, error) {
	md := metadata.RpcMetadataFromIncoming(ctx)
	rows := []savedDO{}
	for _, ref := range in.GetStargift() {
		id := s.savedGiftId(ctx, md.UserId, ref, 0)
		if id == 0 {
			continue
		}
		var r savedDO
		if err := s.db().QueryRowPartial(ctx, &r, "select id, owner_id, from_id, gift_id, message, name_hidden, unsaved, date, msg_id, pinned, unique_id, prepaid_upgrade from archer_saved_gifts where id = ? limit 1", id); err == nil {
			rows = append(rows, r)
		}
	}
	if len(rows) == 0 {
		return nil, errSavedGiftInvalid
	}
	list, userIds := s.buildSavedGifts(ctx, md.UserId, rows[0].OwnerId, rows)
	users := []*mtproto.User{}
	if len(userIds) > 0 {
		if mUsers, err := s.svcCtx.Dao.UserClient.UserGetMutableUsers(ctx, &userpb.TLUserGetMutableUsers{Id: userIds}); err == nil {
			users = mUsers.GetUserListByIdList(md.UserId, userIds...)
		}
	}
	return mtproto.MakeTLPaymentsSavedStarGifts(&mtproto.Payments_SavedStarGifts{Count: int32(len(list)), Gifts: list, Chats: []*mtproto.Chat{}, Users: users}).To_Payments_SavedStarGifts(), nil
}
