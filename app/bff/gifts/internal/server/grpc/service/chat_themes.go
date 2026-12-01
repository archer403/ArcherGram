package service

// Chat themes (Settings -> Chat settings -> Color theme, and the theme of a private chat), like Telegram:
// emoji themes, each with a light and a dark variant (bubble colors + a gradient background).

import (
	"context"
	"math/rand"
	"time"

	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/proto/mtproto/rpc/metadata"
	"github.com/teamgram/teamgram-server/app/bff/configuration/apphook"
	msgpb "github.com/teamgram/teamgram-server/app/messenger/msg/msg/msg"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

type chatThemeDef struct {
	Emoji             string
	Accent            int32
	DayOut, NightOut  []int32
	DayBg, NightBg    []int32
}

var chatThemeDefs = []chatThemeDef{
	{"🏠", 0x3E88F7, []int32{0x3E88F7}, []int32{0x3E88F7}, []int32{0xDBDDBB, 0x6BA587, 0xD5D88D, 0x88B884}, []int32{0x0E1E31, 0x23415C, 0x112437, 0x284E6E}},
	{"🐥", 0x51AE4E, []int32{0x6DC75F, 0xA6D85F}, []int32{0x3E9F3B, 0x7AB22F}, []int32{0xF4EFC8, 0xD7E5A8, 0xEFE7B5, 0xC8DE96}, []int32{0x1B2414, 0x2E3B1E, 0x1D2A16, 0x354425}},
	{"⛄", 0x5DA5DB, []int32{0x6AB4E8, 0x8EC9F0}, []int32{0x3A7EB8, 0x5C9AD0}, []int32{0xE3EEF7, 0xC3DBEE, 0xEAF3FA, 0xB7D3EA}, []int32{0x141E2B, 0x22344A, 0x182536, 0x2B425E}},
	{"💎", 0x6F7CE8, []int32{0x7C6CF0, 0x5AA6F5, 0x6FD3E6}, []int32{0x6450D6, 0x3D7FD6, 0x2FA7BF}, []int32{0xD8DEF6, 0xB9C4F1, 0xE3E0F7, 0xA9BAEC}, []int32{0x16132E, 0x271F4A, 0x1A1838, 0x302858}},
	{"👨‍🏫", 0xD99A3A, []int32{0xF0B85A, 0xE58F44}, []int32{0xC98A2E, 0xB86B2A}, []int32{0xF5E6C8, 0xE9CF9C, 0xF4E1B5, 0xDDBF86}, []int32{0x2A1F12, 0x3D2D18, 0x2E2214, 0x4A361C}},
	{"🌷", 0xE45C8E, []int32{0xF27DA0, 0xE95A86}, []int32{0xC94B78, 0xA83C68}, []int32{0xF7DCE5, 0xEDB7C9, 0xF9E4EB, 0xE6A5BC}, []int32{0x2B141D, 0x45202F, 0x331822, 0x55283A}},
	{"💜", 0x9B5DE5, []int32{0xB07BF0, 0x8D5AE6}, []int32{0x8C4FD6, 0x6B3BB5}, []int32{0xE8DDF7, 0xCDB8EF, 0xEEE5F9, 0xBFA6EA}, []int32{0x1E1430, 0x32204F, 0x24183A, 0x3D2862}},
	{"🎄", 0x3E9D5A, []int32{0x4CB46B, 0x2E8F57}, []int32{0x2F8A4C, 0x1F6E3E}, []int32{0xDCEBD8, 0xB8D7B0, 0xE5F0DF, 0xA7CC9E}, []int32{0x12201A, 0x1E3529, 0x15281E, 0x264333}},
	{"🎮", 0xE5547A, []int32{0xF0607A, 0xA866F5, 0x5AA6F5}, []int32{0xD3425F, 0x8D4FDB, 0x3D7FD6}, []int32{0xE3E0F7, 0xF3D3E0, 0xD8E6F7, 0xEBD9F5}, []int32{0x1B1430, 0x2E1838, 0x152038, 0x2A1A40}},
}

func themeColors(c []int32) (a, b, d, e *wrapperspb.Int32Value) {
	at := func(i int) *wrapperspb.Int32Value {
		if i < len(c) {
			return wrapperspb.Int32(c[i])
		}
		return nil
	}
	return at(0), at(1), at(2), at(3)
}

func themeSettings(i int, d chatThemeDef, dark bool) *mtproto.ThemeSettings {
	out := d.DayOut
	base := mtproto.MakeTLBaseThemeClassic(&mtproto.BaseTheme{}).To_BaseTheme()
	if dark {
		out = d.NightOut
		base = mtproto.MakeTLBaseThemeNight(&mtproto.BaseTheme{}).To_BaseTheme()
	}
	return mtproto.MakeTLThemeSettings(&mtproto.ThemeSettings{
		BaseTheme: base, AccentColor: d.Accent, MessageColors: out, Wallpaper: themeWallPaper(i, dark),
		OutboxAccentColor: wrapperspb.Int32(d.Accent),
	}).To_ThemeSettings()
}

func chatThemesList() []*mtproto.Theme { return chatThemesListAs(false) }

// chatThemesListAs - isDefault: the same themes as account.getThemes returns them (Settings -> Chat settings -> Color theme)
func chatThemesListAs(isDefault bool) []*mtproto.Theme {
	out := make([]*mtproto.Theme, 0, len(chatThemeDefs))
	for i, d := range chatThemeDefs {
		out = append(out, mtproto.MakeTLTheme(&mtproto.Theme{
			Default: isDefault, ForChat: !isDefault, Id: int64(5_000_000_000 + i), AccessHash: int64(9_000_000 + i),
			Slug: "archer-theme-" + string(rune('a'+i)), Title: d.Emoji,
			Settings: []*mtproto.ThemeSettings{themeSettings(i, d, false), themeSettings(i, d, true)},
			Emoticon: wrapperspb.String(d.Emoji),
		}).To_Theme())
	}
	return out
}

const chatThemesHash = 7700002

func (s *Service) AccountGetChatThemes(ctx context.Context, in *mtproto.TLAccountGetChatThemes) (*mtproto.Account_Themes, error) {
	if in.GetHash() == chatThemesHash {
		return mtproto.MakeTLAccountThemesNotModified(&mtproto.Account_Themes{}).To_Account_Themes(), nil
	}
	return mtproto.MakeTLAccountThemes(&mtproto.Account_Themes{Hash: chatThemesHash, Themes: chatThemesList()}).To_Account_Themes(), nil
}

func (s *Service) AccountGetThemes(ctx context.Context, in *mtproto.TLAccountGetThemes) (*mtproto.Account_Themes, error) {
	// the "Color theme" row of the chat settings is built from the default themes of account.getThemes
	return mtproto.MakeTLAccountThemes(&mtproto.Account_Themes{Hash: 0, Themes: chatThemesListAs(true)}).To_Account_Themes(), nil
}

func (s *Service) AccountGetTheme(ctx context.Context, in *mtproto.TLAccountGetTheme) (*mtproto.Theme, error) {
	return nil, status.Error(mtproto.ErrBadRequest, "THEME_INVALID")
}

func (s *Service) AccountGetUniqueGiftChatThemes(ctx context.Context, in *mtproto.TLAccountGetUniqueGiftChatThemes) (*mtproto.Account_ChatThemes, error) {
	return mtproto.MakeTLAccountChatThemes(&mtproto.Account_ChatThemes{Themes: []*mtproto.ChatTheme{}, Chats: []*mtproto.Chat{}, Users: []*mtproto.User{}}).To_Account_ChatThemes(), nil
}

func (s *Service) AccountSaveTheme(ctx context.Context, in *mtproto.TLAccountSaveTheme) (*mtproto.Bool, error) {
	return mtproto.BoolTrue, nil
}

func (s *Service) AccountInstallTheme(ctx context.Context, in *mtproto.TLAccountInstallTheme) (*mtproto.Bool, error) {
	return mtproto.BoolTrue, nil
}

// ---------------------------------------------------------------- the theme of a private chat

func (s *Service) chatThemeInit() {
	go s.wallPatternInit()
	_, _ = s.db().Exec(context.Background(), "create table if not exists archer_chat_theme(user_id bigint not null, peer_id bigint not null, emoticon varchar(32) not null, primary key(user_id, peer_id)) default charset=utf8mb4")
	apphook.ChatThemeFor = func(ctx context.Context, userId, peerId int64) string {
		var r struct {
			E string `db:"emoticon"`
		}
		if err := s.db().QueryRowPartial(ctx, &r, "select emoticon from archer_chat_theme where user_id = ? and peer_id = ? limit 1", userId, peerId); err != nil {
			return ""
		}
		return r.E
	}
}

func (s *Service) MessagesSetChatTheme(ctx context.Context, in *mtproto.TLMessagesSetChatTheme) (*mtproto.Updates, error) {
	md := metadata.RpcMetadataFromIncoming(ctx)
	peer := mtproto.FromInputPeer2(md.UserId, in.GetPeer())
	if !peer.IsUser() {
		return nil, status.Error(mtproto.ErrBadRequest, "PEER_ID_INVALID")
	}
	emo := in.GetEmoticon()
	if t := in.GetTheme(); t != nil && t.GetPredicateName() == mtproto.Predicate_inputChatTheme {
		emo = t.GetEmoticon()
	}
	if t := in.GetTheme(); t != nil && t.GetPredicateName() == mtproto.Predicate_inputChatThemeEmpty {
		emo = ""
	}
	for _, p := range [][2]int64{{md.UserId, peer.PeerId}, {peer.PeerId, md.UserId}} {
		if emo == "" {
			_, _ = s.db().Exec(ctx, "delete from archer_chat_theme where user_id = ? and peer_id = ?", p[0], p[1])
		} else {
			_, _ = s.db().Exec(ctx, "replace into archer_chat_theme(user_id, peer_id, emoticon) values (?, ?, ?)", p[0], p[1], emo)
		}
	}
	action := mtproto.MakeTLMessageActionSetChatTheme(&mtproto.MessageAction{
		Emoticon: emo,
		Theme:    mtproto.MakeTLChatTheme(&mtproto.ChatTheme{Emoticon: emo}).To_ChatTheme(),
	}).To_MessageAction()
	msg := mtproto.MakeTLMessageService(&mtproto.Message{
		Out: true, FromId: mtproto.MakePeerUser(md.UserId), PeerId: peer.ToPeer(), Date: int32(time.Now().Unix()), Action: action,
	}).To_Message()
	return s.svcCtx.Dao.MsgClient.MsgSendMessageV2(ctx, &msgpb.TLMsgSendMessageV2{
		UserId: md.UserId, AuthKeyId: md.PermAuthKeyId, PeerType: peer.PeerType, PeerId: peer.PeerId,
		Message: []*msgpb.OutboxMessage{msgpb.MakeTLOutboxMessage(&msgpb.OutboxMessage{NoWebpage: true, RandomId: rand.Int63(), Message: msg}).To_OutboxMessage()},
	})
}
