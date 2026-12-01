package service

// ArcherGram server-side bots (BotFather, ID bot): inline keyboards like Telegram's - with button colors
// (keyboardButtonStyle: primary blue, success green, danger red) and premium emoji icons - plus callback buttons
// (messages.getBotCallbackAnswer) that edit the bot's message in place, as Telegram bots do.

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/proto/mtproto/rpc/metadata"
	msgpb "github.com/teamgram/teamgram-server/app/messenger/msg/msg/msg"
	"github.com/zeromicro/go-zero/core/logx"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// premium emoji (animated emoji pack on the server) used as button icons
const (
	iconBot     int64 = 5188217332748527444 // robot
	iconEdit    int64 = 5334673106202010226 // pencil
	iconAdd     int64 = 5226945370684140473 // plus
	iconOk      int64 = 5427009714745517609 // check mark
	iconCross   int64 = 5465665476971471368 // cross
	iconStar    int64 = 5435957248314579621 // star
	iconSetting int64 = 5431449001532594346 // lightning
)

type kbBtn struct {
	Text   string
	Data   string // callback data
	Url    string // url button
	WebApp string // web app button url
	Copy   string // copy-text button
	Style  string // "", "primary", "success", "danger"
	Icon   int64  // premium emoji document id
}

func cb(text, data string) kbBtn { return kbBtn{Text: text, Data: data} }

func (b kbBtn) with(style string, icon int64) kbBtn {
	b.Style, b.Icon = style, icon
	return b
}

func kbStyle(b kbBtn) *mtproto.KeyboardButtonStyle {
	if b.Style == "" && b.Icon == 0 {
		return nil
	}
	st := &mtproto.KeyboardButtonStyle{BgPrimary: b.Style == "primary", BgSuccess: b.Style == "success", BgDanger: b.Style == "danger"}
	if b.Icon != 0 {
		st.Icon = wrapperspb.Int64(b.Icon)
	}
	return mtproto.MakeTLKeyboardButtonStyle(st).To_KeyboardButtonStyle()
}

func inlineMarkup(rows [][]kbBtn) *mtproto.ReplyMarkup {
	// newer layers: replyInlineMarkup with keyboardInlineButton (style + typed action)
	inl := make([]*mtproto.KeyboardInlineButtonRow, 0, len(rows))
	for _, r := range rows {
		btns := make([]*mtproto.KeyboardInlineButton, 0, len(r))
		for _, b := range r {
			var t *mtproto.InlineButtonType
			switch {
			case b.WebApp != "":
				t = mtproto.MakeTLInlineButtonTypeWebView(&mtproto.InlineButtonType{Url: b.WebApp}).To_InlineButtonType()
			case b.Url != "":
				t = mtproto.MakeTLInlineButtonTypeUrl(&mtproto.InlineButtonType{Url: b.Url}).To_InlineButtonType()
			case b.Copy != "":
				t = mtproto.MakeTLInlineButtonTypeCopy(&mtproto.InlineButtonType{CopyText: b.Copy}).To_InlineButtonType()
			default:
				t = mtproto.MakeTLInlineButtonTypeCallback(&mtproto.InlineButtonType{Data: []byte(b.Data)}).To_InlineButtonType()
			}
			btns = append(btns, mtproto.MakeTLKeyboardInlineButton(&mtproto.KeyboardInlineButton{Text: b.Text, Style: kbStyle(b), Type: t}).To_KeyboardInlineButton())
		}
		inl = append(inl, mtproto.MakeTLKeyboardInlineButtonRow(&mtproto.KeyboardInlineButtonRow{Buttons: btns}).To_KeyboardInlineButtonRow())
	}
	// older layers: keyboardButtonRow
	out := make([]*mtproto.KeyboardButtonRow, 0, len(rows))
	for _, r := range rows {
		btns := make([]*mtproto.KeyboardButton, 0, len(r))
		for _, b := range r {
			kb := &mtproto.KeyboardButton{Text: b.Text, Style: kbStyle(b)}
			switch {
			case b.WebApp != "":
				kb.Url = b.WebApp
				btns = append(btns, mtproto.MakeTLKeyboardButtonWebView(kb).To_KeyboardButton())
			case b.Url != "":
				kb.Url = b.Url
				btns = append(btns, mtproto.MakeTLKeyboardButtonUrl(kb).To_KeyboardButton())
			case b.Copy != "":
				kb.CopyText = b.Copy
				btns = append(btns, mtproto.MakeTLKeyboardButtonCopy(kb).To_KeyboardButton())
			default:
				kb.Data = []byte(b.Data)
				btns = append(btns, mtproto.MakeTLKeyboardButtonCallback(kb).To_KeyboardButton())
			}
		}
		out = append(out, mtproto.MakeTLKeyboardButtonRow(&mtproto.KeyboardButtonRow{Buttons: btns}).To_KeyboardButtonRow())
	}
	return mtproto.MakeTLReplyInlineMarkup(&mtproto.ReplyMarkup{Rows_VECTORKEYBOARDBUTTONROW: out, Rows_VECTORKEYBOARDINLINEBUTTONROW: inl}).To_ReplyMarkup()
}

// botSend - a message from a server-side bot to a user, with an optional inline keyboard
func (s *Service) botSend(ctx context.Context, botId, to int64, text string, entities []*mtproto.MessageEntity, markup *mtproto.ReplyMarkup) {
	if entities == nil {
		entities = []*mtproto.MessageEntity{}
	}
	msg := mtproto.MakeTLMessage(&mtproto.Message{
		Out: true, Date: int32(time.Now().Unix()), FromId: mtproto.MakePeerUser(botId),
		PeerId: mtproto.MakeTLPeerUser(&mtproto.Peer{UserId: to}).To_Peer(), Message: text, Entities: entities, ReplyMarkup: markup,
	}).To_Message()
	if _, err := s.svcCtx.Dao.MsgClient.MsgPushUserMessage(ctx, &msgpb.TLMsgPushUserMessage{
		UserId: botId, AuthKeyId: 0, PeerType: mtproto.PEER_USER, PeerId: to, PushType: 0, // 0: a regular send - the bot keeps its copy, so it can edit it
		Message: msgpb.MakeTLOutboxMessage(&msgpb.OutboxMessage{RandomId: randomAccessHash(), Message: msg}).To_OutboxMessage(),
	}); err != nil {
		logx.Errorf("bot %d: send to %d: %v", botId, to, err)
	}
}

// botEdit - edits the bot's message that the user sees as userMsgId (text + keyboard), like editMessageText
func (s *Service) botEdit(ctx context.Context, botId, uid int64, userMsgId int32, text string, entities []*mtproto.MessageEntity, markup *mtproto.ReplyMarkup) bool {
	var row struct {
		BoxId     int32  `db:"user_message_box_id"`
		Dialog1   int64  `db:"dialog_id1"`
		Dialog2   int64  `db:"dialog_id2"`
		DialogMsg int64  `db:"dialog_message_id"`
		RandomId  int64  `db:"random_id"`
		Data      string `db:"message_data"`
	}
	err := s.db().QueryRowPartial(ctx, &row, `select b.user_message_box_id, b.dialog_id1, b.dialog_id2, b.dialog_message_id, b.random_id, b.message_data
		from messages u join messages b on b.dialog_message_id = u.dialog_message_id and b.user_id = ?
		where u.user_id = ? and u.user_message_box_id = ? and u.sender_user_id = ? limit 1`, botId, uid, userMsgId, botId)
	if err != nil || row.BoxId == 0 {
		return false
	}
	m := &mtproto.Message{}
	if err = json.Unmarshal([]byte(row.Data), m); err != nil {
		return false
	}
	if entities == nil {
		entities = []*mtproto.MessageEntity{}
	}
	m.Message, m.Entities, m.ReplyMarkup = text, entities, markup
	m.EditDate = wrapperspb.Int32(int32(time.Now().Unix()))
	m.EditHide = true
	newMsg := mtproto.MakeTLMessage(m).To_Message()
	dst := mtproto.MakeTLMessageBox(&mtproto.MessageBox{
		UserId: botId, MessageId: row.BoxId, SenderUserId: botId, PeerType: mtproto.PEER_USER, PeerId: uid,
		RandomId: row.RandomId, DialogId1: row.Dialog1, DialogId2: row.Dialog2, DialogMessageId: row.DialogMsg, Message: newMsg,
	}).To_MessageBox()
	if _, err = s.svcCtx.Dao.MsgClient.MsgEditMessageV2(ctx, &msgpb.TLMsgEditMessageV2{
		UserId: botId, AuthKeyId: 0, PeerType: mtproto.PEER_USER, PeerId: uid, EditType: msgpb.EditTypeNormal,
		NewMessage: msgpb.MakeTLOutboxMessage(&msgpb.OutboxMessage{NoWebpage: true, Message: newMsg}).To_OutboxMessage(),
		DstMessage: dst,
	}); err != nil {
		logx.Errorf("bot %d: edit %d for %d: %v", botId, row.BoxId, uid, err)
		return false
	}
	return true
}

// ---------------------------------------------------------------- callbacks

// callbackHandler - returns the toast text ("" = none) and whether it is an alert
type callbackHandler func(ctx context.Context, uid int64, msgId int32, data string) (string, bool)

var botCallbacks = struct {
	sync.RWMutex
	m map[int64]callbackHandler
}{m: map[int64]callbackHandler{}}

func registerBotCallbacks(botId int64, h callbackHandler) {
	botCallbacks.Lock()
	botCallbacks.m[botId] = h
	botCallbacks.Unlock()
}

// MessagesGetBotCallbackAnswer
// messages.getBotCallbackAnswer#9342ca07 flags:# game:flags.1?true peer:InputPeer msg_id:int data:flags.0?bytes password:flags.2?InputCheckPasswordSRP = messages.BotCallbackAnswer;
func (s *Service) MessagesGetBotCallbackAnswer(ctx context.Context, in *mtproto.TLMessagesGetBotCallbackAnswer) (*mtproto.Messages_BotCallbackAnswer, error) {
	md := metadata.RpcMetadataFromIncoming(ctx)
	botId := in.GetPeer().GetUserId()
	botCallbacks.RLock()
	h := botCallbacks.m[botId]
	botCallbacks.RUnlock()
	answer := &mtproto.Messages_BotCallbackAnswer{CacheTime: 0}
	if h == nil {
		// a bot run through the Bot API: its program answers the callback_query
		if a := s.bapiCallbackFromRPC(ctx, in); a != nil {
			return a, nil
		}
	}
	if h != nil {
		text, alert := h(ctx, md.UserId, in.GetMsgId(), strings.TrimSpace(string(in.GetData())))
		if text != "" {
			answer.Message = wrapperspb.String(text)
			answer.Alert = alert
		}
	}
	return mtproto.MakeTLMessagesBotCallbackAnswer(answer).To_Messages_BotCallbackAnswer(), nil
}

// replyKeyboard - the buttons under the input field (like @SpamBot of Telegram); nil rows hide the keyboard
func replyKeyboard(rows ...[]string) *mtproto.ReplyMarkup {
	if len(rows) == 0 {
		return mtproto.MakeTLReplyKeyboardHide(&mtproto.ReplyMarkup{}).To_ReplyMarkup()
	}
	out := make([]*mtproto.KeyboardButtonRow, 0, len(rows))
	for _, r := range rows {
		btns := make([]*mtproto.KeyboardButton, 0, len(r))
		for _, t := range r {
			btns = append(btns, mtproto.MakeTLKeyboardButton(&mtproto.KeyboardButton{Text: t}).To_KeyboardButton())
		}
		out = append(out, mtproto.MakeTLKeyboardButtonRow(&mtproto.KeyboardButtonRow{Buttons: btns}).To_KeyboardButtonRow())
	}
	return mtproto.MakeTLReplyKeyboardMarkup(&mtproto.ReplyMarkup{Resize: true, SingleUse: true, Rows_VECTORKEYBOARDBUTTONROW: out}).To_ReplyMarkup()
}
