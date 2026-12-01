package service

// Value of a collectible in the money of the user's region ("Ценность" row and its "подробнее" sheet).
// The estimate comes from the price of the gift in Stars and the rarity of its model / pattern / backdrop.

import (
	"context"
	"math"

	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/proto/mtproto/rpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// starUsd - what one Star is worth in US dollars
const starUsd = 0.02

// regionCurrency - currency by the app language of the request
func regionCurrency(ctx context.Context) string {
	switch metadata.RpcMetadataFromIncoming(ctx).LangCode {
	case "ru":
		return "RUB"
	case "uk":
		return "UAH"
	case "kk":
		return "KZT"
	case "be":
		return "BYN"
	case "uz":
		return "UZS"
	case "de", "fr", "it", "es", "nl", "pt", "pl":
		return "EUR"
	}
	return "USD"
}

func usdTo(cur string) float64 {
	switch cur {
	case "RUB":
		return 91
	case "UAH":
		return 41
	case "KZT":
		return 480
	case "BYN":
		return 3.3
	case "UZS":
		return 12700
	case "EUR":
		return 0.92
	}
	return 1
}

// starsToMinor - Stars in the minor units (cents) of a currency
func starsToMinor(stars float64, cur string) int64 {
	return int64(math.Round(stars * starUsd * usdTo(cur) * 100))
}

func (s *Service) valueStars(ctx context.Context, u *uniqueDO) float64 {
	base := int64(100)
	if g, _ := s.loadGift(ctx, u.GiftId); g != nil && g.Stars > 0 {
		base = g.Stars
	}
	rar := 3000 - float64(u.ModelPermille+u.PatternPermille+u.BackdropPermille)
	if rar < 0 {
		rar = 0
	}
	return float64(base) * (1 + rar/700)
}

func (s *Service) PaymentsGetUniqueStarGiftValueInfo(ctx context.Context, in *mtproto.TLPaymentsGetUniqueStarGiftValueInfo) (*mtproto.Payments_UniqueStarGiftValueInfo, error) {
	u, err := s.loadUnique(ctx, "slug = ?", in.GetSlug())
	if err != nil || u == nil {
		return nil, status.Error(mtproto.ErrBadRequest, "SLUG_INVALID")
	}
	cur := regionCurrency(ctx)
	v := s.valueStars(ctx, u)
	var base int64 = 100
	if g, _ := s.loadGift(ctx, u.GiftId); g != nil && g.Stars > 0 {
		base = g.Stars
	}
	var l struct {
		N  int32 `db:"n"`
		Mn int64 `db:"mn"`
	}
	_ = s.db().QueryRowPartial(ctx, &l, "select count(*) n, coalesce(min(resell_amount),0) mn from archer_unique_gifts where gift_id = ? and resell_amount > 0 and resell_ton = 0", u.GiftId)
	floor := v * 0.6
	if l.N > 0 && l.Mn > 0 {
		floor = float64(l.Mn)
	}
	res := &mtproto.Payments_UniqueStarGiftValueInfo{
		ValueIsAverage:   true,
		Currency:         cur,
		Value:            starsToMinor(v, cur),
		InitialSaleDate:  u.Created,
		InitialSaleStars: base,
		InitialSalePrice: starsToMinor(float64(base), cur),
		FloorPrice:       wrapperspb.Int64(starsToMinor(floor, cur)),
		AveragePrice:     wrapperspb.Int64(starsToMinor(v*0.9, cur)),
		ListedCount:      wrapperspb.Int32(l.N),
	}
	return mtproto.MakeTLPaymentsUniqueStarGiftValueInfo(res).To_Payments_UniqueStarGiftValueInfo(), nil
}
