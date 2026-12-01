package service

// Resale of collectibles inside the app (Telegram's "resale" gifts):
//   * the gift catalogue marks every gift that has collectibles on sale for Stars: availability_resale (how many) and
//     resell_min_stars (the cheapest) - the app shows the "market" ribbon and "from N+"
//   * payments.getResaleStarGifts - the listed collectibles of one gift: sort by date / price / number, filter by
//     model, symbol and backdrop, with the attribute list and counters for the filter menus
//   * inputInvoiceStarGiftResale - buy one of them with Stars (for yourself or as a gift); the seller gets their share
//     exactly like a purchase on ArcherGram Market (buyUnique)

import (
	"context"
	"fmt"
	"math/rand"
	"net/url"
	"sort"
	"strconv"
	"time"

	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/proto/mtproto/rpc/metadata"
	"github.com/zeromicro/go-zero/core/logx"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

type resaleSummary struct {
	GiftId int64 `db:"gift_id"`
	N      int64 `db:"n"`
	Min    int64 `db:"mn"`
}

// resaleByGift - gift id -> listed for Stars (count, cheapest)
func (s *Service) resaleByGift(ctx context.Context) map[int64]resaleSummary {
	var rows []resaleSummary
	_ = s.db().QueryRowsPartial(ctx, &rows, "select gift_id, count(*) n, min(resell_amount) mn from archer_unique_gifts where resell_amount > 0 and resell_ton = 0 group by gift_id")
	out := make(map[int64]resaleSummary, len(rows))
	for _, r := range rows {
		out[r.GiftId] = r
	}
	return out
}

func applyResale(sg *mtproto.StarGift, r resaleSummary) {
	if r.N > 0 {
		sg.AvailabilityResale = wrapperspb.Int64(r.N)
		sg.ResellMinStars = wrapperspb.Int64(r.Min)
	}
}

// the document ids of a collectible's model / pattern (as the app shows them) for the attribute filters
func (s *Service) uniqueDocIds(ctx context.Context, u *uniqueDO) (model, pattern int64) {
	if g, _ := s.loadGift(ctx, u.GiftId); g != nil && g.Source != gcSource {
		model = g.DocumentId
		if d := s.ownPatternDoc(ctx, u.PatternName); d != nil {
			pattern = d.DocumentId
		}
		return
	}
	if s.gc != nil {
		gid := fmt.Sprintf("%d", u.GiftId)
		if d := s.gc.cachedDoc(ctx, "model:"+gid+":"+u.ModelName); d != nil {
			model = d.DocumentId
		}
		if d := s.gc.cachedDoc(ctx, "pattern:"+gid+":"+u.PatternName); d != nil {
			pattern = d.DocumentId
		}
	}
	return
}

func (s *Service) PaymentsGetResaleStarGifts(ctx context.Context, in *mtproto.TLPaymentsGetResaleStarGifts) (*mtproto.Payments_ResaleStarGifts, error) {
	md := metadata.RpcMetadataFromIncoming(ctx)
	var list []*uniqueDO
	if err := s.db().QueryRowsPartial(ctx, &list, "select "+uniqueCols+" from archer_unique_gifts where gift_id = ? and resell_amount > 0 and resell_ton = 0 and owner_id <> 0 limit 5000", in.GetGiftId()); err != nil {
		logx.WithContext(ctx).Errorf("payments.getResaleStarGifts: %v", err)
		return nil, mtproto.ErrInternalServerError
	}
	type item struct {
		u              *uniqueDO
		price          int64
		model, pattern int64
	}
	items := make([]item, 0, len(list))
	for _, u := range list {
		m, p := s.uniqueDocIds(ctx, u)
		items = append(items, item{u: u, price: s.resellOf(ctx, u.Id).Amount, model: m, pattern: p})
	}

	// filters: within one attribute kind any of the chosen values, between kinds all of them
	var fModel, fPattern map[int64]bool
	var fBackdrop map[int32]bool
	for _, a := range in.GetAttributes() {
		switch a.GetPredicateName() {
		case mtproto.Predicate_starGiftAttributeIdModel:
			if fModel == nil {
				fModel = map[int64]bool{}
			}
			fModel[a.GetDocumentId()] = true
		case mtproto.Predicate_starGiftAttributeIdPattern:
			if fPattern == nil {
				fPattern = map[int64]bool{}
			}
			fPattern[a.GetDocumentId()] = true
		case mtproto.Predicate_starGiftAttributeIdBackdrop:
			if fBackdrop == nil {
				fBackdrop = map[int32]bool{}
			}
			fBackdrop[a.GetBackdropId()] = true
		}
	}

	// attributes and counters of everything listed (for the filter menus)
	attrs := []*mtproto.StarGiftAttribute{}
	counters := []*mtproto.StarGiftAttributeCounter{}
	seenM, seenP, seenB := map[int64]int32{}, map[int64]int32{}, map[int32]int32{}
	sample := map[string]*uniqueDO{}
	for _, it := range items {
		if it.model != 0 {
			if seenM[it.model] == 0 {
				sample[fmt.Sprintf("m%d", it.model)] = it.u
			}
			seenM[it.model]++
		}
		if it.pattern != 0 {
			if seenP[it.pattern] == 0 {
				sample[fmt.Sprintf("p%d", it.pattern)] = it.u
			}
			seenP[it.pattern]++
		}
		if seenB[it.u.BackdropId] == 0 {
			sample[fmt.Sprintf("b%d", it.u.BackdropId)] = it.u
		}
		seenB[it.u.BackdropId]++
	}
	var hash int64 = 17
	for key, u := range sample {
		full := s.makeUniqueGift(ctx, u).GetAttributes()
		for _, a := range full {
			switch {
			case key[0] == 'm' && a.GetPredicateName() == mtproto.Predicate_starGiftAttributeModel:
				attrs = append(attrs, a)
				id := a.GetDocument().GetId()
				counters = append(counters, mtproto.MakeTLStarGiftAttributeCounter(&mtproto.StarGiftAttributeCounter{
					Attribute: mtproto.MakeTLStarGiftAttributeIdModel(&mtproto.StarGiftAttributeId{DocumentId: id}).To_StarGiftAttributeId(), Count: seenM[id]}).To_StarGiftAttributeCounter())
				hash = hash*31 + id
			case key[0] == 'p' && a.GetPredicateName() == mtproto.Predicate_starGiftAttributePattern:
				attrs = append(attrs, a)
				id := a.GetDocument().GetId()
				counters = append(counters, mtproto.MakeTLStarGiftAttributeCounter(&mtproto.StarGiftAttributeCounter{
					Attribute: mtproto.MakeTLStarGiftAttributeIdPattern(&mtproto.StarGiftAttributeId{DocumentId: id}).To_StarGiftAttributeId(), Count: seenP[id]}).To_StarGiftAttributeCounter())
				hash = hash*31 + id
			case key[0] == 'b' && a.GetPredicateName() == mtproto.Predicate_starGiftAttributeBackdrop:
				attrs = append(attrs, a)
				counters = append(counters, mtproto.MakeTLStarGiftAttributeCounter(&mtproto.StarGiftAttributeCounter{
					Attribute: mtproto.MakeTLStarGiftAttributeIdBackdrop(&mtproto.StarGiftAttributeId{BackdropId: a.GetBackdropId()}).To_StarGiftAttributeId(), Count: seenB[a.GetBackdropId()]}).To_StarGiftAttributeCounter())
				hash = hash*31 + int64(a.GetBackdropId())
			}
		}
	}

	filtered := items[:0:0]
	for _, it := range items {
		if fModel != nil && !fModel[it.model] || fPattern != nil && !fPattern[it.pattern] || fBackdrop != nil && !fBackdrop[it.u.BackdropId] {
			continue
		}
		filtered = append(filtered, it)
	}
	switch {
	case in.GetSortByPrice():
		sort.SliceStable(filtered, func(i, j int) bool { return filtered[i].price < filtered[j].price })
	case in.GetSortByNum():
		sort.SliceStable(filtered, func(i, j int) bool { return filtered[i].u.Num < filtered[j].u.Num })
	default: // newest listings first
		sort.SliceStable(filtered, func(i, j int) bool { return filtered[i].u.Id > filtered[j].u.Id })
	}

	offset, _ := strconv.Atoi(in.GetOffset())
	limit := int(in.GetLimit())
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	if offset < 0 || offset > len(filtered) {
		offset = len(filtered)
	}
	end := offset + limit
	if end > len(filtered) {
		end = len(filtered)
	}
	gifts := make([]*mtproto.StarGift, 0, end-offset)
	userIds := []int64{}
	for _, it := range filtered[offset:end] {
		gifts = append(gifts, s.makeUniqueGift(ctx, it.u))
		userIds = append(userIds, it.u.OwnerId)
	}
	res := &mtproto.Payments_ResaleStarGifts{
		Count: int32(len(filtered)), Gifts: gifts, Chats: []*mtproto.Chat{}, Users: s.storyUsers(ctx, md.UserId, userIds...),
	}
	if end < len(filtered) {
		res.NextOffset = wrapperspb.String(strconv.Itoa(end))
	}
	// the attribute list only when the app does not have this version yet
	if in.GetAttributesHash() == nil || in.GetAttributesHash().GetValue() != hash {
		res.Attributes = attrs
		res.AttributesHash = wrapperspb.Int64(hash)
	}
	res.Counters = counters
	return mtproto.MakeTLPaymentsResaleStarGifts(res).To_Payments_ResaleStarGifts(), nil
}

// resalePaymentForm - Stars invoice for buying a listed collectible (for yourself or for someone else)
func (s *Service) resalePaymentForm(ctx context.Context, userId int64, inv *mtproto.InputInvoice) (*mtproto.Payments_PaymentForm, error) {
	if inv.GetTon() {
		return nil, errPriceChanged // GRAM sales are bought on ArcherGram Market
	}
	slug := inv.GetSlug()
	if dec, err := url.PathUnescape(slug); err == nil {
		slug = dec
	}
	u, err := s.loadUnique(ctx, "slug = ?", slug)
	if err != nil || u == nil {
		return nil, errNotUnique
	}
	r := s.resellOf(ctx, u.Id)
	if r.Amount <= 0 || r.Ton {
		return nil, errNotForSale
	}
	if u.OwnerId == userId {
		return nil, errBuyOwnGift
	}
	to := peerUserId(userId, inv.GetToId_INPUTPEER())
	formId := rand.Int63()
	if _, err = s.db().Exec(ctx,
		"insert into archer_payment_forms(form_id, user_id, peer_id, gift_id, message, hide_name, stars, used, created, kind, include_upgrade) values (?, ?, ?, ?, '', 0, ?, 0, ?, 'resale', 0)",
		formId, userId, to, u.Id, r.Amount, time.Now().Unix()); err != nil {
		logx.WithContext(ctx).Errorf("resale form: %v", err)
		return nil, mtproto.ErrInternalServerError
	}
	return mtproto.MakeTLPaymentsPaymentFormStarGift(&mtproto.Payments_PaymentForm{
		FormId: formId,
		Invoice: mtproto.MakeTLInvoice(&mtproto.Invoice{
			Currency: "XTR",
			Prices:   []*mtproto.LabeledPrice{mtproto.MakeTLLabeledPrice(&mtproto.LabeledPrice{Label: baseTitle(u.Title), Amount: r.Amount}).To_LabeledPrice()},
		}).To_Invoice(),
	}).To_Payments_PaymentForm(), nil
}

// sendResaleForm - pay the invoice: the collectible goes to the buyer (or the friend it was bought for)
func (s *Service) sendResaleForm(ctx context.Context, buyer int64, f *formDO) (*mtproto.Payments_PaymentResult, error) {
	res, err := s.db().Exec(ctx, "update archer_payment_forms set used = 1 where form_id = ? and used = 0", f.FormId)
	if err != nil {
		return nil, mtproto.ErrInternalServerError
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, errFormExpired
	}
	u, err := s.loadUnique(ctx, "id = ?", f.GiftId)
	if err != nil || u == nil {
		return nil, errNotUnique
	}
	to := f.PeerId
	if to == 0 {
		to = buyer
	}
	md := metadata.RpcMetadataFromIncoming(ctx)
	got, err := s.buyUniqueFor(ctx, buyer, md.PermAuthKeyId, to, u, f.Stars, false)
	if err != nil {
		return nil, err
	}
	nb := s.balance(ctx, buyer)
	if s.isOwner(ctx, buyer) {
		nb = ownerUnlimited
	}
	upd := got
	if upd == nil || upd.GetPredicateName() != mtproto.Predicate_updates {
		upd = mtproto.MakeTLUpdates(&mtproto.Updates{Updates: []*mtproto.Update{}, Users: []*mtproto.User{}, Chats: []*mtproto.Chat{}, Date: int32(time.Now().Unix())}).To_Updates()
	}
	upd.Updates = append(upd.Updates, mtproto.MakeTLUpdateStarsBalance(&mtproto.Update{Balance_STARSAMOUNT: starsAmount(nb)}).To_Update())
	return mtproto.MakeTLPaymentsPaymentResult(&mtproto.Payments_PaymentResult{Updates: upd}).To_Payments_PaymentResult(), nil
}
