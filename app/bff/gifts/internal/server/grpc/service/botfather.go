package service

// @BotFather of ArcherGram: a verified bot account that creates and manages bots in a chat, like Telegram's.
// Bots are regular teamgram bots (users.user_type = 3 + bots row with a token + username row), so a created bot can
// log in with its token (auth.importBotAuthorization) through any MTProto client library.
//
// Incoming messages are read from BotFather's own message box (messages.user_id = BotFather), answers are pushed
// from the BotFather account like service notifications.

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"math/big"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/teamgram/proto/mtproto"
	"github.com/zeromicro/go-zero/core/logx"
)

const (
	botFatherUsername = "BotFather"
	botTypeRegular    = 1
)

var reBotUsername = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{3,30}[Bb][Oo][Tt]$`)

type botFather struct {
	s      *Service
	id     int64
	lastId int64
	mu     sync.Mutex
}

func randomToken() string {
	b := make([]byte, 26)
	_, _ = rand.Read(b)
	return strings.NewReplacer("+", "A", "/", "b", "=", "").Replace(base64.StdEncoding.EncodeToString(b))[:35]
}

func randomAccessHash() int64 {
	n, _ := rand.Int(rand.Reader, big.NewInt(1<<62))
	return n.Int64() + 1
}

// createBotUser - a bot account with a username and a token; returns the bot id
func (s *Service) createBotUser(ctx context.Context, creator int64, name, username, description string, verified bool) (int64, string, error) {
	// users.phone is unique: a bot gets a placeholder that is not a phone number ("bot:<id>")
	res, err := s.db().Exec(ctx, `insert into users(user_type, access_hash, first_name, username, phone, country_code, verified, is_bot, about)
		values (3, ?, ?, ?, ?, '', ?, 1, ?)`, randomAccessHash(), name, username, fmt.Sprintf("bot:new:%d", randomAccessHash()), verified, "")
	if err != nil {
		return 0, "", err
	}
	id, _ := res.LastInsertId()
	_, _ = s.db().Exec(ctx, "update users set phone = ? where id = ?", fmt.Sprintf("bot:%d", id), id)
	if _, err = s.db().Exec(ctx, "insert into username(username, peer_type, peer_id, editable, active, order2) values (?, ?, ?, 1, 1, ?)",
		username, mtproto.PEER_USER, id, time.Now().UnixNano()); err != nil {
		_, _ = s.db().Exec(ctx, "delete from users where id = ?", id)
		return 0, "", err
	}
	token := fmt.Sprintf("%d:%s", id, randomToken())
	if _, err = s.db().Exec(ctx, `insert into bots(bot_id, bot_type, creator_user_id, token, description, bot_chat_history, bot_nochats, verified)
		values (?, ?, ?, ?, ?, 0, 0, ?)`, id, botTypeRegular, creator, token, description, verified); err != nil {
		return 0, "", err
	}
	return id, token, nil
}

func (s *Service) startBotFather() {
	bf := &botFather{s: s}
	go bf.loop()
}

func (bf *botFather) ensure(ctx context.Context) bool {
	var u struct {
		Id int64 `db:"peer_id"`
	}
	if err := bf.s.db().QueryRowPartial(ctx, &u, "select peer_id from username where username = ? and deleted = 0 limit 1", botFatherUsername); err == nil && u.Id != 0 {
		bf.id = u.Id
		return true
	}
	id, _, err := bf.s.createBotUser(ctx, 0, "BotFather", botFatherUsername,
		"BotFather — главный бот ArcherGram. Он помогает создавать новых ботов и управлять ими.", true)
	if err != nil {
		logx.Errorf("botfather: create: %v", err)
		return false
	}
	_, _ = bf.s.db().Exec(ctx, "update users set about = ? where id = ?", "Создаю ботов и управляю ими. Отправьте /newbot", id)
	bf.id = id
	logx.Infof("botfather: created @%s (%d)", botFatherUsername, id)
	return true
}

func (bf *botFather) loop() {
	time.Sleep(15 * time.Second)
	ctx := context.Background()
	for !bf.ensure(ctx) {
		time.Sleep(time.Minute)
	}
	_, _ = bf.s.db().Exec(ctx, "create table if not exists archer_bot_menu (bot_id bigint not null primary key, text varchar(64) not null default '', url varchar(512) not null default '') default charset=utf8mb4")
	registerBotCallbacks(bf.id, bf.callback)
	botFatherId = bf.id
	bf.lastId = bf.s.botCursor(ctx, bf.id)
	for {
		var rows []struct {
			Id     int64  `db:"id"`
			Sender int64  `db:"sender_user_id"`
			Text   string `db:"message"`
		}
		_ = bf.s.db().QueryRowsPartial(ctx, &rows, "select id, sender_user_id, message from messages where user_id = ? and id > ? and sender_user_id <> ? and peer_type = ? order by id limit 50",
			bf.id, bf.lastId, bf.id, mtproto.PEER_USER)
		for _, m := range rows {
			bf.lastId = m.Id
			func() {
				defer func() {
					if r := recover(); r != nil {
						logx.Errorf("botfather: %v", r)
					}
				}()
				bf.handle(ctx, m.Sender, strings.TrimSpace(m.Text))
			}()
		}
		if len(rows) > 0 {
			bf.s.saveBotCursor(ctx, bf.id, bf.lastId)
		}
		time.Sleep(time.Second)
	}
}

var reMention = regexp.MustCompile(`@[A-Za-z][A-Za-z0-9_]{3,31}`)

// botFatherEntities - exact @username mentions (UTF-16 offsets), so a link never takes the punctuation after it
func botFatherEntities(text string) []*mtproto.MessageEntity {
	list := []*mtproto.MessageEntity{}
	for _, m := range reMention.FindAllStringIndex(text, -1) {
		list = append(list, mtproto.MakeTLMessageEntityMention(&mtproto.MessageEntity{
			Offset: u16len(text[:m[0]]), Length: u16len(text[m[0]:m[1]]),
		}).To_MessageEntity())
	}
	return list
}

func (bf *botFather) reply(ctx context.Context, to int64, text string) {
	bf.s.botSend(ctx, bf.id, to, text, botFatherEntities(text), nil)
}

// ---------------------------------------------------------------- conversation state

func (bf *botFather) state(ctx context.Context, uid int64) (string, int64, string) {
	var st struct {
		State string `db:"state"`
		BotId int64  `db:"bot_id"`
		Data  string `db:"data"`
	}
	_ = bf.s.db().QueryRowPartial(ctx, &st, "select state, bot_id, data from archer_botfather_state where user_id = ? limit 1", uid)
	return st.State, st.BotId, st.Data
}

func (bf *botFather) setState(ctx context.Context, uid int64, state string, botId int64, data string) {
	_, _ = bf.s.db().Exec(ctx, "replace into archer_botfather_state(user_id, state, bot_id, data, updated) values (?, ?, ?, ?, ?)",
		uid, state, botId, data, time.Now().Unix())
}

type myBot struct {
	Id       int64  `db:"bot_id"`
	Username string `db:"username"`
	Name     string `db:"first_name"`
	Token    string `db:"token"`
}

func (bf *botFather) myBots(ctx context.Context, uid int64) []myBot {
	var list []myBot
	_ = bf.s.db().QueryRowsPartial(ctx, &list, `select b.bot_id, u.username, u.first_name, b.token from bots b join users u on u.id = b.bot_id
		where b.creator_user_id = ? and u.deleted = 0 order by b.id`, uid)
	return list
}

func (bf *botFather) findMyBot(ctx context.Context, uid int64, text string) *myBot {
	name := strings.TrimPrefix(strings.TrimSpace(text), "@")
	for _, b := range bf.myBots(ctx, uid) {
		if strings.EqualFold(b.Username, name) {
			bb := b
			return &bb
		}
	}
	return nil
}

func botList(bots []myBot) string {
	lines := make([]string, 0, len(bots))
	for _, b := range bots {
		lines = append(lines, "@"+b.Username)
	}
	return strings.Join(lines, "\n")
}

const botFatherHelp = `Я помогу создать ботов ArcherGram и управлять ими. Документация: https://www.archergram.com/faq/

Команды:

/newbot - создать нового бота
/mybots - ваши боты

Изменить бота
/setname - изменить имя бота
/setdescription - изменить описание бота
/setabouttext - изменить текст «О боте»
/setuserpic - изменить фото бота
/setcommands - изменить список команд
/deletebot - удалить бота

Настройки бота
/token - получить токен доступа
/revoke - отозвать токен и выдать новый
/setinline - включить или выключить инлайн-режим
/setinlinegeo - запросы геопозиции в инлайн-режиме
/setinlinefeedback - отзывы об инлайн-результатах
/setjoingroups - можно ли добавлять бота в группы
/setprivacy - режим приватности в группах

Веб-приложения
/myapps - ваши веб-приложения
/newapp - создать веб-приложение
/listapps - список веб-приложений
/editapp - изменить веб-приложение
/deleteapp - удалить веб-приложение

Игры
/mygames - ваши игры
/newgame - создать игру
/listgames - список игр
/editgame - изменить игру
/deletegame - удалить игру`

// commands that first ask "which bot?"
var botFatherPickers = map[string]string{
	"/setname": "name", "/setdescription": "description", "/setabouttext": "about", "/setcommands": "commands",
	"/deletebot": "delete", "/token": "token", "/revoke": "revoke", "/setjoingroups": "joingroups",
	"/setinline": "inline", "/setuserpic": "userpic", "/setprivacy": "privacy", "/setinlinegeo": "inlinegeo",
	"/setinlinefeedback": "inlinefeedback",
}

var botFatherLater = map[string]bool{
	"/myapps": true, "/newapp": true, "/listapps": true, "/editapp": true, "/deleteapp": true,
	"/mygames": true, "/newgame": true, "/listgames": true, "/editgame": true, "/deletegame": true,
}

func (bf *botFather) handle(ctx context.Context, uid int64, text string) {
	bf.mu.Lock()
	defer bf.mu.Unlock()
	cmd := strings.ToLower(strings.Fields(text + " ")[0])
	if i := strings.Index(cmd, "@"); i > 0 {
		cmd = cmd[:i]
	}
	if strings.HasPrefix(cmd, "/") {
		cmd = strings.TrimRight(cmd, ".,!?;:") // "/cancel." tapped at the end of a sentence
	}
	if strings.HasPrefix(cmd, "/") {
		switch {
		case cmd == "/start" || cmd == "/help":
			bf.setState(ctx, uid, "", 0, "")
			bf.reply(ctx, uid, botFatherHelp)
		case cmd == "/cancel":
			bf.setState(ctx, uid, "", 0, "")
			bf.reply(ctx, uid, "Действие отменено. Чем ещё могу помочь? Отправьте /help, чтобы увидеть список команд.")
		case cmd == "/newbot":
			bf.setState(ctx, uid, "newbot_name", 0, "")
			bf.reply(ctx, uid, "Хорошо, новый бот. Как мы его назовём? Пожалуйста, выберите имя для бота.")
		case cmd == "/mybots":
			bots := bf.myBots(ctx, uid)
			if len(bots) == 0 {
				bf.send(ctx, uid, "У вас пока нет ботов. Создайте первого командой /newbot.", [][]kbBtn{{cb("Создать нового бота", "new").with("success", iconAdd)}})
			} else {
				bf.send(ctx, uid, "Выберите бота из списка:", bf.listRows(bots, 0, ""))
			}
		case botFatherLater[cmd]:
			bf.reply(ctx, uid, "Веб-приложения и игры для ботов в ArcherGram пока недоступны. Мы сообщим, когда они появятся.")
		case botFatherPickers[cmd] != "":
			bots := bf.myBots(ctx, uid)
			if len(bots) == 0 {
				bf.reply(ctx, uid, "У вас пока нет ботов. Создайте бота командой /newbot.")
				return
			}
			bf.setState(ctx, uid, "pick", 0, botFatherPickers[cmd])
			bf.send(ctx, uid, "Выберите бота:", bf.listRows(bots, 0, botFatherPickers[cmd]))
		default:
			bf.reply(ctx, uid, "Неизвестная команда. Отправьте /help, чтобы увидеть список команд.")
		}
		return
	}

	state, botId, data := bf.state(ctx, uid)
	switch state {
	case "newbot_name":
		name := []rune(text)
		if len(name) == 0 || len(name) > 64 {
			bf.reply(ctx, uid, "Имя должно быть от 1 до 64 символов. Попробуйте ещё раз.")
			return
		}
		bf.setState(ctx, uid, "newbot_username", 0, text)
		bf.reply(ctx, uid, "Отлично. Теперь выберите имя пользователя для бота. Оно должно заканчиваться на «bot», например TetrisBot или tetris_bot.")
	case "newbot_username":
		username := strings.TrimPrefix(text, "@")
		if !reBotUsername.MatchString(username) {
			bf.reply(ctx, uid, "Извините, имя пользователя должно заканчиваться на «bot», содержать 5–32 символа: латиница, цифры и _. Попробуйте ещё раз.")
			return
		}
		var n struct {
			N int64 `db:"n"`
		}
		_ = bf.s.db().QueryRowPartial(ctx, &n, "select count(*) n from username where username = ?", username)
		if n.N > 0 {
			bf.reply(ctx, uid, "Извините, это имя пользователя уже занято. Попробуйте другое.")
			return
		}
		if len(bf.myBots(ctx, uid)) >= 20 {
			bf.setState(ctx, uid, "", 0, "")
			bf.reply(ctx, uid, "Нельзя создать больше 20 ботов. Удалите ненужного командой /deletebot.")
			return
		}
		_, token, err := bf.s.createBotUser(ctx, uid, data, username, "", false)
		if err != nil {
			logx.Errorf("botfather: create bot: %v", err)
			bf.reply(ctx, uid, "Не удалось создать бота. Попробуйте позже.")
			return
		}
		bf.setState(ctx, uid, "", 0, "")
		bf.reply(ctx, uid, fmt.Sprintf("Готово! Ваш новый бот: @%s\n\nИмя, описание и фото можно изменить в профиле бота: откройте его и нажмите «Изменить». Остальные команды — /help.\n\n"+
			"Токен для доступа к Bot API ArcherGram:\n%s\n\nХраните токен в секрете: с ним любой может управлять вашим ботом.\n\n"+
			"Адрес Bot API: %s/bot<токен>/<метод>\nОписание: https://www.archergram.com/api/#bot-api", username, token, bapiBaseURL()))
	case "pick":
		b := bf.findMyBot(ctx, uid, text)
		if b == nil {
			bf.reply(ctx, uid, "Не нашёл такого бота среди ваших. Отправьте имя пользователя из списка или /cancel")
			return
		}
		bf.picked(ctx, uid, b, data)
	case "edit":
		bf.edit(ctx, uid, botId, data, text)
	default:
		bf.reply(ctx, uid, "Отправьте /help, чтобы увидеть список команд.")
	}
}

func (bf *botFather) picked(ctx context.Context, uid int64, b *myBot, action string) {
	switch action {
	case "token":
		bf.setState(ctx, uid, "", 0, "")
		bf.reply(ctx, uid, fmt.Sprintf("Токен бота @%s:\n%s\n\nАдрес Bot API: %s/bot<токен>/<метод>", b.Username, b.Token, bapiBaseURL()))
	case "revoke":
		token := fmt.Sprintf("%d:%s", b.Id, randomToken())
		_, _ = bf.s.db().Exec(ctx, "update bots set token = ? where bot_id = ?", token, b.Id)
		bf.setState(ctx, uid, "", 0, "")
		bf.reply(ctx, uid, fmt.Sprintf("Токен бота @%s отозван. Новый токен:\n%s", b.Username, token))
	case "delete":
		bf.setState(ctx, uid, "edit", b.Id, "delete")
		bf.reply(ctx, uid, fmt.Sprintf("Вы собираетесь удалить бота @%s. Чтобы подтвердить, отправьте фразу:\nДа, я уверен", b.Username))
	case "name":
		bf.setState(ctx, uid, "edit", b.Id, "name")
		bf.reply(ctx, uid, "Отправьте новое имя бота.")
	case "description":
		bf.setState(ctx, uid, "edit", b.Id, "description")
		bf.reply(ctx, uid, "Отправьте новое описание бота — его видят люди, которые открывают чат с ботом впервые.")
	case "about":
		bf.setState(ctx, uid, "edit", b.Id, "about")
		bf.reply(ctx, uid, "Отправьте новый текст «О боте» (до 120 символов) — он показывается в профиле бота.")
	case "commands":
		bf.setState(ctx, uid, "edit", b.Id, "commands")
		bf.reply(ctx, uid, "Отправьте список команд, по одной в строке:\nкоманда - описание\n\nНапример:\nstart - начать\nhelp - помощь")
	case "joingroups":
		var v struct {
			No bool `db:"bot_nochats"`
		}
		_ = bf.s.db().QueryRowPartial(ctx, &v, "select bot_nochats from bots where bot_id = ? limit 1", b.Id)
		_, _ = bf.s.db().Exec(ctx, "update bots set bot_nochats = ?, bot_info_version = bot_info_version + 1 where bot_id = ?", !v.No, b.Id)
		bf.s.flushUser(ctx, b.Id)
		bf.setState(ctx, uid, "", 0, "")
		if !v.No {
			bf.reply(ctx, uid, fmt.Sprintf("Готово. Бота @%s больше нельзя добавлять в группы.", b.Username))
		} else {
			bf.reply(ctx, uid, fmt.Sprintf("Готово. Бота @%s снова можно добавлять в группы.", b.Username))
		}
	case "userpic":
		bf.setState(ctx, uid, "", 0, "")
		bf.reply(ctx, uid, fmt.Sprintf("Чтобы изменить фото бота @%s, откройте его профиль, нажмите «Изменить» (карандаш) и выберите фото.", b.Username))
	default:
		// photo, inline mode and privacy need client and server support that ArcherGram does not have yet
		bf.setState(ctx, uid, "", 0, "")
		bf.reply(ctx, uid, "Эта настройка в ArcherGram пока недоступна. Мы сообщим, когда она появится.")
	}
}

func (bf *botFather) edit(ctx context.Context, uid, botId int64, field, text string) {
	var owner struct {
		Creator  int64  `db:"creator_user_id"`
		Username string `db:"username"`
	}
	if err := bf.s.db().QueryRowPartial(ctx, &owner, "select b.creator_user_id, u.username from bots b join users u on u.id = b.bot_id where b.bot_id = ? limit 1", botId); err != nil || owner.Creator != uid {
		bf.setState(ctx, uid, "", 0, "")
		bf.reply(ctx, uid, "Бот не найден.")
		return
	}
	done := "Готово. "
	switch field {
	case "name":
		if l := len([]rune(text)); l == 0 || l > 64 {
			bf.reply(ctx, uid, "Имя должно быть от 1 до 64 символов.")
			return
		}
		_, _ = bf.s.db().Exec(ctx, "update users set first_name = ? where id = ?", text, botId)
		done += "Имя бота обновлено."
	case "description":
		if len([]rune(text)) > 512 {
			bf.reply(ctx, uid, "Описание должно быть не длиннее 512 символов.")
			return
		}
		_, _ = bf.s.db().Exec(ctx, "update bots set description = ?, bot_info_version = bot_info_version + 1 where bot_id = ?", text, botId)
		done += "Описание бота обновлено."
	case "about":
		if len([]rune(text)) > 120 {
			bf.reply(ctx, uid, "Текст «О боте» должен быть не длиннее 120 символов.")
			return
		}
		_, _ = bf.s.db().Exec(ctx, "update users set about = ? where id = ?", text, botId)
		done += "Текст «О боте» обновлён."
	case "commands":
		_, _ = bf.s.db().Exec(ctx, "delete from bot_commands where bot_id = ?", botId)
		n := 0
		for _, line := range strings.Split(text, "\n") {
			p := strings.SplitN(line, "-", 2)
			if len(p) != 2 {
				continue
			}
			c := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(p[0]), "/"))
			d := strings.TrimSpace(p[1])
			if c == "" || d == "" || len(c) > 32 {
				continue
			}
			_, _ = bf.s.db().Exec(ctx, "insert into bot_commands(bot_id, command, description) values (?, ?, ?)", botId, c, d)
			n++
		}
		_, _ = bf.s.db().Exec(ctx, "update bots set bot_info_version = bot_info_version + 1 where bot_id = ?", botId)
		done += fmt.Sprintf("Список команд обновлён: %d.", n)
	case "menuurl":
		if text == "/empty" {
			_, _ = bf.s.db().Exec(ctx, "delete from archer_bot_menu where bot_id = ?", botId)
			done += "Кнопка меню убрана."
			break
		}
		if !strings.HasPrefix(text, "https://") || len(text) > 512 {
			bf.reply(ctx, uid, "Нужна ссылка, которая начинается с https://. Попробуйте ещё раз или /cancel")
			return
		}
		_, _ = bf.s.db().Exec(ctx, "replace into archer_bot_menu(bot_id, text, url) values (?, ?, ?)", botId, "Open", text)
		_, _ = bf.s.db().Exec(ctx, "update bots set bot_info_version = bot_info_version + 1 where bot_id = ?", botId)
		done += "Кнопка меню «Open» открывает мини-приложение бота."
	case "transfer":
		name := strings.TrimPrefix(strings.TrimSpace(text), "@")
		var to struct {
			Id int64 `db:"peer_id"`
		}
		if err := bf.s.db().QueryRowPartial(ctx, &to, "select n.peer_id from username n join users u on u.id = n.peer_id where n.username = ? and n.peer_type = ? and n.deleted = 0 and u.is_bot = 0 limit 1", name, mtproto.PEER_USER); err != nil || to.Id == 0 {
			bf.reply(ctx, uid, "Не нашёл такого пользователя. Отправьте имя пользователя, например @username, или /cancel")
			return
		}
		if to.Id == uid {
			bf.reply(ctx, uid, "Это вы. Отправьте имя пользователя другого человека или /cancel")
			return
		}
		_, _ = bf.s.db().Exec(ctx, "update bots set creator_user_id = ? where bot_id = ?", to.Id, botId)
		done += fmt.Sprintf("Бот @%s передан пользователю @%s.", owner.Username, name)
	case "delete":
		if text != "Да, я уверен" {
			bf.setState(ctx, uid, "", 0, "")
			bf.reply(ctx, uid, "Удаление отменено.")
			return
		}
		_, _ = bf.s.db().Exec(ctx, "update users set deleted = 1 where id = ?", botId)
		_, _ = bf.s.db().Exec(ctx, "delete from username where peer_type = ? and peer_id = ?", mtproto.PEER_USER, botId)
		_, _ = bf.s.db().Exec(ctx, "update bots set token = concat('deleted:', bot_id) where bot_id = ?", botId)
		done += fmt.Sprintf("Бот @%s удалён.", owner.Username)
	}
	bf.s.flushUser(ctx, botId)
	bf.setState(ctx, uid, "", 0, "")
	bf.reply(ctx, uid, done+" Отправьте /help, чтобы увидеть список команд.")
}
