package service

// @ArcherIDBot - shows IDs: your profile ID, the IDs of premium (custom) emoji in a message, the sticker ID,
// and the ID of the author of a forwarded message. A server-side bot like BotFather.

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/teamgram/proto/mtproto"
	"github.com/zeromicro/go-zero/core/logx"
)

const idBotUsername = "ArcherIDBot"

type idBot struct {
	s      *Service
	id     int64
	lastId int64
}

func (s *Service) startIDBot() {
	b := &idBot{s: s}
	go b.loop()
}

func (b *idBot) ensure(ctx context.Context) bool {
	var u struct {
		Id int64 `db:"peer_id"`
	}
	if err := b.s.db().QueryRowPartial(ctx, &u, "select peer_id from username where username = ? and deleted = 0 limit 1", idBotUsername); err == nil && u.Id != 0 {
		b.id = u.Id
		return true
	}
	id, _, err := b.s.createBotUser(ctx, 0, "ID Bot", idBotUsername,
		"Показываю ID: ваш ID профиля, ID премиум-эмодзи, стикеров и пользователей. Отправьте мне сообщение с премиум-эмодзи или перешлите сообщение.", true)
	if err != nil {
		logx.Errorf("idbot: create: %v", err)
		return false
	}
	_, _ = b.s.db().Exec(ctx, "update users set about = ? where id = ?", "ID профиля, премиум-эмодзи и стикеров. Отправьте сообщение.", id)
	b.id = id
	return true
}

func (b *idBot) loop() {
	time.Sleep(18 * time.Second)
	ctx := context.Background()
	for !b.ensure(ctx) {
		time.Sleep(time.Minute)
	}
	registerBotCallbacks(b.id, b.callback)
	b.lastId = b.s.botCursor(ctx, b.id)
	for {
		var rows []struct {
			Id     int64  `db:"id"`
			Sender int64  `db:"sender_user_id"`
			Data   string `db:"message_data"`
		}
		_ = b.s.db().QueryRowsPartial(ctx, &rows, "select id, sender_user_id, message_data from messages where user_id = ? and id > ? and sender_user_id <> ? and peer_type = ? order by id limit 50",
			b.id, b.lastId, b.id, mtproto.PEER_USER)
		for _, m := range rows {
			b.lastId = m.Id
			func() {
				defer func() {
					if r := recover(); r != nil {
						logx.Errorf("idbot: %v", r)
					}
				}()
				b.handle(ctx, m.Sender, m.Data)
			}()
		}
		if len(rows) > 0 {
			b.s.saveBotCursor(ctx, b.id, b.lastId)
		}
		time.Sleep(time.Second)
	}
}

func (b *idBot) menu(uid int64) [][]kbBtn {
	return [][]kbBtn{
		{kbBtn{Text: "Скопировать мой ID", Copy: strconv.FormatInt(uid, 10)}.with("primary", 0)},
		{cb("Как узнать ID эмодзи", "help").with("", iconStar), cb("Мой профиль", "me").with("success", iconBot)},
	}
}

func (b *idBot) handle(ctx context.Context, uid int64, data string) {
	m := &mtproto.Message{}
	_ = json.Unmarshal([]byte(data), m)
	text := strings.TrimSpace(m.GetMessage())
	if strings.HasPrefix(text, "/start") || strings.HasPrefix(text, "/help") {
		b.s.botSend(ctx, b.id, uid, fmt.Sprintf("Привет! Я показываю ID.\n\nВаш ID: %d\n\nОтправьте мне сообщение с премиум-эмодзи — пришлю ID каждого эмодзи. Перешлите сообщение — покажу ID автора. Отправьте стикер — покажу ID стикера.", uid), nil, inlineMarkup(b.menu(uid)))
		return
	}
	lines := []string{fmt.Sprintf("Ваш ID: %d", uid)}
	copyRows := [][]kbBtn{}
	// premium emoji in the message
	u16 := utf16.Encode([]rune(m.GetMessage()))
	seen := map[int64]bool{}
	for _, e := range m.GetEntities() {
		if e.GetPredicateName() != mtproto.Predicate_messageEntityCustomEmoji {
			continue
		}
		doc := e.GetDocumentId()
		if doc == 0 || seen[doc] {
			continue
		}
		seen[doc] = true
		ch := ""
		if o, l := int(e.GetOffset()), int(e.GetLength()); o >= 0 && o+l <= len(u16) {
			ch = string(utf16.Decode(u16[o : o+l]))
		}
		if len(seen) == 1 {
			lines = append(lines, "", "Премиум-эмодзи:")
		}
		lines = append(lines, fmt.Sprintf("%s — %d", ch, doc))
		if len(copyRows) < 6 {
			copyRows = append(copyRows, []kbBtn{{Text: "Скопировать ID " + ch, Copy: strconv.FormatInt(doc, 10)}})
		}
	}
	// a sticker / document
	if media := m.GetMedia(); media != nil && media.GetDocument() != nil && media.GetDocument().GetId() != 0 {
		lines = append(lines, "", fmt.Sprintf("ID файла (стикер / документ): %d", media.GetDocument().GetId()))
	}
	// a forwarded message
	if f := m.GetFwdFrom(); f != nil {
		if p := f.GetFromId(); p != nil && p.GetUserId() != 0 {
			lines = append(lines, "", fmt.Sprintf("Переслано от пользователя: %d", p.GetUserId()))
			copyRows = append(copyRows, []kbBtn{{Text: "Скопировать ID автора", Copy: strconv.FormatInt(p.GetUserId(), 10)}})
		} else if f.GetFromName() != nil {
			lines = append(lines, "", "Автор скрыл свой аккаунт в пересылке — его ID недоступен.")
		}
	}
	if len(lines) == 1 {
		lines = append(lines, "", "Отправьте премиум-эмодзи, стикер или перешлите сообщение, чтобы узнать ID.")
	}
	rows := append(copyRows, b.menu(uid)...)
	b.s.botSend(ctx, b.id, uid, strings.Join(lines, "\n"), nil, inlineMarkup(rows))
}

func (b *idBot) callback(ctx context.Context, uid int64, msgId int32, data string) (string, bool) {
	switch data {
	case "help":
		return "Напишите сообщение с премиум-эмодзи (из панели эмодзи) и отправьте мне — я пришлю ID каждого.", true
	case "me":
		var u struct {
			Name     string `db:"first_name"`
			Username string `db:"username"`
		}
		_ = b.s.db().QueryRowPartial(ctx, &u, "select first_name, username from users where id = ? limit 1", uid)
		uname := "нет"
		if u.Username != "" {
			uname = "@" + u.Username
		}
		return fmt.Sprintf("%s\nID: %d\nИмя пользователя: %s", u.Name, uid, uname), true
	}
	return "", false
}
