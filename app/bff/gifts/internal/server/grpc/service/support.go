package service

// ArcherGram "Volunteer Support" (Settings -> Ask a Question, like Telegram):
//  - help.getSupport returns the support account (a regular account with the `support` flag: "support" under the name);
//  - questions written to it are relayed to the owner accounts as messages from Volunteer Support;
//  - an owner answers by replying to such a question in the Volunteer Support chat - the answer goes to the user.

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/teamgram-server/app/bff/configuration/apphook"
	msgpb "github.com/teamgram/teamgram-server/app/messenger/msg/msg/msg"
	userpb "github.com/teamgram/teamgram-server/app/service/biz/user/user"
	"github.com/zeromicro/go-zero/core/logx"
)

const (
	supportPhone = "support:volunteer" // users.phone is unique; not a number anybody can log in with
	supportName  = "Volunteer Support"
)

var reSupportAsker = regexp.MustCompile(`\(ID (\d+)\)`)

type supportDesk struct {
	s      *Service
	id     int64
	lastId int64
}

func (s *Service) startSupport() {
	d := &supportDesk{s: s}
	apphook.GetSupport = func(ctx context.Context, userId int64) (*mtproto.Help_Support, error) {
		if d.id == 0 && !d.ensure(ctx) {
			return nil, mtproto.ErrInternalServerError
		}
		u, err := s.svcCtx.Dao.UserClient.UserGetImmutableUser(ctx, &userpb.TLUserGetImmutableUser{Id: d.id})
		if err != nil {
			return nil, err
		}
		return mtproto.MakeTLHelpSupport(&mtproto.Help_Support{
			PhoneNumber: "",
			User:        u.ToUser(userId),
		}).To_Help_Support(), nil
	}
	go d.loop()
}

func (d *supportDesk) ensure(ctx context.Context) bool {
	var u struct {
		Id int64 `db:"id"`
	}
	if err := d.s.db().QueryRowPartial(ctx, &u, "select id from users where phone = ? and id <> 777000 and deleted = 0 limit 1", supportPhone); err == nil && u.Id != 0 {
		d.id = u.Id
		return true
	}
	created, err := d.s.svcCtx.Dao.UserClient.UserCreateNewUser(ctx, &userpb.TLUserCreateNewUser{
		SecretKeyId: 0, Phone: supportPhone, CountryCode: "", FirstName: supportName, LastName: "",
	})
	if err != nil || created == nil {
		logx.Errorf("support: create: %v", err)
		return false
	}
	d.id = created.Id()
	_, _ = d.s.db().Exec(ctx, "update users set support = 1, about = ? where id = ?",
		"Волонтёры поддержки ArcherGram. Задайте вопрос — вам ответят здесь.", d.id)
	d.s.flushUser(ctx, d.id)
	logx.Infof("support: created %s (%d)", supportName, d.id)
	return true
}

func (d *supportDesk) loop() {
	time.Sleep(20 * time.Second)
	ctx := context.Background()
	for !d.ensure(ctx) {
		time.Sleep(time.Minute)
	}
	// keep the support flag and the name (the account is created through the regular user path)
	_, _ = d.s.db().Exec(ctx, "update users set support = 1 where id = ? and id <> 777000", d.id)
	d.s.flushUser(ctx, d.id)
	d.lastId = d.s.botCursor(ctx, d.id)
	for {
		var rows []struct {
			Id     int64  `db:"id"`
			Sender int64  `db:"sender_user_id"`
			Text   string `db:"message"`
			Data   string `db:"message_data"`
		}
		_ = d.s.db().QueryRowsPartial(ctx, &rows, "select id, sender_user_id, message, message_data from messages where user_id = ? and id > ? and sender_user_id <> ? and peer_type = ? order by id limit 50",
			d.id, d.lastId, d.id, mtproto.PEER_USER)
		for _, m := range rows {
			d.lastId = m.Id
			func() {
				defer func() {
					if r := recover(); r != nil {
						logx.Errorf("support: %v", r)
					}
				}()
				d.handle(ctx, m.Sender, strings.TrimSpace(m.Text), m.Data)
			}()
		}
		if len(rows) > 0 {
			d.s.saveBotCursor(ctx, d.id, d.lastId)
		}
		time.Sleep(time.Second)
	}
}

func (d *supportDesk) owners(ctx context.Context) []int64 {
	var rows []struct {
		Id int64 `db:"id"`
	}
	_ = d.s.db().QueryRowsPartial(ctx, &rows, ownerSQL)
	ids := make([]int64, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.Id)
	}
	return ids
}

func (d *supportDesk) send(ctx context.Context, to int64, text string) {
	msg := mtproto.MakeTLMessage(&mtproto.Message{
		Out: true, Date: int32(time.Now().Unix()), FromId: mtproto.MakePeerUser(d.id),
		PeerId: mtproto.MakeTLPeerUser(&mtproto.Peer{UserId: to}).To_Peer(), Message: text, Entities: []*mtproto.MessageEntity{},
	}).To_Message()
	if _, err := d.s.svcCtx.Dao.MsgClient.MsgPushUserMessage(ctx, &msgpb.TLMsgPushUserMessage{
		UserId: d.id, AuthKeyId: 0, PeerType: mtproto.PEER_USER, PeerId: to, PushType: 1,
		Message: msgpb.MakeTLOutboxMessage(&msgpb.OutboxMessage{RandomId: randomAccessHash(), Message: msg}).To_OutboxMessage(),
	}); err != nil {
		logx.Errorf("support: send to %d: %v", to, err)
	}
}

func (d *supportDesk) handle(ctx context.Context, sender int64, text, data string) {
	owners := d.owners(ctx)
	isOwner := false
	for _, o := range owners {
		if o == sender {
			isOwner = true
		}
	}
	if text == "" {
		text = "[вложение — откройте чат с пользователем, чтобы посмотреть]"
	}
	if isOwner {
		// an answer: a reply to a relayed question
		replyTo := replyToMsgId(data)
		if replyTo == 0 {
			// a plain message goes to the user who asked last
			if last := d.lastAsker(ctx); last != 0 {
				d.send(ctx, last, text)
				return
			}
			d.send(ctx, sender, "Пока нет вопросов от пользователей: когда кто-то напишет, ваш ответ уйдёт ему.")
			return
		}
		var q struct {
			Text string `db:"message"`
		}
		_ = d.s.db().QueryRowPartial(ctx, &q, "select message from messages where user_id = ? and user_message_box_id = ? limit 1", sender, replyTo)
		m := reSupportAsker.FindStringSubmatch(q.Text)
		if m == nil {
			d.send(ctx, sender, "Не нашёл, кому отвечать: ответьте на сообщение «Вопрос от … (ID …)».")
			return
		}
		to, _ := strconv.ParseInt(m[1], 10, 64)
		d.send(ctx, to, text)
		d.setLastAsker(ctx, to)
		return
	}
	// a question from a user
	var u struct {
		Name string `db:"first_name"`
	}
	_ = d.s.db().QueryRowPartial(ctx, &u, "select first_name from users where id = ? limit 1", sender)
	d.setLastAsker(ctx, sender)
	for _, o := range owners {
		d.send(ctx, o, fmt.Sprintf("Вопрос от %s (ID %d):\n%s", u.Name, sender, text))
	}
}

// replyToMsgId - reply_to_msg_id from the stored message JSON
func replyToMsgId(data string) int32 {
	var m struct {
		ReplyTo *struct {
			ReplyToMsgId     int32 `json:"reply_to_msg_id"`
			ReplyToMsgIdFlag *struct {
				Value int32 `json:"value"`
			} `json:"reply_to_msg_id_FLAGINT32"`
		} `json:"reply_to"`
	}
	if json.Unmarshal([]byte(data), &m) != nil || m.ReplyTo == nil {
		return 0
	}
	if m.ReplyTo.ReplyToMsgIdFlag != nil && m.ReplyTo.ReplyToMsgIdFlag.Value != 0 {
		return m.ReplyTo.ReplyToMsgIdFlag.Value
	}
	return m.ReplyTo.ReplyToMsgId
}

// lastAsker / setLastAsker - the user the next plain answer of an admin goes to (archer_kv support_last)
func (d *supportDesk) lastAsker(ctx context.Context) int64 {
	var r struct {
		V string `db:"v"`
	}
	if err := d.s.db().QueryRowPartial(ctx, &r, "select v from archer_kv where k = 'support_last' limit 1"); err != nil {
		return 0
	}
	id, _ := strconv.ParseInt(strings.TrimSpace(r.V), 10, 64)
	return id
}

func (d *supportDesk) setLastAsker(ctx context.Context, id int64) {
	_, _ = d.s.db().Exec(ctx, "replace into archer_kv(k, v) values ('support_last', ?)", strconv.FormatInt(id, 10))
}
