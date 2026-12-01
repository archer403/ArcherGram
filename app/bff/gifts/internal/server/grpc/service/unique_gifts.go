package service

// Stage 2: upgrade a Telegram gift (GiftChanges catalogue) to a unique collectible, like in Telegram:
// a random model, symbol (pattern) and backdrop weighted by their real rarity, and a serial number (#N).

import (
	"google.golang.org/protobuf/types/known/wrapperspb"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"net/url"
	"strings"
	"time"

	"github.com/teamgram/marmota/pkg/stores/sqlx"
	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/proto/mtproto/rpc/metadata"
	msgpb "github.com/teamgram/teamgram-server/app/messenger/msg/msg/msg"
	userpb "github.com/teamgram/teamgram-server/app/service/biz/user/user"
	"github.com/zeromicro/go-zero/core/logx"
	"google.golang.org/grpc/status"
)

var (
	errUpgradeUnavailable = status.Error(mtproto.ErrBadRequest, "STARGIFT_UPGRADE_UNAVAILABLE")
	errAlreadyUnique      = status.Error(mtproto.ErrBadRequest, "STARGIFT_ALREADY_UPGRADED")
	errUniqueNotFound     = status.Error(mtproto.ErrBadRequest, "STARGIFT_SLUG_INVALID")
)

type uniqueDO struct {
	Id               int64  `db:"id"`
	GiftId           int64  `db:"gift_id"`
	Num              int32  `db:"num"`
	Slug             string `db:"slug"`
	Title            string `db:"title"`
	OwnerId          int64  `db:"owner_id"`
	SavedId          int64  `db:"saved_id"`
	ModelName        string `db:"model_name"`
	ModelPermille    int32  `db:"model_permille"`
	PatternName      string `db:"pattern_name"`
	PatternPermille  int32  `db:"pattern_permille"`
	BackdropName     string `db:"backdrop_name"`
	BackdropId       int32  `db:"backdrop_id"`
	CenterColor      int32  `db:"center_color"`
	EdgeColor        int32  `db:"edge_color"`
	PatternColor     int32  `db:"pattern_color"`
	TextColor        int32  `db:"text_color"`
	BackdropPermille int32  `db:"backdrop_permille"`
	Created          int32  `db:"created"`
}

const uniqueCols = "id, gift_id, num, slug, title, owner_id, saved_id, model_name, model_permille, pattern_name, pattern_permille, " +
	"backdrop_name, backdrop_id, center_color, edge_color, pattern_color, text_color, backdrop_permille, created"

func (s *Service) loadUnique(ctx context.Context, where string, arg interface{}) (*uniqueDO, error) {
	u := &uniqueDO{}
	err := s.db().QueryRowPartial(ctx, u, "select "+uniqueCols+" from archer_unique_gifts where "+where+" limit 1", arg)
	if err != nil {
		if errors.Is(err, sqlx.ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return u, nil
}

// baseTitle - "Plush Pepe · GiftChanges" -> "Plush Pepe"
// uniqueSlug - link name of a collectible: Latin letters and digits of the title + "-" + number (like PlushPepe-1821)
func uniqueSlug(title string, num int32) string {
	b := strings.Builder{}
	for _, c := range strings.TrimSuffix(title, gcCredit) {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
			b.WriteRune(c)
		}
	}
	if b.Len() == 0 {
		b.WriteString("Gift")
	}
	return fmt.Sprintf("%s-%d", b.String(), num)
}

func baseTitle(t string) string {
	return strings.TrimSuffix(t, gcCredit)
}

// makeUniqueGift - starGiftUnique with the model / pattern animations (TGS from GiftChanges, cached in MinIO)
func (s *Service) makeUniqueGift(ctx context.Context, u *uniqueDO) *mtproto.StarGift {
	gid := fmt.Sprintf("%d", u.GiftId)
	attrs := []*mtproto.StarGiftAttribute{}
	if g, _ := s.loadGift(ctx, u.GiftId); g != nil && g.Source != gcSource {
		// ArcherGram gift: the model is the gift's own animation
		attrs = append(attrs, mtproto.MakeTLStarGiftAttributeModel(&mtproto.StarGiftAttribute{
			Name: u.ModelName, Document: makeDocument(g), Rarity: rarity(u.ModelPermille), RarityPermille: u.ModelPermille,
		}).To_StarGiftAttribute())
		if doc := s.ownPatternDoc(ctx, u.PatternName); doc != nil {
			attrs = append(attrs, mtproto.MakeTLStarGiftAttributePattern(&mtproto.StarGiftAttribute{
				Name: u.PatternName, Document: tgsDocument(doc, "⭐"), Rarity: rarity(u.PatternPermille), RarityPermille: u.PatternPermille,
			}).To_StarGiftAttribute())
		}
	} else if s.gc != nil {
		if doc, err := s.gc.ensureDoc(ctx, "model:"+gid+":"+u.ModelName, "/model/"+gid+"/"+url.PathEscape(u.ModelName)+".tgs"); err == nil {
			attrs = append(attrs, mtproto.MakeTLStarGiftAttributeModel(&mtproto.StarGiftAttribute{
				Name: u.ModelName, Document: tgsDocument(doc, "\U0001F381"), Rarity: rarity(u.ModelPermille), RarityPermille: u.ModelPermille,
			}).To_StarGiftAttribute())
		}
		if doc, err := s.gc.ensureDoc(ctx, "pattern:"+gid+":"+u.PatternName, "/pattern/"+gid+"/"+url.PathEscape(u.PatternName)+".tgs"); err == nil {
			attrs = append(attrs, mtproto.MakeTLStarGiftAttributePattern(&mtproto.StarGiftAttribute{
				Name: u.PatternName, Document: tgsDocument(doc, "⭐"), Rarity: rarity(u.PatternPermille), RarityPermille: u.PatternPermille,
			}).To_StarGiftAttribute())
		}
	}
	attrs = append(attrs, mtproto.MakeTLStarGiftAttributeBackdrop(&mtproto.StarGiftAttribute{
		Name: u.BackdropName, BackdropId: u.BackdropId, CenterColor: u.CenterColor, EdgeColor: u.EdgeColor,
		PatternColor: u.PatternColor, TextColor: u.TextColor, Rarity: rarity(u.BackdropPermille), RarityPermille: u.BackdropPermille,
	}).To_StarGiftAttribute())

	var issued struct {
		C int32 `db:"c"`
	}
	_ = s.db().QueryRowPartial(ctx, &issued, "select count(*) c from archer_unique_gifts where gift_id = ?", u.GiftId)
	return mtproto.MakeTLStarGiftUnique(&mtproto.StarGift{
		Id:                      u.Id,
		GiftId:                  u.GiftId,
		Title_STRING:            u.Title,
		Slug:                    u.Slug,
		Num:                     u.Num,
		OwnerId_FLAGPEER:        mtproto.MakePeerUser(u.OwnerId),
		Attributes:              attrs,
		ValueAmount:             wrapperspb.Int64(starsToMinor(s.valueStars(ctx, u), regionCurrency(ctx))),
		ValueCurrency:           wrapperspb.String(regionCurrency(ctx)),
		ValueUsdAmount:          wrapperspb.Int64(starsToMinor(s.valueStars(ctx, u), "USD")),
		CraftChancePermille:     wrapperspb.Int32(craftChance(u)),
		Crafted:                 s.isCrafted(ctx, u.Id),
		AvailabilityIssued:      issued.C,
		AvailabilityTotal_INT32: issued.C,
		ResellAmount:            resellAmounts(s.resellOf(ctx, u.Id)),
	}).To_StarGift()
}

// pick - weighted by rarity: a 0.5% model drops 4x less often than a 2% one
func pick(list []gcAttr) gcAttr {
	total := 0
	for _, a := range list {
		total += int(a.RarityPermille) + 1
	}
	r := rand.Intn(total)
	for _, a := range list {
		r -= int(a.RarityPermille) + 1
		if r < 0 {
			return a
		}
	}
	return list[len(list)-1]
}

// storedVariant - a random already-downloaded model / pattern of the gift (weighted by rarity), or fallback
func (s *Service) storedVariant(ctx context.Context, gid string, list []gcAttr, model bool, fallback gcAttr) gcAttr {
	ready := []gcAttr{}
	for _, a := range list {
		key := patternReq(gid, a.Name).key
		if model {
			key = modelReq(gid, a.Name).key
		}
		if s.gc.cachedDoc(ctx, key) != nil {
			ready = append(ready, a)
		}
	}
	if len(ready) == 0 {
		return fallback
	}
	return pick(ready)
}

// doUpgrade turns a saved Telegram gift into a unique one and posts the service message in the chat
func (s *Service) doUpgrade(ctx context.Context, userId, authKeyId, savedRowId int64) (*mtproto.Updates, error) {
	var sv savedDO
	if err := s.db().QueryRowPartial(ctx, &sv,
		"select id, owner_id, from_id, gift_id, message, name_hidden, unsaved, date, msg_id, pinned, unique_id, prepaid_upgrade from archer_saved_gifts where id = ? limit 1",
		savedRowId); err != nil || sv.OwnerId != userId {
		return nil, errSavedGiftInvalid
	}
	if sv.UniqueId != 0 {
		return nil, errAlreadyUnique
	}
	g, err := s.loadGift(ctx, sv.GiftId)
	if err != nil || g == nil || s.gc == nil || g.Stars <= upgradableFrom {
		return nil, errUpgradeUnavailable
	}
	var d gcDetail
	if g.Source == gcSource {
		body, err := s.gc.cachedJSON(ctx, fmt.Sprintf("gift:%d", g.Id), fmt.Sprintf("/gift/%d", g.Id), gcDetailTTL)
		if err != nil {
			return nil, errUpgradeUnavailable
		}
		if err = json.Unmarshal(body, &d); err != nil {
			return nil, errUpgradeUnavailable
		}
	} else {
		d = *s.ownDetail(ctx, g) // ArcherGram gift: the gift itself + symbols / backdrops from the pool
	}
	if len(d.Models) == 0 || len(d.Symbols) == 0 || len(d.Backdrops) == 0 {
		return nil, errUpgradeUnavailable
	}
	m, p, b := pick(d.Models), pick(d.Symbols), pick(d.Backdrops)
	if g.Source == gcSource {
		gid := fmt.Sprintf("%d", g.Id)
		docs := s.gc.fetchDocs(ctx, []docReq{modelReq(gid, m.Name), patternReq(gid, p.Name)}, 3*time.Second)
		if docs[modelReq(gid, m.Name).key] == nil {
			m = s.storedVariant(ctx, gid, d.Models, true, m)
		}
		if docs[patternReq(gid, p.Name).key] == nil {
			p = s.storedVariant(ctx, gid, d.Symbols, false, p)
		}
	}

	var cnt struct {
		C int32 `db:"c"`
	}
	_ = s.db().QueryRowPartial(ctx, &cnt, "select coalesce(max(num), 0) c from archer_unique_gifts where gift_id = ?", g.Id) // max, not count: crafted / burned gifts leave holes
	title := baseTitle(g.Title)
	u := &uniqueDO{
		Id: rand.Int63n(1<<62) + 1, GiftId: g.Id, Num: cnt.C + 1, Title: title, OwnerId: userId, SavedId: sv.Id,
		ModelName: m.Name, ModelPermille: m.RarityPermille, PatternName: p.Name, PatternPermille: p.RarityPermille,
		BackdropName: b.Name, BackdropId: b.BackdropId, CenterColor: b.CenterColor, EdgeColor: b.EdgeColor,
		PatternColor: b.PatternColor, TextColor: b.TextColor, BackdropPermille: b.RarityPermille, Created: int32(time.Now().Unix()),
	}
	u.Slug = uniqueSlug(title, u.Num)
	if _, err = s.db().Exec(ctx, "insert into archer_unique_gifts ("+uniqueCols+") values (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
		u.Id, u.GiftId, u.Num, u.Slug, u.Title, u.OwnerId, u.SavedId, u.ModelName, u.ModelPermille, u.PatternName, u.PatternPermille,
		u.BackdropName, u.BackdropId, u.CenterColor, u.EdgeColor, u.PatternColor, u.TextColor, u.BackdropPermille, u.Created); err != nil {
		logx.WithContext(ctx).Errorf("upgrade gift: %v", err)
		return nil, mtproto.ErrInternalServerError
	}
	_, _ = s.db().Exec(ctx, "update archer_saved_gifts set unique_id = ?, prepaid_upgrade = 0 where id = ?", u.Id, sv.Id)

	// "the gift was upgraded" in the chat where it was received
	peer := sv.FromId
	if peer == 0 {
		peer = userId
	}
	randomId := rand.Int63()
	message := mtproto.MakeTLMessageService(&mtproto.Message{
		Out:    true,
		FromId: mtproto.MakePeerUser(userId),
		PeerId: mtproto.MakePeerUser(peer),
		Date:   int32(time.Now().Unix()),
		Action: mtproto.MakeTLMessageActionStarGiftUnique(&mtproto.MessageAction{
			Upgrade: true,
			Saved:   true,
			Gift:    s.makeUniqueGift(ctx, u),
		}).To_MessageAction(),
	}).To_Message()
	return s.svcCtx.Dao.MsgClient.MsgSendMessageV2(ctx, &msgpb.TLMsgSendMessageV2{
		UserId:    userId,
		AuthKeyId: authKeyId,
		PeerType:  mtproto.PEER_USER,
		PeerId:    peer,
		Message: []*msgpb.OutboxMessage{
			msgpb.MakeTLOutboxMessage(&msgpb.OutboxMessage{NoWebpage: true, RandomId: randomId, Message: message}).To_OutboxMessage(),
		},
	})
}

// PaymentsUpgradeStarGift - free upgrade of a gift whose upgrade was prepaid by the sender (or the founder's own gifts)
func (s *Service) PaymentsUpgradeStarGift(ctx context.Context, in *mtproto.TLPaymentsUpgradeStarGift) (*mtproto.Updates, error) {
	md := metadata.RpcMetadataFromIncoming(ctx)
	id := s.savedGiftId(ctx, md.UserId, in.GetStargift(), in.GetMsgId())
	if id == 0 {
		return nil, errSavedGiftInvalid
	}
	var r struct {
		Prepaid int32 `db:"prepaid_upgrade"`
	}
	_ = s.db().QueryRowPartial(ctx, &r, "select prepaid_upgrade from archer_saved_gifts where id = ? limit 1", id)
	if r.Prepaid == 0 && !s.isOwner(ctx, md.UserId) {
		return nil, errUpgradeUnavailable
	}
	return s.doUpgrade(ctx, md.UserId, md.PermAuthKeyId, id)
}

// PaymentsGetUniqueStarGift - opens a collectible by its link name (slug)
func (s *Service) PaymentsGetUniqueStarGift(ctx context.Context, in *mtproto.TLPaymentsGetUniqueStarGift) (*mtproto.Payments_UniqueStarGift, error) {
	md := metadata.RpcMetadataFromIncoming(ctx)
	u, err := s.loadUnique(ctx, "slug = ?", in.GetSlug())
	if err != nil || u == nil {
		return nil, errUniqueNotFound
	}
	users := []*mtproto.User{}
	if mUsers, err := s.svcCtx.Dao.UserClient.UserGetMutableUsers(ctx, &userpb.TLUserGetMutableUsers{Id: []int64{u.OwnerId}}); err == nil {
		users = mUsers.GetUserListByIdList(md.UserId, u.OwnerId)
	}
	return mtproto.MakeTLPaymentsUniqueStarGift(&mtproto.Payments_UniqueStarGift{
		Gift:  s.makeUniqueGift(ctx, u),
		Chats: []*mtproto.Chat{},
		Users: users,
	}).To_Payments_UniqueStarGift(), nil
}
