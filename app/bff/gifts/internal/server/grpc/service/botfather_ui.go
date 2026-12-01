package service

// BotFather with inline buttons, like Telegram's: /mybots -> list of bots -> the bot's menu
// (API Token / Edit Bot / Bot Settings / Payments / Transfer Ownership / Delete Bot / Back to Bot List).
// Callback data: "l:<page>", "b:<bot>", "t:<bot>", "r:<bot>", "e:<bot>", "en|ed|ea|ec|ep:<bot>",
// "s:<bot>", "sg|sp|sm:<bot>", "p:<bot>", "o:<bot>", "d:<bot>", "dy:<bot>", "k:<action>:<bot>".

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/teamgram/proto/mtproto"
)

const botsPerPage = 6

func (bf *botFather) send(ctx context.Context, to int64, text string, rows [][]kbBtn) {
	var markup *mtproto.ReplyMarkup
	if rows != nil {
		markup = inlineMarkup(rows)
	}
	bf.s.botSend(ctx, bf.id, to, text, botFatherEntities(text), markup)
}

func (bf *botFather) edit2(ctx context.Context, uid int64, msgId int32, text string, rows [][]kbBtn) {
	var markup *mtproto.ReplyMarkup
	if rows != nil {
		markup = inlineMarkup(rows)
	}
	if !bf.s.botEdit(ctx, bf.id, uid, msgId, text, botFatherEntities(text), markup) {
		bf.s.botSend(ctx, bf.id, uid, text, botFatherEntities(text), markup)
	}
}

// listRows - the bots as buttons, two per row, with paging; action "" opens the bot's menu
func (bf *botFather) listRows(bots []myBot, page int, action string) [][]kbBtn {
	rows := [][]kbBtn{}
	start := page * botsPerPage
	if start >= len(bots) {
		start, page = 0, 0
	}
	end := start + botsPerPage
	if end > len(bots) {
		end = len(bots)
	}
	row := []kbBtn{}
	for _, b := range bots[start:end] {
		data := "b:" + strconv.FormatInt(b.Id, 10)
		if action != "" {
			data = "k:" + action + ":" + strconv.FormatInt(b.Id, 10)
		}
		row = append(row, cb("@"+b.Username, data))
		if len(row) == 2 {
			rows = append(rows, row)
			row = []kbBtn{}
		}
	}
	if len(row) > 0 {
		rows = append(rows, row)
	}
	nav := []kbBtn{}
	if page > 0 {
		nav = append(nav, cb("«", fmt.Sprintf("l:%d:%s", page-1, action)))
	}
	if end < len(bots) {
		nav = append(nav, cb("»", fmt.Sprintf("l:%d:%s", page+1, action)))
	}
	if len(nav) > 0 {
		rows = append(rows, nav)
	}
	if action == "" {
		rows = append(rows, []kbBtn{cb("Создать нового бота", "new").with("success", iconAdd)})
	}
	return rows
}

func botMenuRows(id int64) [][]kbBtn {
	s := strconv.FormatInt(id, 10)
	return [][]kbBtn{
		{cb("API токен", "t:"+s).with("primary", 0), cb("Изменить бота", "e:"+s).with("", iconEdit)},
		{cb("Настройки бота", "s:"+s).with("", iconSetting), cb("Платежи", "p:"+s).with("", iconStar)},
		{cb("Передать владение", "o:"+s), cb("Удалить бота", "d:"+s).with("danger", iconCross)},
		{cb("« Назад к списку ботов", "l:0:")},
	}
}

func back(id int64) []kbBtn {
	return []kbBtn{cb("« Назад к боту", "b:"+strconv.FormatInt(id, 10))}
}

func (bf *botFather) botInfo(ctx context.Context, id int64) (desc string, about string, commands []string, groups bool, history bool, menuUrl string) {
	var b struct {
		Desc    string `db:"description"`
		NoChats bool   `db:"bot_nochats"`
		History bool   `db:"bot_chat_history"`
		About   string `db:"about"`
	}
	_ = bf.s.db().QueryRowPartial(ctx, &b, "select b.description, b.bot_nochats, b.bot_chat_history, u.about from bots b join users u on u.id = b.bot_id where b.bot_id = ? limit 1", id)
	var cmds []struct {
		C string `db:"command"`
		D string `db:"description"`
	}
	_ = bf.s.db().QueryRowsPartial(ctx, &cmds, "select command, description from bot_commands where bot_id = ? order by id", id)
	for _, c := range cmds {
		commands = append(commands, "/"+c.C+" - "+c.D)
	}
	var m struct {
		Url string `db:"url"`
	}
	_ = bf.s.db().QueryRowPartial(ctx, &m, "select url from archer_bot_menu where bot_id = ? limit 1", id)
	return b.Desc, b.About, commands, !b.NoChats, b.History, m.Url
}

func (bf *botFather) callback(ctx context.Context, uid int64, msgId int32, data string) (string, bool) {
	bf.mu.Lock()
	defer bf.mu.Unlock()
	parts := strings.Split(data, ":")
	if data == "new" {
		bf.setState(ctx, uid, "newbot_name", 0, "")
		bf.send(ctx, uid, "Хорошо, новый бот. Как мы его назовём? Пожалуйста, выберите имя для бота.", nil)
		return "", false
	}
	bots := bf.myBots(ctx, uid)
	if parts[0] == "l" {
		page, _ := strconv.Atoi(parts[1])
		action := ""
		if len(parts) > 2 {
			action = parts[2]
		}
		if len(bots) == 0 {
			bf.edit2(ctx, uid, msgId, "У вас пока нет ботов. Создайте первого командой /newbot.", [][]kbBtn{{cb("Создать нового бота", "new").with("success", iconAdd)}})
			return "", false
		}
		bf.edit2(ctx, uid, msgId, "Выберите бота из списка:", bf.listRows(bots, page, action))
		return "", false
	}
	idStr := parts[len(parts)-1]
	id, _ := strconv.ParseInt(idStr, 10, 64)
	var b *myBot
	for i := range bots {
		if bots[i].Id == id {
			b = &bots[i]
		}
	}
	if b == nil {
		return "Это не ваш бот.", true
	}
	switch parts[0] {
	case "k": // a /command picker: run the command for the chosen bot
		bf.setState(ctx, uid, "", 0, "")
		bf.picked(ctx, uid, b, parts[1])
	case "b":
		bf.edit2(ctx, uid, msgId, fmt.Sprintf("Вот он: %s @%s.\nЧто вы хотите сделать с ботом?", b.Name, b.Username), botMenuRows(id))
	case "t":
		bf.edit2(ctx, uid, msgId, fmt.Sprintf("Вот токен бота @%s:\n\n%s\n\nАдрес Bot API: %s/bot<токен>/<метод>\nМетоды совпадают с Telegram Bot API: подойдут aiogram, python-telegram-bot и другие библиотеки.", b.Username, b.Token, bapiBaseURL()), [][]kbBtn{
			{kbBtn{Text: "Скопировать токен", Copy: b.Token}.with("primary", 0)},
			{kbBtn{Text: "Документация Bot API", Url: "https://www.archergram.com/api/#bot-api"}},
			{cb("Отозвать токен", "r:"+idStr).with("danger", iconCross)},
			back(id),
		})
	case "r":
		token := fmt.Sprintf("%d:%s", b.Id, randomToken())
		_, _ = bf.s.db().Exec(ctx, "update bots set token = ? where bot_id = ?", token, b.Id)
		bf.edit2(ctx, uid, msgId, fmt.Sprintf("Токен бота @%s отозван. Новый токен:\n\n%s", b.Username, token), [][]kbBtn{
			{kbBtn{Text: "Скопировать токен", Copy: token}.with("primary", 0)}, back(id),
		})
		return "Токен заменён", false
	case "e":
		desc, about, cmds, _, _, _ := bf.botInfo(ctx, id)
		text := fmt.Sprintf("Изменить @%s.\n\nИмя: %s\nОписание: %s\nО боте: %s\nКоманды: %s", b.Username, b.Name,
			orDash(desc), orDash(about), orDash(strings.Join(cmds, ", ")))
		bf.edit2(ctx, uid, msgId, text, [][]kbBtn{
			{cb("Изменить имя", "en:"+idStr).with("", iconEdit), cb("Изменить описание", "ed:"+idStr)},
			{cb("Изменить «О боте»", "ea:"+idStr), cb("Изменить фото", "ep:"+idStr)},
			{cb("Изменить команды", "ec:"+idStr)},
			back(id),
		})
	case "en", "ed", "ea", "ec":
		field := map[string]string{"en": "name", "ed": "description", "ea": "about", "ec": "commands"}[parts[0]]
		bf.picked(ctx, uid, b, field)
	case "ep":
		bf.send(ctx, uid, fmt.Sprintf("Чтобы изменить фото бота @%s, откройте его профиль, нажмите «Изменить» (карандаш) и выберите фото.", b.Username), nil)
	case "s":
		_, _, _, groups, history, menuUrl := bf.botInfo(ctx, id)
		bf.edit2(ctx, uid, msgId, fmt.Sprintf("Настройки бота @%s.\n\nДобавление в группы: %s\nРежим приватности: %s\nКнопка меню (мини-приложение): %s",
			b.Username, onOff(groups), onOff(!history), orDash(menuUrl)), [][]kbBtn{
			{cb("Группы: "+onOff(groups), "sg:"+idStr).with(styleOf(groups), 0), cb("Приватность: "+onOff(!history), "sp:"+idStr).with(styleOf(!history), 0)},
			{cb("Кнопка меню и мини-приложение", "sm:"+idStr).with("primary", iconSetting)},
			back(id),
		})
	case "sg":
		_, _ = bf.s.db().Exec(ctx, "update bots set bot_nochats = 1 - bot_nochats, bot_info_version = bot_info_version + 1 where bot_id = ?", id)
		bf.s.flushUser(ctx, id)
		return bf.callbackLocked(ctx, uid, msgId, "s:"+idStr, "Готово")
	case "sp":
		_, _ = bf.s.db().Exec(ctx, "update bots set bot_chat_history = 1 - bot_chat_history, bot_info_version = bot_info_version + 1 where bot_id = ?", id)
		bf.s.flushUser(ctx, id)
		return bf.callbackLocked(ctx, uid, msgId, "s:"+idStr, "Готово")
	case "sm":
		bf.setState(ctx, uid, "edit", id, "menuurl")
		bf.send(ctx, uid, fmt.Sprintf("Отправьте ссылку на мини-приложение бота @%s (https://...). Она откроется кнопкой меню рядом с полем ввода. Чтобы убрать кнопку, отправьте /empty.", b.Username), nil)
	case "p":
		bf.edit2(ctx, uid, msgId, fmt.Sprintf("Платежи для @%s.\n\nПриём платежей картами в ArcherGram пока недоступен. Боты могут принимать Stars, когда появится Bot API.", b.Username), [][]kbBtn{back(id)})
	case "o":
		bf.setState(ctx, uid, "edit", id, "transfer")
		bf.send(ctx, uid, fmt.Sprintf("Кому передать бота @%s? Отправьте имя пользователя нового владельца, например @username. Отменить — /cancel", b.Username), nil)
	case "d":
		bf.edit2(ctx, uid, msgId, fmt.Sprintf("Вы собираетесь удалить бота @%s. Это нельзя отменить. Вы уверены?", b.Username), [][]kbBtn{
			{cb("Да, удалить бота", "dy:"+idStr).with("danger", iconCross)},
			{cb("Нет", "b:"+idStr).with("primary", 0)},
		})
	case "dy":
		bf.deleteBot(ctx, id)
		bf.edit2(ctx, uid, msgId, fmt.Sprintf("Бот @%s удалён.", b.Username), [][]kbBtn{{cb("« Назад к списку ботов", "l:0:")}})
		return "Бот удалён", false
	}
	return "", false
}

// callbackLocked - re-render another screen from inside a callback (the mutex is held)
func (bf *botFather) callbackLocked(ctx context.Context, uid int64, msgId int32, data, toast string) (string, bool) {
	bf.mu.Unlock()
	defer bf.mu.Lock()
	bf.callback(ctx, uid, msgId, data)
	return toast, false
}

func (bf *botFather) deleteBot(ctx context.Context, botId int64) {
	_, _ = bf.s.db().Exec(ctx, "update users set deleted = 1 where id = ?", botId)
	_, _ = bf.s.db().Exec(ctx, "delete from username where peer_type = ? and peer_id = ?", mtproto.PEER_USER, botId)
	_, _ = bf.s.db().Exec(ctx, "update bots set token = concat('deleted:', bot_id) where bot_id = ?", botId)
	_, _ = bf.s.db().Exec(ctx, "delete from archer_bot_menu where bot_id = ?", botId)
	bf.s.flushUser(ctx, botId)
}

func orDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "—"
	}
	return s
}

func onOff(v bool) string {
	if v {
		return "вкл."
	}
	return "выкл."
}

func styleOf(on bool) string {
	if on {
		return "success"
	}
	return ""
}
