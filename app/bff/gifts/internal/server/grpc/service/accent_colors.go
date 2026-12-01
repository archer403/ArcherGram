package service

// Profile / name colors with a background emoji (account.updateColor, help.getPeerColors,
// help.getPeerProfileColors, account.getDefaultBackgroundEmojis).
//
// Palettes: Telegram's own palette values are served only by Telegram's servers, so ArcherGram builds its
// palettes from the 7 base accent colors hard-coded in TDLib (td/telegram/ThemeManager.cpp, base_colors):
// red, orange, violet, green, cyan, blue, pink. Light / dark shades are derived from them.
//
// Background emojis: like in Telegram only monochrome emoji (text_color, Bot API "needs_repainting") are offered, they
// are repainted in the profile color. Ids are Telegram's original custom emoji ids kept by the sticker import.

import (
	"context"

	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/proto/mtproto/rpc/metadata"
	userpb "github.com/teamgram/teamgram-server/app/service/biz/user/user"
	"github.com/zeromicro/go-zero/core/logx"
	"google.golang.org/grpc/status"
)

const (
	nameColorsN    = 21 // 7 single + 14 two-tone, laid out 7 per row by the client
	profileColorsN = 16 // laid out 8 per row by the client
)

// pairOf - color i: 0..6 a base color, 7..20 two-tone pairs of base colors
func pairOf(i int) (int32, int32) {
	if i < 7 {
		return accentBase[i], -1
	}
	k := (i - 7) % 7
	return accentBase[k], accentBase[(k+1+(i-7)/7)%7]
}

// TDLib ThemeManager.cpp: int32 base_colors[] = {0xDF2020, 0xDFA520, 0xA040A0, 0x208020, 0x20DFDF, 0x2044DF, 0xDF1493};
var accentBase = []int32{0xDF2020, 0xDFA520, 0xA040A0, 0x208020, 0x20DFDF, 0x2044DF, 0xDF1493}

const (
	colorsHash        = 0x41524303 // bump when the palettes change
	backgroundEmojiMx = 120
)

var (
	errPremiumRequired = status.Error(mtproto.ErrForbidden, "PREMIUM_ACCOUNT_REQUIRED")
	errColorInvalid    = status.Error(mtproto.ErrBadRequest, "COLOR_INVALID")
)

// mix - blends c towards t (0..255) by k/100
func mix(c int32, t int32, k int32) int32 {
	ch := func(sh uint) int32 {
		a := (c >> sh) & 0xff
		b := (t >> sh) & 0xff
		return (a + (b-a)*k/100) & 0xff
	}
	return ch(16)<<16 | ch(8)<<8 | ch(0)
}

func lighten(c int32, k int32) int32 { return mix(c, 0xFFFFFF, k) }
func darken(c int32, k int32) int32  { return mix(c, 0x000000, k) }

func peerColorOption(id int32, set, dark *mtproto.Help_PeerColorSet) *mtproto.Help_PeerColorOption {
	return mtproto.MakeTLHelpPeerColorOption(&mtproto.Help_PeerColorOption{
		ColorId: id, Colors: set, DarkColors: dark,
	}).To_Help_PeerColorOption()
}

// HelpGetPeerColors - name colors (0..6 are the classic single colors)
func (s *Service) HelpGetPeerColors(ctx context.Context, in *mtproto.TLHelpGetPeerColors) (*mtproto.Help_PeerColors, error) {
	if in.GetHash() == colorsHash {
		return mtproto.MakeTLHelpPeerColorsNotModified(nil).To_Help_PeerColors(), nil
	}
	list := make([]*mtproto.Help_PeerColorOption, 0, nameColorsN)
	for i := 0; i < nameColorsN; i++ {
		a, b := pairOf(i)
		light := []int32{darken(a, 10)}
		dark := []int32{lighten(a, 25)}
		if b >= 0 { // two-tone name colors (7..20): stripes on replies and links
			light = append(light, darken(b, 10))
			dark = append(dark, lighten(b, 25))
		}
		list = append(list, peerColorOption(int32(i),
			mtproto.MakeTLHelpPeerColorSet(&mtproto.Help_PeerColorSet{Colors: light}).To_Help_PeerColorSet(),
			mtproto.MakeTLHelpPeerColorSet(&mtproto.Help_PeerColorSet{Colors: dark}).To_Help_PeerColorSet()))
	}
	return mtproto.MakeTLHelpPeerColors(&mtproto.Help_PeerColors{Hash: colorsHash, Colors: list}).To_Help_PeerColors(), nil
}

func profileSet(palette []int32, bg1, bg2, st1, st2 int32) *mtproto.Help_PeerColorSet {
	return mtproto.MakeTLHelpPeerColorProfileSet(&mtproto.Help_PeerColorSet{
		PaletteColors: palette,
		BgColors:      []int32{bg1, bg2},
		StoryColors:   []int32{st1, st2},
	}).To_Help_PeerColorSet()
}

// HelpGetPeerProfileColors - profile page backgrounds
func (s *Service) HelpGetPeerProfileColors(ctx context.Context, in *mtproto.TLHelpGetPeerProfileColors) (*mtproto.Help_PeerColors, error) {
	if in.GetHash() == colorsHash {
		return mtproto.MakeTLHelpPeerColorsNotModified(nil).To_Help_PeerColors(), nil
	}
	list := make([]*mtproto.Help_PeerColorOption, 0, profileColorsN)
	for i := 0; i < profileColorsN; i++ {
		var a, b int32
		switch {
		case i < 7:
			a, b = accentBase[i], -1
		case i < 14:
			a, b = pairOf(i)
		case i == 14:
			a, b = 0x5C6670, -1 // graphite
		default:
			a, b = 0x2B2D33, 0x5C6670 // night
		}
		// two-tone palettes show both colors in the picker circle
		pl, pd := []int32{a}, []int32{lighten(a, 10)}
		if b < 0 {
			b = darken(a, 8)
		} else {
			pl, pd = append(pl, b), append(pd, lighten(b, 10))
		}
		light := profileSet(pl, lighten(a, 18), b, lighten(a, 35), b)
		dark := profileSet(pd, darken(a, 30), darken(b, 50), lighten(a, 30), darken(b, 10))
		list = append(list, peerColorOption(int32(i), light, dark))
	}
	return mtproto.MakeTLHelpPeerColors(&mtproto.Help_PeerColors{Hash: colorsHash, Colors: list}).To_Help_PeerColors(), nil
}

// AccountGetDefaultBackgroundEmojis - the first emojis of every imported emoji set
func (s *Service) AccountGetDefaultBackgroundEmojis(ctx context.Context, in *mtproto.TLAccountGetDefaultBackgroundEmojis) (*mtproto.EmojiList, error) {
	var rows []struct {
		DocId int64 `db:"doc_id"`
	}
	err := s.db().QueryRowsPartial(ctx, &rows, `select t.doc_id from archer_stickers t join archer_sticker_sets s on s.id = t.set_id
		where s.kind = 'emoji' and t.text_color = 1 order by s.created, s.id, t.pos limit ?`, backgroundEmojiMx)
	if err != nil {
		logx.WithContext(ctx).Errorf("account.getDefaultBackgroundEmojis - %v", err)
	}
	ids := make([]int64, 0, len(rows))
	var hash int64 = 1
	for _, r := range rows {
		ids = append(ids, r.DocId)
		hash = hash*31 + r.DocId
	}
	if hash == in.GetHash() && len(ids) > 0 {
		return mtproto.MakeTLEmojiListNotModified(nil).To_EmojiList(), nil
	}
	return mtproto.MakeTLEmojiList(&mtproto.EmojiList{Hash: hash, DocumentId: ids}).To_EmojiList(), nil
}

// AccountUpdateColor - saves the name / profile color and its background emoji; an empty color resets it
func (s *Service) AccountUpdateColor(ctx context.Context, in *mtproto.TLAccountUpdateColor) (*mtproto.Bool, error) {
	md := metadata.RpcMetadataFromIncoming(ctx)

	var (
		color   int32 = -1
		emojiId int64
	)
	if pc := in.GetColor_FLAGPEERCOLOR(); pc != nil {
		if pc.GetPredicateName() == mtproto.Predicate_peerColorCollectible {
			return nil, errColorInvalid
		}
		if v := pc.GetColor(); v != nil {
			color = v.GetValue()
		}
		if v := pc.GetBackgroundEmojiId_FLAGINT64(); v != nil {
			emojiId = v.GetValue()
		} else {
			emojiId = pc.GetBackgroundEmojiId_INT64()
		}
	}
	if v := in.GetColor_FLAGINT32(); v != nil {
		color = v.GetValue()
	}
	if v := in.GetBackgroundEmojiId(); v != nil {
		emojiId = v.GetValue()
	}
	maxColor := int32(nameColorsN)
	if in.GetForProfile() {
		maxColor = profileColorsN
	}
	if color >= maxColor || color < -1 {
		return nil, errColorInvalid
	}
	// a profile color or a background emoji is a Premium feature, like in Telegram; resetting is always allowed
	if (in.GetForProfile() || emojiId != 0) && (color >= 0 || emojiId != 0) && !s.isPremium(ctx, md.UserId) {
		return nil, errPremiumRequired
	}

	if _, err := s.svcCtx.Dao.UserClient.UserSetColor(ctx, &userpb.TLUserSetColor{
		UserId:            md.UserId,
		ForProfile:        in.GetForProfile(),
		Color:             color + 1, // stored as index + 1, 0 = default
		BackgroundEmojiId: emojiId,
	}); err != nil {
		logx.WithContext(ctx).Errorf("account.updateColor - %v", err)
		return nil, mtproto.ErrInternalServerError
	}
	return mtproto.BoolTrue, nil
}
