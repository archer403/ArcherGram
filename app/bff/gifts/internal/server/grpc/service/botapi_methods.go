package service

// Bot API methods: messages (text, media, keyboards), edits, deletes, bot profile, commands, menu button, files.

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/png"
	"io"
	"math/rand"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/disintegration/imaging"
	"github.com/minio/minio-go/v7"
	"github.com/teamgram/proto/mtproto"
	msgpb "github.com/teamgram/teamgram-server/app/messenger/msg/msg/msg"
	userpb "github.com/teamgram/teamgram-server/app/service/biz/user/user"
	"github.com/zeromicro/go-zero/core/logx"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

type bapiRow struct {
	Id        int64  `db:"id"`
	Box       int32  `db:"user_message_box_id"`
	Sender    int64  `db:"sender_user_id"`
	PeerType  int32  `db:"peer_type"`
	PeerId    int64  `db:"peer_id"`
	Data      string `db:"message_data"`
	Deleted   bool   `db:"deleted"`
	DialogMsg int64  `db:"dialog_message_id"`
	Dialog1   int64  `db:"dialog_id1"`
	Dialog2   int64  `db:"dialog_id2"`
	RandomId  int64  `db:"random_id"`
}

// an incoming private message keeps the receiver in peer_id: the other side is its sender
const bapiRowCols = "id, user_message_box_id, sender_user_id, peer_type, if(peer_type = 2 and sender_user_id <> user_id, sender_user_id, peer_id) peer_id, message_data, deleted, dialog_message_id, dialog_id1, dialog_id2, random_id"

func (s *Service) bapiCall(ctx context.Context, botId int64, method string, q *bapiReq) (interface{}, *bapiError) {
	switch strings.ToLower(method) {
	case "getme":
		return s.bapiGetMe(ctx, botId)
	case "logout", "close":
		return true, nil
	case "getupdates":
		return s.bapiGetUpdates(ctx, botId, q)
	case "setwebhook":
		return s.bapiSetWebhook(ctx, botId, q)
	case "deletewebhook":
		return s.bapiDeleteWebhook(ctx, botId, q)
	case "getwebhookinfo":
		return s.bapiWebhookInfo(ctx, botId)
	case "sendmessage":
		return s.bapiSendMessage(ctx, botId, q)
	case "sendphoto":
		return s.bapiSendMedia(ctx, botId, q, "photo")
	case "senddocument":
		return s.bapiSendMedia(ctx, botId, q, "document")
	case "sendsticker":
		return s.bapiSendMedia(ctx, botId, q, "sticker")
	case "sendvideo":
		return s.bapiSendMedia(ctx, botId, q, "video")
	case "sendanimation":
		return s.bapiSendMedia(ctx, botId, q, "animation")
	case "sendaudio":
		return s.bapiSendMedia(ctx, botId, q, "audio")
	case "sendvoice":
		return s.bapiSendMedia(ctx, botId, q, "voice")
	case "sendvideonote":
		return s.bapiSendMedia(ctx, botId, q, "video_note")
	case "sendcontact":
		return s.bapiSendContact(ctx, botId, q)
	case "sendlocation":
		return s.bapiSendLocation(ctx, botId, q)
	case "copymessage":
		return s.bapiCopy(ctx, botId, q, false)
	case "forwardmessage":
		return s.bapiCopy(ctx, botId, q, true)
	case "editmessagetext":
		return s.bapiEditText(ctx, botId, q, "text")
	case "editmessagecaption":
		return s.bapiEditText(ctx, botId, q, "caption")
	case "editmessagereplymarkup":
		return s.bapiEditText(ctx, botId, q, "markup")
	case "deletemessage":
		return s.bapiDelete(ctx, botId, q, []int32{int32(q.int("message_id"))})
	case "deletemessages":
		var ids []int32
		if err := q.obj("message_ids", &ids); err != nil || len(ids) == 0 {
			return nil, bad("message identifiers are not specified")
		}
		return s.bapiDelete(ctx, botId, q, ids)
	case "answercallbackquery":
		return bapiAnswerCallback(q)
	case "sendchataction":
		return true, nil
	case "getchat":
		pt, pid, e := s.bapiResolveChat(ctx, botId, q.str("chat_id"), false)
		if e != nil {
			return nil, e
		}
		c := s.bapiChat(ctx, pt, pid)
		c["accent_color_id"] = 0
		c["max_reaction_count"] = 11
		return c, nil
	case "getchatmember":
		return s.bapiChatMember(ctx, botId, q)
	case "getchatmembercount":
		pt, pid, e := s.bapiResolveChat(ctx, botId, q.str("chat_id"), false)
		if e != nil {
			return nil, e
		}
		if pt == mtproto.PEER_USER {
			return 2, nil
		}
		var c struct {
			N int `db:"participant_count"`
		}
		_ = s.db().QueryRowPartial(ctx, &c, "select participant_count from chats where id = ? limit 1", pid)
		return c.N, nil
	case "getuserprofilephotos":
		return map[string]interface{}{"total_count": 0, "photos": []interface{}{}}, nil
	case "setmycommands":
		return s.bapiSetCommands(ctx, botId, q)
	case "getmycommands":
		return s.bapiGetCommands(ctx, botId), nil
	case "deletemycommands":
		_, _ = s.db().Exec(ctx, "delete from bot_commands where bot_id = ?", botId)
		s.bumpBotInfo(ctx, botId)
		return true, nil
	case "setmyname":
		name := strings.TrimSpace(q.str("name"))
		if name == "" || len([]rune(name)) > 64 {
			return nil, bad("bot name is invalid")
		}
		if _, err := s.svcCtx.Dao.UserClient.UserUpdateFirstAndLastName(ctx, &userpb.TLUserUpdateFirstAndLastName{UserId: botId, FirstName: name}); err != nil {
			return nil, bad("%v", err)
		}
		return true, nil
	case "getmyname":
		u := s.bapiUser(ctx, botId)
		return map[string]interface{}{"name": u["first_name"]}, nil
	case "setmydescription":
		d := q.str("description")
		if len([]rune(d)) > 512 {
			return nil, bad("description is too long")
		}
		_, _ = s.db().Exec(ctx, "update bots set description = ?, bot_info_version = bot_info_version + 1 where bot_id = ?", d, botId)
		return true, nil
	case "getmydescription":
		var b struct {
			D string `db:"description"`
		}
		_ = s.db().QueryRowPartial(ctx, &b, "select description from bots where bot_id = ? limit 1", botId)
		return map[string]interface{}{"description": b.D}, nil
	case "setmyshortdescription":
		d := q.str("short_description")
		if len([]rune(d)) > 120 {
			return nil, bad("short description is too long")
		}
		if _, err := s.svcCtx.Dao.UserClient.UserUpdateAbout(ctx, &userpb.TLUserUpdateAbout{UserId: botId, About: d}); err != nil {
			return nil, bad("%v", err)
		}
		return true, nil
	case "getmyshortdescription":
		var u struct {
			A string `db:"about"`
		}
		_ = s.db().QueryRowPartial(ctx, &u, "select about from users where id = ? limit 1", botId)
		return map[string]interface{}{"short_description": u.A}, nil
	case "setchatmenubutton":
		return s.bapiSetMenuButton(ctx, botId, q)
	case "getchatmenubutton":
		var m struct {
			Text string `db:"text"`
			Url  string `db:"url"`
		}
		_ = s.db().QueryRowPartial(ctx, &m, "select text, url from archer_bot_menu where bot_id = ? limit 1", botId)
		if m.Url == "" {
			return map[string]interface{}{"type": "commands"}, nil
		}
		return map[string]interface{}{"type": "web_app", "text": m.Text, "web_app": map[string]string{"url": m.Url}}, nil
	case "getfile":
		return s.bapiGetFile(ctx, q.str("file_id"))
	case "setmydefaultadministratorrights", "setchatpermissions", "pinchatmessage", "unpinchatmessage", "unpinallchatmessages", "setmessagereaction":
		return true, nil
	case "getmydefaultadministratorrights":
		return map[string]interface{}{"is_anonymous": false, "can_manage_chat": false, "can_delete_messages": false, "can_manage_video_chats": false,
			"can_restrict_members": false, "can_promote_members": false, "can_change_info": false, "can_invite_users": false,
			"can_post_stories": false, "can_edit_stories": false, "can_delete_stories": false}, nil
	}
	return nil, &bapiError{404, "Not Found: method not found"}
}

func (s *Service) bumpBotInfo(ctx context.Context, botId int64) {
	_, _ = s.db().Exec(ctx, "update bots set bot_info_version = bot_info_version + 1 where bot_id = ?", botId)
}

// ---------------------------------------------------------------- users, chats, messages as Bot API objects

type bapiUserRow struct {
	Id       int64  `db:"id"`
	First    string `db:"first_name"`
	Last     string `db:"last_name"`
	Username string `db:"username"`
	Bot      bool   `db:"bot"`
	Premium  bool   `db:"premium"`
}

var bapiUserCache sync.Map // id -> cachedUser

type cachedUser struct {
	u  bapiUserRow
	at time.Time
}

func (s *Service) bapiUserRow(ctx context.Context, id int64) bapiUserRow {
	if v, ok := bapiUserCache.Load(id); ok && time.Since(v.(cachedUser).at) < time.Minute {
		return v.(cachedUser).u
	}
	var u bapiUserRow
	_ = s.db().QueryRowPartial(ctx, &u, "select id, first_name, last_name, username, (is_bot = 1 or user_type = 3) bot, premium from users where id = ? limit 1", id)
	if u.Id == 0 {
		u.Id = id
	}
	bapiUserCache.Store(id, cachedUser{u: u, at: time.Now()})
	return u
}

func (s *Service) bapiUser(ctx context.Context, id int64) map[string]interface{} {
	u := s.bapiUserRow(ctx, id)
	first := u.First
	if first == "" {
		first = "Deleted Account"
	}
	m := map[string]interface{}{"id": u.Id, "is_bot": u.Bot, "first_name": first}
	if u.Last != "" {
		m["last_name"] = u.Last
	}
	if u.Username != "" {
		m["username"] = u.Username
	}
	if u.Premium {
		m["is_premium"] = true
	}
	if !u.Bot {
		m["language_code"] = "ru"
	}
	return m
}

func (s *Service) bapiChat(ctx context.Context, peerType int32, peerId int64) map[string]interface{} {
	if peerType == mtproto.PEER_CHAT {
		var c struct {
			Title string `db:"title"`
		}
		_ = s.db().QueryRowPartial(ctx, &c, "select title from chats where id = ? limit 1", peerId)
		return map[string]interface{}{"id": -peerId, "type": "group", "title": c.Title, "all_members_are_administrators": false}
	}
	u := s.bapiUser(ctx, peerId)
	m := map[string]interface{}{"id": peerId, "type": "private", "first_name": u["first_name"]}
	for _, k := range []string{"last_name", "username"} {
		if v, ok := u[k]; ok {
			m[k] = v
		}
	}
	return m
}

func (s *Service) bapiGetMe(ctx context.Context, botId int64) (interface{}, *bapiError) {
	var b struct {
		NoChats bool   `db:"bot_nochats"`
		History bool   `db:"bot_chat_history"`
		MainApp string `db:"url"`
	}
	_ = s.db().QueryRowPartial(ctx, &b, "select b.bot_nochats, b.bot_chat_history, coalesce(m.url, '') url from bots b left join archer_bot_menu m on m.bot_id = b.bot_id where b.bot_id = ? limit 1", botId)
	u := s.bapiUser(ctx, botId)
	u["is_bot"] = true
	delete(u, "language_code")
	u["can_join_groups"] = !b.NoChats
	u["can_read_all_group_messages"] = b.History
	u["supports_inline_queries"] = false
	u["can_connect_to_business"] = false
	u["has_main_web_app"] = b.MainApp != ""
	return u, nil
}

func (s *Service) bapiRowByBox(ctx context.Context, botId int64, box int32) *bapiRow {
	var rows []*bapiRow
	_ = s.db().QueryRowsPartial(ctx, &rows, "select "+bapiRowCols+" from messages where user_id = ? and user_message_box_id = ? limit 1", botId, box)
	if len(rows) == 0 || rows[0].Deleted {
		return nil
	}
	return rows[0]
}

// bapiMessage - a message of the bot's box as a Bot API Message
func (s *Service) bapiMessage(ctx context.Context, botId int64, r *bapiRow, m *mtproto.Message, depth int) map[string]interface{} {
	out := map[string]interface{}{"message_id": r.Box, "date": m.GetDate(), "chat": s.bapiChat(ctx, r.PeerType, r.PeerId)}
	sender := r.Sender
	if sender == 0 && m.GetFromId() != nil {
		sender = m.GetFromId().GetUserId()
	}
	if sender == 0 && r.PeerType == mtproto.PEER_USER {
		sender = r.PeerId
	}
	out["from"] = s.bapiUser(ctx, sender)
	if m.GetEditDate() != nil && m.GetEditDate().Value > 0 {
		out["edit_date"] = m.GetEditDate().Value
	}
	users := func(id int64) map[string]interface{} { return s.bapiUser(ctx, id) }
	ents := entitiesToBapi(m.GetEntities(), users)
	if sender != botId {
		ents = autoEntities(m.GetMessage(), ents)
	}
	media := m.GetMedia()
	if media != nil && media.GetPredicateName() != "" && media.GetPredicateName() != mtproto.Predicate_messageMediaEmpty && media.GetPredicateName() != mtproto.Predicate_messageMediaWebPage {
		for k, v := range s.bapiMedia(ctx, media) {
			out[k] = v
		}
		if m.GetMessage() != "" {
			out["caption"] = m.GetMessage()
			if len(ents) > 0 {
				out["caption_entities"] = ents
			}
		}
	} else {
		out["text"] = m.GetMessage()
		if len(ents) > 0 {
			out["entities"] = ents
		}
	}
	if id := replyToId(m); id > 0 && depth == 0 {
		if rr := s.bapiRowByBox(ctx, botId, id); rr != nil {
			rm := &mtproto.Message{}
			if json.Unmarshal([]byte(rr.Data), rm) == nil {
				out["reply_to_message"] = s.bapiMessage(ctx, botId, rr, rm, 1)
			}
		}
	}
	if f := m.GetFwdFrom(); f != nil {
		if p := f.GetFromId(); p != nil && p.GetUserId() != 0 {
			fu := s.bapiUser(ctx, p.GetUserId())
			out["forward_origin"] = map[string]interface{}{"type": "user", "date": f.GetDate(), "sender_user": fu}
			out["forward_from"] = fu
			out["forward_date"] = f.GetDate()
		} else if n := f.GetFromName(); n != nil {
			out["forward_origin"] = map[string]interface{}{"type": "hidden_user", "date": f.GetDate(), "sender_user_name": n.Value}
			out["forward_sender_name"] = n.Value
			out["forward_date"] = f.GetDate()
		}
	}
	if kb := markupToBapi(m.GetReplyMarkup()); kb != nil {
		out["reply_markup"] = kb
	}
	return out
}

func markupToBapi(rm *mtproto.ReplyMarkup) map[string]interface{} {
	if rm == nil || rm.GetPredicateName() != mtproto.Predicate_replyInlineMarkup {
		return nil
	}
	rows := [][]map[string]interface{}{}
	for _, r := range rm.GetRows_VECTORKEYBOARDBUTTONROW() {
		row := []map[string]interface{}{}
		for _, b := range r.GetButtons() {
			x := map[string]interface{}{"text": b.GetText()}
			switch b.GetPredicateName() {
			case mtproto.Predicate_keyboardButtonCallback:
				x["callback_data"] = string(b.GetData())
			case mtproto.Predicate_keyboardButtonUrl:
				x["url"] = b.GetUrl()
			case mtproto.Predicate_keyboardButtonWebView, mtproto.Predicate_keyboardButtonSimpleWebView:
				x["web_app"] = map[string]string{"url": b.GetUrl()}
			case mtproto.Predicate_keyboardButtonCopy:
				x["copy_text"] = map[string]string{"text": b.GetCopyText()}
			}
			if st := b.GetStyle(); st != nil {
				switch {
				case st.GetBgPrimary():
					x["style"] = "primary"
				case st.GetBgSuccess():
					x["style"] = "success"
				case st.GetBgDanger():
					x["style"] = "danger"
				}
				if st.GetIcon() != nil {
					x["icon_custom_emoji_id"] = strconv.FormatInt(st.GetIcon().Value, 10)
				}
			}
			row = append(row, x)
		}
		rows = append(rows, row)
	}
	return map[string]interface{}{"inline_keyboard": rows}
}

// ---------------------------------------------------------------- file ids

var bapiFileSeen sync.Map

func fileSig(payload string) string {
	m := hmac.New(sha256.New, append([]byte("bapi-file:"), adminSecret...))
	m.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil)[:12])
}

// file_id = AG<base64(kind:id:size)>.<signature>; kind p = photo, d = document
func makeFileId(kind string, id int64, size string) string {
	p := fmt.Sprintf("%s:%d:%s", kind, id, size)
	return "AG" + base64.RawURLEncoding.EncodeToString([]byte(p)) + "." + fileSig(p)
}

func uniqueFileId(kind string, id int64, size string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf("%s%d%s", kind, id, size)))
}

func parseFileId(fid string) (kind string, id int64, size string, ok bool) {
	if !strings.HasPrefix(fid, "AG") {
		return
	}
	dot := strings.LastIndexByte(fid, '.')
	if dot < 0 {
		return
	}
	raw, err := base64.RawURLEncoding.DecodeString(fid[2:dot])
	if err != nil || !hmac.Equal([]byte(fileSig(string(raw))), []byte(fid[dot+1:])) {
		return
	}
	p := strings.SplitN(string(raw), ":", 3)
	if len(p) != 3 {
		return
	}
	id, err = strconv.ParseInt(p[1], 10, 64)
	return p[0], id, p[2], err == nil
}

// rememberMedia - keeps the photo / document object, so its file_id can be sent again
func (s *Service) rememberMedia(ctx context.Context, kind string, id int64, obj interface{}) {
	k := fmt.Sprintf("%s:%d", kind, id)
	if _, ok := bapiFileSeen.Load(k); ok {
		return
	}
	raw, _ := json.Marshal(obj)
	if _, err := s.db().Exec(ctx, "insert ignore into archer_bot_file(k, data) values (?, ?)", k, string(raw)); err == nil {
		bapiFileSeen.Store(k, true)
	}
}

func (s *Service) loadMedia(ctx context.Context, fid string) (*mtproto.Photo, *mtproto.Document, string, *bapiError) {
	kind, id, size, ok := parseFileId(fid)
	if !ok {
		return nil, nil, "", bad("wrong file identifier/HTTP URL specified")
	}
	var r struct {
		Data string `db:"data"`
	}
	if err := s.db().QueryRowPartial(ctx, &r, "select data from archer_bot_file where k = ? limit 1", fmt.Sprintf("%s:%d", kind, id)); err != nil || r.Data == "" {
		return nil, nil, "", bad("wrong file identifier/HTTP URL specified")
	}
	if kind == "p" {
		p := &mtproto.Photo{}
		if json.Unmarshal([]byte(r.Data), p) != nil {
			return nil, nil, "", bad("wrong file identifier/HTTP URL specified")
		}
		return mtproto.MakeTLPhoto(p).To_Photo(), nil, size, nil
	}
	d := &mtproto.Document{}
	if json.Unmarshal([]byte(r.Data), d) != nil {
		return nil, nil, "", bad("wrong file identifier/HTTP URL specified")
	}
	return nil, mtproto.MakeTLDocument(d).To_Document(), size, nil
}

func docSize(d *mtproto.Document) int64 {
	if d.GetSize2_INT64() > 0 {
		return d.GetSize2_INT64()
	}
	if d.GetSize2() > 0 {
		return d.GetSize2()
	}
	return int64(d.GetSize2_INT32())
}

func (s *Service) bapiMedia(ctx context.Context, md *mtproto.MessageMedia) map[string]interface{} {
	switch md.GetPredicateName() {
	case mtproto.Predicate_messageMediaPhoto:
		p := md.GetPhoto_FLAGPHOTO()
		if p == nil || p.GetId() == 0 {
			return nil
		}
		s.rememberMedia(ctx, "p", p.GetId(), p)
		sizes := []map[string]interface{}{}
		for _, sz := range p.GetSizes() {
			var size int32
			switch sz.GetPredicateName() {
			case mtproto.Predicate_photoSize:
				size = sz.GetSize2()
			case mtproto.Predicate_photoSizeProgressive:
				if n := len(sz.GetSizes()); n > 0 {
					size = sz.GetSizes()[n-1]
				}
			default:
				continue
			}
			sizes = append(sizes, map[string]interface{}{"file_id": makeFileId("p", p.GetId(), sz.GetType()), "file_unique_id": uniqueFileId("p", p.GetId(), sz.GetType()),
				"width": sz.GetW(), "height": sz.GetH(), "file_size": size})
		}
		return map[string]interface{}{"photo": sizes}
	case mtproto.Predicate_messageMediaDocument:
		d := md.GetDocument()
		if d == nil || d.GetId() == 0 {
			return nil
		}
		s.rememberMedia(ctx, "d", d.GetId(), d)
		return docToBapi(d)
	case mtproto.Predicate_messageMediaContact:
		c := map[string]interface{}{"phone_number": md.GetPhoneNumber(), "first_name": md.GetFirstName()}
		if md.GetLastName() != "" {
			c["last_name"] = md.GetLastName()
		}
		if md.GetUserId() != 0 {
			c["user_id"] = md.GetUserId()
		}
		if md.GetVcard() != "" {
			c["vcard"] = md.GetVcard()
		}
		return map[string]interface{}{"contact": c}
	case mtproto.Predicate_messageMediaGeo, mtproto.Predicate_messageMediaGeoLive:
		if g := md.GetGeo(); g != nil {
			return map[string]interface{}{"location": map[string]interface{}{"latitude": g.GetLat(), "longitude": g.GetLong()}}
		}
	}
	return nil
}

func docToBapi(d *mtproto.Document) map[string]interface{} {
	var (
		w, h                                                  int32
		dur                                                   float64
		sticker, emoji, animated, video, round, audio, voice bool
		fileName, alt, title, performer                       string
	)
	for _, a := range d.GetAttributes() {
		switch a.GetPredicateName() {
		case mtproto.Predicate_documentAttributeSticker:
			sticker, alt = true, a.GetAlt()
		case mtproto.Predicate_documentAttributeCustomEmoji:
			sticker, emoji, alt = true, true, a.GetAlt()
		case mtproto.Predicate_documentAttributeImageSize:
			w, h = a.GetW(), a.GetH()
		case mtproto.Predicate_documentAttributeAnimated:
			animated = true
		case mtproto.Predicate_documentAttributeVideo:
			video, round = true, a.GetRoundMessage()
			w, h = a.GetW(), a.GetH()
			dur = maxDur(a)
		case mtproto.Predicate_documentAttributeAudio:
			audio, voice = true, a.GetVoice()
			dur = maxDur(a)
			if a.GetTitle() != nil {
				title = a.GetTitle().Value
			}
			if a.GetPerformer() != nil {
				performer = a.GetPerformer().Value
			}
		case mtproto.Predicate_documentAttributeFilename:
			fileName = a.GetFileName()
		}
	}
	base := func() map[string]interface{} {
		m := map[string]interface{}{"file_id": makeFileId("d", d.GetId(), ""), "file_unique_id": uniqueFileId("d", d.GetId(), ""), "file_size": docSize(d)}
		return m
	}
	mimeT := d.GetMimeType()
	out := map[string]interface{}{}
	switch {
	case sticker:
		m := base()
		if w == 0 {
			w, h = 512, 512
		}
		m["width"], m["height"], m["emoji"] = w, h, alt
		m["is_animated"] = mimeT == "application/x-tgsticker"
		m["is_video"] = mimeT == "video/webm"
		m["type"] = "regular"
		if emoji {
			m["type"] = "custom_emoji"
			m["custom_emoji_id"] = strconv.FormatInt(d.GetId(), 10)
		}
		out["sticker"] = m
	case round:
		m := base()
		m["length"], m["duration"] = w, int(dur)
		out["video_note"] = m
	case video && animated:
		m := base()
		m["width"], m["height"], m["duration"], m["mime_type"] = w, h, int(dur), mimeT
		if fileName != "" {
			m["file_name"] = fileName
		}
		out["animation"] = m
		out["document"] = m
	case video:
		m := base()
		m["width"], m["height"], m["duration"], m["mime_type"] = w, h, int(dur), mimeT
		if fileName != "" {
			m["file_name"] = fileName
		}
		out["video"] = m
	case voice:
		m := base()
		m["duration"], m["mime_type"] = int(dur), mimeT
		out["voice"] = m
	case audio:
		m := base()
		m["duration"], m["mime_type"] = int(dur), mimeT
		if title != "" {
			m["title"] = title
		}
		if performer != "" {
			m["performer"] = performer
		}
		if fileName != "" {
			m["file_name"] = fileName
		}
		out["audio"] = m
	default:
		m := base()
		m["mime_type"] = mimeT
		if fileName != "" {
			m["file_name"] = fileName
		}
		out["document"] = m
	}
	return out
}

func maxDur(a *mtproto.DocumentAttribute) float64 {
	d := a.GetDuration()
	if a.GetDuration_FLOAT64() > d {
		d = a.GetDuration_FLOAT64()
	}
	if float64(a.GetDuration_INT32()) > d {
		d = float64(a.GetDuration_INT32())
	}
	return d
}

// ---------------------------------------------------------------- chats

// bapiResolveChat - chat_id: a user id, -<group id> or @username; sending needs the user to have started the bot
func (s *Service) bapiResolveChat(ctx context.Context, botId int64, v string, forSend bool) (int32, int64, *bapiError) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, 0, bad("chat_id is empty")
	}
	var pt int32
	var pid int64
	if strings.HasPrefix(v, "@") {
		var u struct {
			PeerType int32 `db:"peer_type"`
			PeerId   int64 `db:"peer_id"`
		}
		if err := s.db().QueryRowPartial(ctx, &u, "select peer_type, peer_id from username where username = ? and deleted = 0 limit 1", v[1:]); err != nil || u.PeerId == 0 {
			return 0, 0, bad("chat not found")
		}
		pt, pid = u.PeerType, u.PeerId
	} else {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n == 0 {
			return 0, 0, bad("chat not found")
		}
		switch {
		case n > 0:
			pt, pid = mtproto.PEER_USER, n
		case n <= -1000000000000:
			return 0, 0, bad("chat not found")
		default:
			pt, pid = mtproto.PEER_CHAT, -n
		}
	}
	switch pt {
	case mtproto.PEER_USER:
		var x struct {
			Id int64 `db:"id"`
		}
		if pid == botId {
			return 0, 0, &bapiError{403, "Forbidden: bots can't send messages to bots"}
		}
		if err := s.db().QueryRowPartial(ctx, &x, "select id from messages where user_id = ? and peer_type = ? and (peer_id = ? or sender_user_id = ?) limit 1", botId, mtproto.PEER_USER, pid, pid); err != nil || x.Id == 0 {
			if forSend {
				return 0, 0, &bapiError{403, "Forbidden: bot can't initiate conversation with a user"}
			}
			return 0, 0, bad("chat not found")
		}
	case mtproto.PEER_CHAT:
		var x struct {
			Id int64 `db:"id"`
		}
		if err := s.db().QueryRowPartial(ctx, &x, "select id from chat_participants where chat_id = ? and user_id = ? and state = 0 limit 1", pid, botId); err != nil || x.Id == 0 {
			if forSend {
				return 0, 0, &bapiError{403, "Forbidden: bot is not a member of the group chat"}
			}
			return 0, 0, bad("chat not found")
		}
	default:
		return 0, 0, bad("chat not found")
	}
	return pt, pid, nil
}

func (s *Service) bapiChatMember(ctx context.Context, botId int64, q *bapiReq) (interface{}, *bapiError) {
	pt, pid, e := s.bapiResolveChat(ctx, botId, q.str("chat_id"), false)
	if e != nil {
		return nil, e
	}
	uid := q.int("user_id")
	status := "member"
	if pt == mtproto.PEER_CHAT {
		var p struct {
			Type int32 `db:"participant_type"`
		}
		if err := s.db().QueryRowPartial(ctx, &p, "select participant_type from chat_participants where chat_id = ? and user_id = ? and state = 0 limit 1", pid, uid); err != nil {
			status = "left"
		} else if p.Type == 2 {
			status = "creator"
		} else if p.Type == 1 {
			status = "administrator"
		}
	} else if uid != pid && uid != botId {
		return nil, bad("user not found")
	}
	return map[string]interface{}{"status": status, "user": s.bapiUser(ctx, uid)}, nil
}

// ---------------------------------------------------------------- keyboards

type bapiButton struct {
	Text         string  `json:"text"`
	CallbackData *string `json:"callback_data"`
	Url          string  `json:"url"`
	WebApp       *struct {
		Url string `json:"url"`
	} `json:"web_app"`
	LoginUrl *struct {
		Url string `json:"url"`
	} `json:"login_url"`
	CopyText *struct {
		Text string `json:"text"`
	} `json:"copy_text"`
	Style           string `json:"style"`
	Icon            string `json:"icon_custom_emoji_id"`
	RequestContact  bool   `json:"request_contact"`
	RequestLocation bool   `json:"request_location"`
}

type bapiMarkupIn struct {
	InlineKeyboard [][]bapiButton     `json:"inline_keyboard"`
	Keyboard       [][]json.RawMessage `json:"keyboard"`
	Resize         bool               `json:"resize_keyboard"`
	OneTime        bool               `json:"one_time_keyboard"`
	Persistent     bool               `json:"is_persistent"`
	Placeholder    string             `json:"input_field_placeholder"`
	Selective      bool               `json:"selective"`
	RemoveKeyboard bool               `json:"remove_keyboard"`
	ForceReply     bool               `json:"force_reply"`
}

func bapiStyle(st string) string {
	switch strings.ToLower(st) {
	case "primary", "blue":
		return "primary"
	case "success", "green":
		return "success"
	case "danger", "red", "destructive":
		return "danger"
	}
	return ""
}

func parseBapiMarkup(q *bapiReq) (*mtproto.ReplyMarkup, *bapiError) {
	if !q.has("reply_markup") || q.str("reply_markup") == "" {
		return nil, nil
	}
	var in bapiMarkupIn
	if err := q.obj("reply_markup", &in); err != nil {
		return nil, bad("can't parse reply keyboard markup JSON object")
	}
	switch {
	case in.InlineKeyboard != nil:
		rows := make([][]kbBtn, 0, len(in.InlineKeyboard))
		for _, r := range in.InlineKeyboard {
			row := []kbBtn{}
			for _, b := range r {
				if b.Text == "" {
					return nil, bad("can't parse inline keyboard button: Text must be non-empty")
				}
				k := kbBtn{Text: b.Text, Style: bapiStyle(b.Style)}
				k.Icon, _ = strconv.ParseInt(b.Icon, 10, 64)
				switch {
				case b.CallbackData != nil:
					if len(*b.CallbackData) == 0 || len(*b.CallbackData) > 64 {
						return nil, bad("BUTTON_DATA_INVALID")
					}
					k.Data = *b.CallbackData
				case b.Url != "":
					k.Url = b.Url
				case b.WebApp != nil && b.WebApp.Url != "":
					k.WebApp = b.WebApp.Url
				case b.LoginUrl != nil && b.LoginUrl.Url != "":
					k.Url = b.LoginUrl.Url
				case b.CopyText != nil:
					k.Copy = b.CopyText.Text
				default:
					return nil, bad("can't parse inline keyboard button: InlineKeyboardButton must have exactly one of the optional fields")
				}
				row = append(row, k)
			}
			rows = append(rows, row)
		}
		return inlineMarkup(rows), nil
	case in.Keyboard != nil:
		rows := []*mtproto.KeyboardButtonRow{}
		for _, r := range in.Keyboard {
			btns := []*mtproto.KeyboardButton{}
			for _, raw := range r {
				var b bapiButton
				var t string
				if json.Unmarshal(raw, &t) == nil {
					b.Text = t
				} else if json.Unmarshal(raw, &b) != nil {
					return nil, bad("can't parse keyboard button")
				}
				if b.Text == "" {
					return nil, bad("keyboard button text must be non-empty")
				}
				k := &mtproto.KeyboardButton{Text: b.Text}
				icon, _ := strconv.ParseInt(b.Icon, 10, 64)
				k.Style = kbStyle(kbBtn{Style: bapiStyle(b.Style), Icon: icon})
				// current layers: keyboardButton flags style text type:ButtonType
				switch {
				case b.RequestContact:
					k.Type = mtproto.MakeTLButtonTypeRequestPhone(&mtproto.ButtonType{}).To_ButtonType()
				case b.RequestLocation:
					k.Type = mtproto.MakeTLButtonTypeRequestGeoLocation(&mtproto.ButtonType{}).To_ButtonType()
				case b.WebApp != nil && b.WebApp.Url != "":
					k.Url = b.WebApp.Url
					k.Type = mtproto.MakeTLButtonTypeSimpleWebView(&mtproto.ButtonType{Url: b.WebApp.Url}).To_ButtonType()
				default:
					k.Type = mtproto.MakeTLButtonTypeDefault(&mtproto.ButtonType{}).To_ButtonType()
				}
				btns = append(btns, mtproto.MakeTLKeyboardButton(k).To_KeyboardButton())
			}
			rows = append(rows, mtproto.MakeTLKeyboardButtonRow(&mtproto.KeyboardButtonRow{Buttons: btns}).To_KeyboardButtonRow())
		}
		rm := &mtproto.ReplyMarkup{Resize: in.Resize, SingleUse: in.OneTime, Persistent: in.Persistent, Selective: in.Selective, Rows_VECTORKEYBOARDBUTTONROW: rows}
		if in.Placeholder != "" {
			rm.Placeholder = wrapperspb.String(in.Placeholder)
		}
		return mtproto.MakeTLReplyKeyboardMarkup(rm).To_ReplyMarkup(), nil
	case in.RemoveKeyboard:
		return mtproto.MakeTLReplyKeyboardHide(&mtproto.ReplyMarkup{Selective: in.Selective}).To_ReplyMarkup(), nil
	case in.ForceReply:
		rm := &mtproto.ReplyMarkup{Selective: in.Selective}
		if in.Placeholder != "" {
			rm.Placeholder = wrapperspb.String(in.Placeholder)
		}
		return mtproto.MakeTLReplyKeyboardForceReply(rm).To_ReplyMarkup(), nil
	}
	return nil, nil
}

// ---------------------------------------------------------------- sending

func peerOf(pt int32, pid int64) *mtproto.Peer {
	if pt == mtproto.PEER_CHAT {
		return mtproto.MakeTLPeerChat(&mtproto.Peer{ChatId: pid}).To_Peer()
	}
	return mtproto.MakeTLPeerUser(&mtproto.Peer{UserId: pid}).To_Peer()
}

func bapiReplyTo(q *bapiReq) int32 {
	if q.has("reply_parameters") {
		var rp struct {
			MessageId int32 `json:"message_id"`
		}
		if q.obj("reply_parameters", &rp) == nil && rp.MessageId > 0 {
			return rp.MessageId
		}
	}
	return int32(q.int("reply_to_message_id"))
}

// bapiSendRaw - sends m from the bot and returns the bot's copy as a Bot API Message
func (s *Service) bapiSendRaw(ctx context.Context, botId int64, pt int32, pid int64, m *mtproto.Message, q *bapiReq) (interface{}, *bapiError) {
	if rid := bapiReplyTo(q); rid > 0 {
		if r := s.bapiRowByBox(ctx, botId, rid); r != nil && r.PeerType == pt && r.PeerId == pid {
			m.ReplyTo = mtproto.MakeTLMessageReplyHeader(&mtproto.MessageReplyHeader{
				ReplyToMsgId_FLAGINT32: wrapperspb.Int32(rid), ReplyToMsgId_INT32: rid, ReplyToMsgId: rid,
			}).To_MessageReplyHeader()
		} else {
			var rp struct {
				Allow bool `json:"allow_sending_without_reply"`
			}
			_ = q.obj("reply_parameters", &rp)
			if !rp.Allow && !q.bool("allow_sending_without_reply") {
				return nil, bad("message to be replied not found")
			}
		}
	}
	if m.Entities == nil {
		m.Entities = []*mtproto.MessageEntity{}
	}
	m.Out = true
	m.Date = int32(time.Now().Unix())
	m.FromId = mtproto.MakePeerUser(botId)
	m.PeerId = peerOf(pt, pid)
	m.Silent = q.bool("disable_notification")
	m.Noforwards = q.bool("protect_content")
	noPreview := q.bool("disable_web_page_preview")
	if q.has("link_preview_options") {
		var lp struct {
			Disabled bool `json:"is_disabled"`
		}
		if q.obj("link_preview_options", &lp) == nil {
			noPreview = lp.Disabled
		}
	}
	rnd := randomAccessHash()
	msg := mtproto.MakeTLMessage(m).To_Message()
	if _, err := s.svcCtx.Dao.MsgClient.MsgSendMessageV2(ctx, &msgpb.TLMsgSendMessageV2{
		UserId: botId, AuthKeyId: 0, PeerType: pt, PeerId: pid,
		Message: []*msgpb.OutboxMessage{msgpb.MakeTLOutboxMessage(&msgpb.OutboxMessage{NoWebpage: noPreview, RandomId: rnd, Message: msg}).To_OutboxMessage()},
	}); err != nil {
		logx.Errorf("bot api %d: send: %v", botId, err)
		return nil, bad("%v", err)
	}
	for i := 0; i < 30; i++ {
		var rows []*bapiRow
		_ = s.db().QueryRowsPartial(ctx, &rows, "select "+bapiRowCols+" from messages where user_id = ? and random_id = ? limit 1", botId, rnd)
		if len(rows) > 0 {
			sm := &mtproto.Message{}
			_ = json.Unmarshal([]byte(rows[0].Data), sm)
			return s.bapiMessage(ctx, botId, rows[0], sm, 0), nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return nil, &bapiError{500, "Internal Server Error: message sent, but not found"}
}

func (s *Service) bapiSendMessage(ctx context.Context, botId int64, q *bapiReq) (interface{}, *bapiError) {
	pt, pid, e := s.bapiResolveChat(ctx, botId, q.str("chat_id"), true)
	if e != nil {
		return nil, e
	}
	text, ents, err := formatBapiText(q.str("text"), q.str("parse_mode"), q.p["entities"])
	if err != nil {
		return nil, &bapiError{400, err.Error()}
	}
	if strings.TrimSpace(text) == "" {
		return nil, bad("message text is empty")
	}
	if len([]rune(text)) > 4096 {
		return nil, bad("message is too long")
	}
	markup, e := parseBapiMarkup(q)
	if e != nil {
		return nil, e
	}
	return s.bapiSendRaw(ctx, botId, pt, pid, &mtproto.Message{Message: text, Entities: ents, ReplyMarkup: markup}, q)
}

func (s *Service) bapiSendContact(ctx context.Context, botId int64, q *bapiReq) (interface{}, *bapiError) {
	pt, pid, e := s.bapiResolveChat(ctx, botId, q.str("chat_id"), true)
	if e != nil {
		return nil, e
	}
	markup, e := parseBapiMarkup(q)
	if e != nil {
		return nil, e
	}
	md := mtproto.MakeTLMessageMediaContact(&mtproto.MessageMedia{PhoneNumber: q.str("phone_number"), FirstName: q.str("first_name"), LastName: q.str("last_name"), Vcard: q.str("vcard")}).To_MessageMedia()
	return s.bapiSendRaw(ctx, botId, pt, pid, &mtproto.Message{Media: md, ReplyMarkup: markup}, q)
}

func (s *Service) bapiSendLocation(ctx context.Context, botId int64, q *bapiReq) (interface{}, *bapiError) {
	pt, pid, e := s.bapiResolveChat(ctx, botId, q.str("chat_id"), true)
	if e != nil {
		return nil, e
	}
	lat, _ := strconv.ParseFloat(q.str("latitude"), 64)
	lon, _ := strconv.ParseFloat(q.str("longitude"), 64)
	markup, e := parseBapiMarkup(q)
	if e != nil {
		return nil, e
	}
	geo := mtproto.MakeTLGeoPoint(&mtproto.GeoPoint{Lat: lat, Long: lon, AccessHash: rand.Int63()}).To_GeoPoint()
	md := mtproto.MakeTLMessageMediaGeo(&mtproto.MessageMedia{Geo: geo}).To_MessageMedia()
	return s.bapiSendRaw(ctx, botId, pt, pid, &mtproto.Message{Media: md, ReplyMarkup: markup}, q)
}

// bapiCopy - copyMessage / forwardMessage of a message the bot can see
func (s *Service) bapiCopy(ctx context.Context, botId int64, q *bapiReq, forward bool) (interface{}, *bapiError) {
	pt, pid, e := s.bapiResolveChat(ctx, botId, q.str("chat_id"), true)
	if e != nil {
		return nil, e
	}
	fpt, fpid, e := s.bapiResolveChat(ctx, botId, q.str("from_chat_id"), false)
	if e != nil {
		return nil, e
	}
	r := s.bapiRowByBox(ctx, botId, int32(q.int("message_id")))
	if r == nil || r.PeerType != fpt || r.PeerId != fpid {
		return nil, bad("message to copy not found")
	}
	src := &mtproto.Message{}
	_ = json.Unmarshal([]byte(r.Data), src)
	if src.GetPredicateName() == mtproto.Predicate_messageService {
		return nil, bad("message can't be copied")
	}
	m := &mtproto.Message{Message: src.GetMessage(), Entities: src.GetEntities(), Media: src.GetMedia()}
	if forward {
		origin := r.Sender
		if src.GetFwdFrom() != nil {
			m.FwdFrom = src.GetFwdFrom()
		} else {
			m.FwdFrom = mtproto.MakeTLMessageFwdHeader(&mtproto.MessageFwdHeader{FromId: mtproto.MakePeerUser(origin), Date: src.GetDate()}).To_MessageFwdHeader()
		}
	} else {
		if q.has("caption") {
			text, ents, err := formatBapiText(q.str("caption"), q.str("parse_mode"), q.p["caption_entities"])
			if err != nil {
				return nil, &bapiError{400, err.Error()}
			}
			m.Message, m.Entities = text, ents
		}
		markup, e := parseBapiMarkup(q)
		if e != nil {
			return nil, e
		}
		m.ReplyMarkup = markup
	}
	res, e := s.bapiSendRaw(ctx, botId, pt, pid, m, q)
	if e != nil || forward {
		return res, e
	}
	if mm, ok := res.(map[string]interface{}); ok {
		return map[string]interface{}{"message_id": mm["message_id"]}, nil
	}
	return res, nil
}

// ---------------------------------------------------------------- editing / deleting

func (s *Service) bapiEditText(ctx context.Context, botId int64, q *bapiReq, what string) (interface{}, *bapiError) {
	if q.has("inline_message_id") {
		return nil, bad("inline messages are not supported")
	}
	pt, pid, e := s.bapiResolveChat(ctx, botId, q.str("chat_id"), false)
	if e != nil {
		return nil, e
	}
	r := s.bapiRowByBox(ctx, botId, int32(q.int("message_id")))
	if r == nil || r.PeerType != pt || r.PeerId != pid {
		return nil, bad("message to edit not found")
	}
	if r.Sender != botId {
		return nil, bad("message can't be edited")
	}
	m := &mtproto.Message{}
	if err := json.Unmarshal([]byte(r.Data), m); err != nil {
		return nil, bad("message can't be edited")
	}
	switch what {
	case "text", "caption":
		key, entKey := "text", "entities"
		if what == "caption" {
			key, entKey = "caption", "caption_entities"
		}
		text, ents, err := formatBapiText(q.str(key), q.str("parse_mode"), q.p[entKey])
		if err != nil {
			return nil, &bapiError{400, err.Error()}
		}
		if what == "text" && strings.TrimSpace(text) == "" {
			return nil, bad("message text is empty")
		}
		if text == m.GetMessage() && !q.has("reply_markup") && len(ents) == len(m.GetEntities()) {
			return nil, bad("message is not modified: specified new message content and reply markup are exactly the same as a current content and reply markup of the message")
		}
		m.Message, m.Entities = text, ents
	}
	if what == "markup" || q.has("reply_markup") {
		markup, e := parseBapiMarkup(q)
		if e != nil {
			return nil, e
		}
		m.ReplyMarkup = markup
	}
	if m.Entities == nil {
		m.Entities = []*mtproto.MessageEntity{}
	}
	m.EditDate = wrapperspb.Int32(int32(time.Now().Unix()))
	m.EditHide = true
	newMsg := mtproto.MakeTLMessage(m).To_Message()
	dst := mtproto.MakeTLMessageBox(&mtproto.MessageBox{
		UserId: botId, MessageId: r.Box, SenderUserId: botId, PeerType: r.PeerType, PeerId: r.PeerId,
		RandomId: r.RandomId, DialogId1: r.Dialog1, DialogId2: r.Dialog2, DialogMessageId: r.DialogMsg, Message: newMsg,
	}).To_MessageBox()
	if _, err := s.svcCtx.Dao.MsgClient.MsgEditMessageV2(ctx, &msgpb.TLMsgEditMessageV2{
		UserId: botId, AuthKeyId: 0, PeerType: r.PeerType, PeerId: r.PeerId, EditType: msgpb.EditTypeNormal,
		NewMessage: msgpb.MakeTLOutboxMessage(&msgpb.OutboxMessage{NoWebpage: true, Message: newMsg}).To_OutboxMessage(),
		DstMessage: dst,
	}); err != nil {
		return nil, bad("%v", err)
	}
	if nr := s.bapiRowByBox(ctx, botId, r.Box); nr != nil {
		nm := &mtproto.Message{}
		_ = json.Unmarshal([]byte(nr.Data), nm)
		return s.bapiMessage(ctx, botId, nr, nm, 0), nil
	}
	return true, nil
}

func (s *Service) bapiDelete(ctx context.Context, botId int64, q *bapiReq, ids []int32) (interface{}, *bapiError) {
	pt, pid, e := s.bapiResolveChat(ctx, botId, q.str("chat_id"), false)
	if e != nil {
		return nil, e
	}
	ok := []int32{}
	for _, id := range ids {
		if r := s.bapiRowByBox(ctx, botId, id); r != nil && r.PeerType == pt && r.PeerId == pid {
			ok = append(ok, id)
		}
	}
	if len(ok) == 0 {
		return nil, bad("message to delete not found")
	}
	if _, err := s.svcCtx.Dao.MsgClient.MsgDeleteMessages(ctx, &msgpb.TLMsgDeleteMessages{UserId: botId, AuthKeyId: 0, PeerType: mtproto.PEER_EMPTY, PeerId: 0, Revoke: true, Id: ok}); err != nil {
		return nil, bad("message can't be deleted")
	}
	return true, nil
}

// ---------------------------------------------------------------- commands, menu button

func (s *Service) bapiSetCommands(ctx context.Context, botId int64, q *bapiReq) (interface{}, *bapiError) {
	var cmds []struct {
		Command     string `json:"command"`
		Description string `json:"description"`
	}
	if err := q.obj("commands", &cmds); err != nil {
		return nil, bad("can't parse commands JSON object")
	}
	if len(cmds) > 100 {
		return nil, bad("too many commands")
	}
	for _, c := range cmds {
		c.Command = strings.TrimPrefix(c.Command, "/")
		if c.Command == "" || len(c.Command) > 32 || strings.ToLower(c.Command) != c.Command || strings.Trim(c.Command, "abcdefghijklmnopqrstuvwxyz0123456789_") != "" {
			return nil, bad("BOT_COMMAND_INVALID")
		}
		if c.Description == "" || len([]rune(c.Description)) > 256 {
			return nil, bad("BOT_COMMAND_DESCRIPTION_INVALID")
		}
	}
	_, _ = s.db().Exec(ctx, "delete from bot_commands where bot_id = ?", botId)
	for _, c := range cmds {
		_, _ = s.db().Exec(ctx, "insert into bot_commands(bot_id, command, description) values (?, ?, ?)", botId, strings.TrimPrefix(c.Command, "/"), c.Description)
	}
	s.bumpBotInfo(ctx, botId)
	return true, nil
}

func (s *Service) bapiGetCommands(ctx context.Context, botId int64) interface{} {
	var cmds []struct {
		Command     string `db:"command" json:"command"`
		Description string `db:"description" json:"description"`
	}
	_ = s.db().QueryRowsPartial(ctx, &cmds, "select command, description from bot_commands where bot_id = ? order by id", botId)
	if cmds == nil {
		return []interface{}{}
	}
	return cmds
}

func (s *Service) bapiSetMenuButton(ctx context.Context, botId int64, q *bapiReq) (interface{}, *bapiError) {
	if q.has("chat_id") {
		return true, nil // per-chat buttons are not supported: the default one is used everywhere
	}
	var mb struct {
		Type   string `json:"type"`
		Text   string `json:"text"`
		WebApp struct {
			Url string `json:"url"`
		} `json:"web_app"`
	}
	if q.has("menu_button") {
		if err := q.obj("menu_button", &mb); err != nil {
			return nil, bad("can't parse menu button")
		}
	}
	if mb.Type == "web_app" {
		if !strings.HasPrefix(mb.WebApp.Url, "https://") || mb.Text == "" {
			return nil, bad("BUTTON_URL_INVALID")
		}
		_, _ = s.db().Exec(ctx, "replace into archer_bot_menu(bot_id, text, url) values (?, ?, ?)", botId, mb.Text, mb.WebApp.Url)
	} else {
		_, _ = s.db().Exec(ctx, "delete from archer_bot_menu where bot_id = ?", botId)
	}
	s.bumpBotInfo(ctx, botId)
	return true, nil
}

// ---------------------------------------------------------------- media: send, upload, download

const photosBucket = "photos"

var bapiFetchClient = bapiHTTPClient(60 * time.Second)

// bapiInputFile - the media parameter: a file_id, an HTTP URL or an upload (multipart, or attach://<name>)
func (s *Service) bapiInputFile(ctx context.Context, q *bapiReq, field string) (fileId string, up *bapiUpload, e *bapiError) {
	if f, ok := q.files[field]; ok {
		return "", &f, nil
	}
	v := strings.TrimSpace(q.str(field))
	if v == "" {
		return "", nil, bad("there is no %s in the request", field)
	}
	if strings.HasPrefix(v, "attach://") {
		if f, ok := q.files[strings.TrimPrefix(v, "attach://")]; ok {
			return "", &f, nil
		}
		return "", nil, bad("file not found in the request")
	}
	if strings.HasPrefix(v, "http://") || strings.HasPrefix(v, "https://") {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, v, nil)
		if err != nil {
			return "", nil, bad("wrong HTTP URL specified")
		}
		resp, err := bapiFetchClient.Do(req)
		if err != nil {
			return "", nil, bad("failed to get HTTP URL content")
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return "", nil, bad("failed to get HTTP URL content")
		}
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 20<<20+1))
		if len(data) > 20<<20 {
			return "", nil, bad("file is too big")
		}
		name := path.Base(req.URL.Path)
		if name == "/" || name == "." {
			name = "file"
		}
		return "", &bapiUpload{name: name, data: data}, nil
	}
	return v, nil, nil
}

func (s *Service) bapiSendMedia(ctx context.Context, botId int64, q *bapiReq, kind string) (interface{}, *bapiError) {
	pt, pid, e := s.bapiResolveChat(ctx, botId, q.str("chat_id"), true)
	if e != nil {
		return nil, e
	}
	fid, up, e := s.bapiInputFile(ctx, q, kind)
	if e != nil {
		return nil, e
	}
	var media *mtproto.MessageMedia
	if up != nil {
		if len(up.data) == 0 {
			return nil, bad("file must be non-empty")
		}
		if kind == "photo" {
			p, err := s.uploadBapiPhoto(ctx, up.data)
			if err != nil {
				return nil, bad("IMAGE_PROCESS_FAILED")
			}
			media = mtproto.MakeTLMessageMediaPhoto(&mtproto.MessageMedia{Photo_FLAGPHOTO: p}).To_MessageMedia()
		} else {
			d, err := s.uploadBapiDoc(ctx, up, kind, q)
			if err != nil {
				return nil, bad("failed to upload the file")
			}
			media = mtproto.MakeTLMessageMediaDocument(&mtproto.MessageMedia{Document: d}).To_MessageMedia()
		}
	} else {
		p, d, _, e := s.loadMedia(ctx, fid)
		if e != nil {
			return nil, e
		}
		if p != nil {
			media = mtproto.MakeTLMessageMediaPhoto(&mtproto.MessageMedia{Photo_FLAGPHOTO: p}).To_MessageMedia()
		} else {
			media = mtproto.MakeTLMessageMediaDocument(&mtproto.MessageMedia{Document: d}).To_MessageMedia()
		}
	}
	text, ents, err := formatBapiText(q.str("caption"), q.str("parse_mode"), q.p["caption_entities"])
	if err != nil {
		return nil, &bapiError{400, err.Error()}
	}
	if kind == "sticker" || kind == "video_note" {
		text, ents = "", nil
	}
	if len([]rune(text)) > 1024 {
		return nil, bad("message caption is too long")
	}
	if q.bool("has_spoiler") {
		media.Spoiler = true
	}
	markup, e := parseBapiMarkup(q)
	if e != nil {
		return nil, e
	}
	return s.bapiSendRaw(ctx, botId, pt, pid, &mtproto.Message{Message: text, Entities: ents, Media: media, ReplyMarkup: markup}, q)
}

func (s *Service) uploadBapiPhoto(ctx context.Context, data []byte) (*mtproto.Photo, error) {
	if s.gc == nil || s.gc.minio == nil {
		return nil, fmt.Errorf("no storage")
	}
	img, err := imaging.Decode(bytes.NewReader(data), imaging.AutoOrientation(true))
	if err != nil {
		return nil, err
	}
	id := docIdFor(fmt.Sprintf("bapi-photo:%d:%d", time.Now().UnixNano(), rand.Int63()))
	sizes := []*mtproto.PhotoSize{}
	bw, bh := img.Bounds().Dx(), img.Bounds().Dy()
	for _, sz := range []struct {
		t string
		n int
	}{{"s", 100}, {"m", 320}, {"x", 800}, {"y", 1280}, {"w", 2560}} {
		dst := img
		if bw > sz.n || bh > sz.n {
			if bw >= bh {
				dst = imaging.Resize(img, sz.n, 0, imaging.Lanczos)
			} else {
				dst = imaging.Resize(img, 0, sz.n, imaging.Lanczos)
			}
		}
		var buf bytes.Buffer
		if err = imaging.Encode(&buf, dst, imaging.JPEG, imaging.JPEGQuality(87)); err != nil {
			return nil, err
		}
		if _, err = s.gc.minio.PutObject(ctx, photosBucket, fmt.Sprintf("%s/%d.dat", sz.t, id), bytes.NewReader(buf.Bytes()), int64(buf.Len()),
			minio.PutObjectOptions{ContentType: "image/jpeg"}); err != nil {
			return nil, err
		}
		sizes = append(sizes, mtproto.MakeTLPhotoSize(&mtproto.PhotoSize{Type: sz.t, W: int32(dst.Bounds().Dx()), H: int32(dst.Bounds().Dy()), Size2: int32(buf.Len())}).To_PhotoSize())
		if bw <= sz.n && bh <= sz.n {
			break
		}
	}
	p := mtproto.MakeTLPhoto(&mtproto.Photo{
		Id: id, AccessHash: int64(mtproto.CRC32_storage_fileJpeg)<<32 | int64(rand.Uint32()), FileReference: []byte{},
		Date: int32(time.Now().Unix()), Sizes: sizes, DcId: 1,
	}).To_Photo()
	s.rememberMedia(ctx, "p", id, p)
	return p, nil
}

func (s *Service) uploadBapiDoc(ctx context.Context, up *bapiUpload, kind string, q *bapiReq) (*mtproto.Document, error) {
	if s.gc == nil || s.gc.minio == nil {
		return nil, fmt.Errorf("no storage")
	}
	name := up.name
	if name == "" || name == "blob" {
		name = kind
	}
	mt := mime.TypeByExtension(strings.ToLower(path.Ext(name)))
	if mt == "" {
		mt = http.DetectContentType(up.data)
	}
	if i := strings.IndexByte(mt, ';'); i > 0 {
		mt = mt[:i]
	}
	lname := strings.ToLower(name)
	attrs := []*mtproto.DocumentAttribute{}
	w, h, dur := int32(q.int("width")), int32(q.int("height")), q.int("duration")
	switch kind {
	case "sticker":
		switch {
		case strings.HasSuffix(lname, ".tgs"):
			mt = "application/x-tgsticker"
		case strings.HasSuffix(lname, ".webm"):
			mt = "video/webm"
		default:
			mt = "image/webp"
		}
		attrs = append(attrs,
			mtproto.MakeTLDocumentAttributeSticker(&mtproto.DocumentAttribute{Alt: q.str("emoji"), Stickerset: mtproto.MakeTLInputStickerSetEmpty(nil).To_InputStickerSet()}).To_DocumentAttribute(),
			mtproto.MakeTLDocumentAttributeImageSize(&mtproto.DocumentAttribute{W: 512, H: 512}).To_DocumentAttribute())
		if mt == "video/webm" {
			attrs = append(attrs, mtproto.MakeTLDocumentAttributeVideo(&mtproto.DocumentAttribute{W: 512, H: 512}).To_DocumentAttribute())
		}
	case "video", "animation", "video_note":
		if w == 0 || h == 0 {
			w, h = 640, 360
		}
		if kind == "video_note" {
			l := int32(q.int("length"))
			if l == 0 {
				l = 384
			}
			w, h = l, l
			mt = "video/mp4"
		}
		va := &mtproto.DocumentAttribute{W: w, H: h, Duration: float64(dur), Duration_FLOAT64: float64(dur), Duration_INT32: int32(dur), SupportsStreaming: true, RoundMessage: kind == "video_note"}
		attrs = append(attrs, mtproto.MakeTLDocumentAttributeVideo(va).To_DocumentAttribute())
		if kind == "animation" {
			attrs = append(attrs, mtproto.MakeTLDocumentAttributeAnimated(&mtproto.DocumentAttribute{}).To_DocumentAttribute())
		}
	case "audio", "voice":
		aa := &mtproto.DocumentAttribute{Voice: kind == "voice", Duration_INT32: int32(dur), Duration: float64(dur)}
		if t := q.str("title"); t != "" {
			aa.Title = wrapperspb.String(t)
		}
		if p := q.str("performer"); p != "" {
			aa.Performer = wrapperspb.String(p)
		}
		if kind == "voice" {
			mt = "audio/ogg"
		}
		attrs = append(attrs, mtproto.MakeTLDocumentAttributeAudio(aa).To_DocumentAttribute())
	}
	if kind != "sticker" && kind != "voice" && kind != "video_note" {
		attrs = append(attrs, mtproto.MakeTLDocumentAttributeFilename(&mtproto.DocumentAttribute{FileName: name}).To_DocumentAttribute())
	}
	id := docIdFor(fmt.Sprintf("bapi-doc:%d:%d", time.Now().UnixNano(), rand.Int63()))
	if _, err := s.gc.minio.PutObject(ctx, s.gc.bucket, fmt.Sprintf("%d.dat", id), bytes.NewReader(up.data), int64(len(up.data)),
		minio.PutObjectOptions{ContentType: mt}); err != nil {
		return nil, err
	}
	n := int64(len(up.data))
	d := mtproto.MakeTLDocument(&mtproto.Document{
		Id: id, AccessHash: int64(storageUnknown)<<32 | int64(id&0x7fffffff), FileReference: []byte{}, Date: int32(time.Now().Unix()),
		MimeType: mt, Size2: n, Size2_INT32: int32(n), Size2_INT64: n, DcId: 1, Attributes: attrs,
	}).To_Document()
	s.rememberMedia(ctx, "d", id, d)
	return d, nil
}

// getFile: file_path = <photos|documents>/<file_id>; download at /file/bot<token>/<file_path>
func (s *Service) bapiGetFile(ctx context.Context, fid string) (interface{}, *bapiError) {
	p, d, size, e := s.loadMedia(ctx, fid)
	if e != nil {
		return nil, e
	}
	out := map[string]interface{}{"file_id": fid}
	if p != nil {
		for _, sz := range p.GetSizes() {
			if sz.GetType() == size {
				out["file_size"] = sz.GetSize2()
			}
		}
		out["file_unique_id"] = uniqueFileId("p", p.GetId(), size)
		out["file_path"] = "photos/" + fid + ".jpg"
		return out, nil
	}
	ext := ""
	if exts, _ := mime.ExtensionsByType(d.GetMimeType()); len(exts) > 0 {
		ext = exts[0]
	}
	switch d.GetMimeType() {
	case "application/x-tgsticker":
		ext = ".tgs"
	case "image/webp":
		ext = ".webp"
	}
	out["file_unique_id"] = uniqueFileId("d", d.GetId(), "")
	out["file_size"] = docSize(d)
	out["file_path"] = "documents/" + fid + ext
	return out, nil
}

func (s *Service) bapiFileDownload(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/file/bot")
	slash := strings.IndexByte(rest, '/')
	if slash < 0 {
		http.NotFound(w, r)
		return
	}
	if _, ok := s.bapiAuth(r.Context(), rest[:slash]); !ok {
		bapiWrite(w, nil, &bapiError{401, "Unauthorized"})
		return
	}
	fp := rest[slash+1:]
	fid := path.Base(fp)
	if i := strings.LastIndexByte(fid, '.'); i > 0 && strings.Count(fid, ".") > 1 {
		fid = fid[:i] // strip the extension (the file_id itself has one dot)
	}
	kind, id, size, ok := parseFileId(fid)
	if !ok || s.gc == nil || s.gc.minio == nil {
		http.NotFound(w, r)
		return
	}
	bucket, key := s.gc.bucket, fmt.Sprintf("%d.dat", id)
	if kind == "p" {
		bucket, key = photosBucket, fmt.Sprintf("%s/%d.dat", size, id)
	}
	obj, err := s.gc.minio.GetObject(r.Context(), bucket, key, minio.GetObjectOptions{})
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer obj.Close()
	st, err := obj.Stat()
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(st.Size, 10))
	_, _ = io.Copy(w, obj)
}

var _ image.Image // image decoders registered above (gif, png; jpeg via imaging)
