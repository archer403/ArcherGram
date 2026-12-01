package service

// @ArcherGrambot in Telegram (env ARCHER_BOT_TOKEN, long polling) - the entry point to ArcherGram:
//   - numbers to sign in with: a free +999 number, the user's own phone (shared contact), collectible +888 numbers;
//   - the login codes of those numbers (phone_login.go);
//   - download the app, the site, the market, the latest version, how to sign in, the rules;
//   - the owner creates collectible +888 numbers ("Коллекционные номера" or /newnumber).
// It used to live in the xenvora.ru web backend (removed on 2026-11-18). Only one poller may use the token.

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zeromicro/go-zero/core/logx"
)

const (
	tgSite     = "https://www.archergram.com"
	tgDownload = "https://www.archergram.com/download/ArcherGram.apk"
	tgMarket   = "https://market.archergram.com"
	tgRules    = "https://www.archergram.com/rules/"
	tgIOS      = "https://www.archergram.com/ios/" // the iPhone file and how to install it (Sideloadly)
)

const tgIPA = "https://www.archergram.com/download/ArcherGram-iOS.ipa"

const tgIOSText = "<b>ArcherGram для iOS</b>\n\n" +
	"IPA ставится через sideload: AltStore, Sideloadly или ESign.\n\n" +
	"Пошаговая установка через Sideloadly — по кнопке «Инструкция»."

const tgSystemsText = "<b>Скачать ArcherGram</b>\n\nВыберите систему:"

func (s *Service) tgSystemsKb() map[string]interface{} {
	return tgKb(
		[]map[string]interface{}{tgBtnURL("Android · APK", tgDownload, "android", "primary")},
		[]map[string]interface{}{tgBtnCb("iPhone · IPA", "ios", "phone")},
		[]map[string]interface{}{tgBtnURL("Веб-версия", "https://web.archergram.com", "web", "")},
		[]map[string]interface{}{tgBtnCb("Назад", "menu", "back")},
	)
}

// premium emoji of the "Telegram Android Icons" pack (the ids the old bot used); without Premium Telegram shows nothing extra
var tgIcon = map[string]string{
	"download": "5886451926995833684", "web": "5879585266426973039", "shop": "5983399041197675256",
	"info": "5879785854284599288", "phone": "5897567714674741148", "back": "5875082500023258804", "android": "5931415565955503486",
	"dial": "5967591100532134862", "crown": "5807868868886009920", "diamond": "5963312935148195483", "check": "5776375003280838798",
}

// the card of the site above the text: the message is as wide as the buttons under it
var tgPreview = map[string]interface{}{"url": tgSite, "prefer_large_media": true, "show_above_text": true}

type tgFrom struct {
	Id        int64  `json:"id"`
	FirstName string `json:"first_name"`
}

type tgUpdate struct {
	UpdateId int64 `json:"update_id"`
	Message  *struct {
		Chat struct {
			Id   int64  `json:"id"`
			Type string `json:"type"`
		} `json:"chat"`
		Text    string  `json:"text"`
		From    *tgFrom `json:"from"`
		Contact *struct {
			Phone  string `json:"phone_number"`
			UserId int64  `json:"user_id"`
		} `json:"contact"`
	} `json:"message"`
	Callback *struct {
		Id      string  `json:"id"`
		Data    string  `json:"data"`
		From    *tgFrom `json:"from"`
		Message *struct {
			MessageId int64 `json:"message_id"`
			Chat      struct {
				Id int64 `json:"id"`
			} `json:"chat"`
		} `json:"message"`
	} `json:"callback_query"`
}

func tgBtnURL(text, url, icon, style string) map[string]interface{} {
	b := map[string]interface{}{"text": text, "url": url}
	if id := tgIcon[icon]; id != "" {
		b["icon_custom_emoji_id"] = id
	}
	if style != "" {
		b["style"] = style
	}
	return b
}

func tgBtnCb(text, data, icon string) map[string]interface{} {
	b := map[string]interface{}{"text": text, "callback_data": data}
	if id := tgIcon[icon]; id != "" {
		b["icon_custom_emoji_id"] = id
	}
	return b
}

func tgKb(rows ...[]map[string]interface{}) map[string]interface{} {
	return map[string]interface{}{"inline_keyboard": rows}
}

func (s *Service) tgMenu(owner bool) map[string]interface{} {
	rows := [][]map[string]interface{}{
		{tgBtnURL("Скачать для Android", tgDownload, "download", "primary"), tgBtnCb("Для iPhone", "ios", "phone")},
		{tgBtnCb("Мои номера", "numbers", "dial"), tgBtnCb("Как войти", "login", "phone")},
		{tgBtnURL("Сайт ArcherGram", tgSite, "web", ""), tgBtnURL("Маркет", tgMarket, "shop", "")},
		{tgBtnCb("Последняя версия", "version", "android"), tgBtnURL("Правила", tgRules, "info", "")},
	}
	if owner {
		rows = append(rows, []map[string]interface{}{tgBtnCb("Коллекционные номера", "collect", "diamond")})
	}
	return tgKb(rows...)
}

func (s *Service) tgIOSKb() map[string]interface{} {
	// like StaticGram: the file link in green, the guide, and the other systems
	return tgKb(
		[]map[string]interface{}{tgBtnURL("Скачать · IPA", tgIPA, "download", "success")},
		[]map[string]interface{}{tgBtnURL("Инструкция", tgIOS, "info", "")},
		[]map[string]interface{}{tgBtnCb("Другая система", "systems", "android")},
	)
}

func tgBack() map[string]interface{} {
	return tgKb([]map[string]interface{}{tgBtnCb("Назад", "menu", "back")})
}

func (s *Service) tgWelcome() string {
	return "<b>Добро пожаловать в ArcherGram!</b>\n\n" +
		"ArcherGram — быстрый и безопасный мессенджер: чаты, каналы, звонки, подарки, звёзды и GRAM.\n\n" +
		"Чтобы войти, получите номер в разделе «Мои номера», скачайте приложение и введите номер — код для входа придёт сюда."
}

func (s *Service) tgVersionText(ctx context.Context) string {
	var u struct {
		Version string `db:"version"`
		Notes   string `db:"notes"`
		Build   int64  `db:"build"`
		Size    int64  `db:"doc_size"`
		Created int64  `db:"created"`
	}
	if err := s.db().QueryRowPartial(ctx, &u, "select version, notes, build, doc_size, created from archer_app_update order by id desc limit 1"); err != nil {
		return "<b>ArcherGram для Android</b>\n\nСкачайте последнюю версию по кнопке «Скачать для Android»."
	}
	when := time.Unix(u.Created, 0).In(time.FixedZone("MSK", 3*3600)).Format("02.01.2006")
	return fmt.Sprintf("<b>ArcherGram %s</b> (сборка %d)\nОбновлено %s · %.0f МБ\n\n%s\n\n<a href=\"%s\">Скачать APK</a>",
		html.EscapeString(u.Version), u.Build, when, float64(u.Size)/1048576, html.EscapeString(u.Notes), tgDownload)
}

const tgLoginText = "<b>Как войти в ArcherGram</b>\n\n" +
	"1. Получите номер в разделе «Мои номера»: бесплатный номер +999 или свой номер телефона.\n" +
	"2. Скачайте и установите приложение. Если Android предупредит о неизвестном источнике, разрешите установку. Для iPhone — инструкция: " + tgIOS + "\n" +
	"3. Откройте ArcherGram, нажмите «Начать общение» и введите номер.\n" +
	"4. Код для входа придёт в этот чат. Не сообщайте его никому.\n\n" +
	"Правила ArcherGram: " + tgRules

func (s *Service) tgNumbersText(ctx context.Context, tgId int64) (string, map[string]interface{}) {
	rows := s.tgNumbers(ctx, tgId)
	var b strings.Builder
	b.WriteString("<b>Мои номера</b>\n\n")
	hasFree := false
	if len(rows) == 0 {
		b.WriteString("У вас пока нет номера. Получите бесплатный номер или привяжите свой номер телефона.")
	}
	for _, r := range rows {
		kind := "номер телефона"
		switch {
		case r.Premium:
			kind = "коллекционный номер"
		case strings.HasPrefix(r.Number, freePrefix) && len(r.Number) == 10:
			kind = "бесплатный номер"
			hasFree = true
		}
		b.WriteString("<code>" + prettyNumber(r.Number) + "</code> — " + kind)
		if acc := s.numberAccount(ctx, r.Number); acc != "" {
			b.WriteString("\nаккаунт: " + html.EscapeString(acc))
		} else {
			b.WriteString("\nаккаунт ещё не создан")
		}
		b.WriteString("\n\n")
	}
	if len(rows) > 0 {
		b.WriteString("Введите номер в приложении ArcherGram — код для входа придёт сюда. Нажмите на номер, чтобы скопировать.")
	}
	kb := [][]map[string]interface{}{}
	if !hasFree {
		kb = append(kb, []map[string]interface{}{tgBtnCb("Получить бесплатный номер", "getfree", "dial")})
	}
	kb = append(kb, []map[string]interface{}{tgBtnCb("Привязать свой номер телефона", "linkphone", "phone")})
	kb = append(kb, []map[string]interface{}{tgBtnURL("Скачать для Android", tgDownload, "download", "primary")})
	kb = append(kb, []map[string]interface{}{tgBtnCb("Назад", "menu", "back")})
	return b.String(), tgKb(kb...)
}

const tgCollectText = "<b>Коллекционные номера</b>\n\n" +
	"Создайте номер +888 XXXX XXXX: пришлите 8 цифр после +888 одним сообщением, например <code>+888 0000 0001</code>.\n\n" +
	"Чтобы создать номер для другого человека, добавьте его Telegram ID через пробел: <code>+888 7777 7777 123456789</code> " +
	"(ID пользователя показывает, например, @userinfobot). Номер появится у него в «Мои номера».\n\n" +
	"В приложении такой номер показывается как «Анонимный номер»."

// the owner is waiting to send a collectible number
var tgWaitCollect sync.Map

func (s *Service) tgHandle(ctx context.Context, b *botAPI, u *tgUpdate) {
	send := func(chat int64, text string, markup interface{}, preview bool) {
		p := map[string]interface{}{"chat_id": chat, "text": text, "parse_mode": "HTML"}
		if preview {
			p["link_preview_options"] = tgPreview
		} else {
			p["link_preview_options"] = map[string]interface{}{"is_disabled": true}
		}
		if markup != nil {
			p["reply_markup"] = markup
		}
		if err := tgCall(ctx, b, "sendMessage", p); err != nil && strings.Contains(err.Error(), "icon_custom_emoji") {
			raw, _ := json.Marshal(markup) // no right to the custom emoji icons: the same buttons without them
			p["reply_markup"] = json.RawMessage(strings.ReplaceAll(string(raw), `"icon_custom_emoji_id"`, `"_icon"`))
			_ = tgCall(ctx, b, "sendMessage", p)
		}
	}
	edit := func(chat, msg int64, text string, markup interface{}, preview bool) {
		p := map[string]interface{}{"chat_id": chat, "message_id": msg, "text": text, "parse_mode": "HTML", "reply_markup": markup}
		if preview {
			p["link_preview_options"] = tgPreview
		} else {
			p["link_preview_options"] = map[string]interface{}{"is_disabled": true}
		}
		if err := tgCall(ctx, b, "editMessageText", p); err != nil && !strings.Contains(err.Error(), "not modified") {
			send(chat, text, markup, preview)
		}
	}
	owner := func(f *tgFrom) bool { return f != nil && f.Id == ownerTelegramId() }

	if m := u.Message; m != nil {
		if m.Chat.Type != "private" || m.From == nil {
			return
		}
		tgId := m.From.Id
		// the user's own phone, shared with the "Отправить мой номер" button
		if m.Contact != nil {
			remove := map[string]interface{}{"remove_keyboard": true}
			if m.Contact.UserId != tgId {
				send(m.Chat.Id, "Можно привязать только свой номер: нажмите кнопку «Отправить мой номер».", remove, false)
				return
			}
			n, err := s.tgLinkOwnPhone(ctx, tgId, m.Contact.Phone)
			if err != nil {
				send(m.Chat.Id, "Не удалось привязать номер: "+html.EscapeString(err.Error()), remove, false)
				return
			}
			send(m.Chat.Id, "Номер <code>"+prettyNumber(n)+"</code> привязан. Введите его в приложении ArcherGram — код для входа придёт сюда.", remove, false)
			text, kb := s.tgNumbersText(ctx, tgId)
			send(m.Chat.Id, text, kb, false)
			return
		}
		text := strings.TrimSpace(m.Text)
		cmd := strings.ToLower(strings.SplitN(text, " ", 2)[0])
		if owner(m.From) {
			if _, wait := tgWaitCollect.Load(tgId); wait && !strings.HasPrefix(cmd, "/") || strings.HasPrefix(cmd, "/newnumber") {
				tgWaitCollect.Delete(tgId)
				arg := strings.TrimSpace(strings.TrimPrefix(text, strings.SplitN(text, " ", 2)[0]))
				if !strings.HasPrefix(cmd, "/") {
					arg = text
				}
				parts := strings.Fields(arg)
				forTg := tgId
				if len(parts) > 1 {
					if v, err := strconv.ParseInt(parts[len(parts)-1], 10, 64); err == nil && len(parts[len(parts)-1]) >= 5 && !strings.HasPrefix(parts[len(parts)-1], "+") {
						forTg = v
						parts = parts[:len(parts)-1]
					}
				}
				n, err := s.tgCreateCollectible(ctx, strings.Join(parts, ""), forTg)
				if err != nil {
					send(m.Chat.Id, "Не удалось создать номер: "+html.EscapeString(err.Error()), tgKb([]map[string]interface{}{tgBtnCb("Попробовать ещё", "collect", "diamond")}, []map[string]interface{}{tgBtnCb("Назад", "menu", "back")}), false)
					return
				}
				who := "у вас в «Мои номера»"
				if forTg != tgId {
					who = fmt.Sprintf("у пользователя Telegram %d в «Мои номера»", forTg)
					_ = tgCall(ctx, b, "sendMessage", map[string]interface{}{"chat_id": forTg, "parse_mode": "HTML",
						"text": "Вам выдан коллекционный номер ArcherGram <code>" + prettyNumber(n) + "</code>. Введите его в приложении — код для входа придёт сюда."})
				}
				logx.WithContext(ctx).Infof("tgbot: collectible %s for tg %d", prettyNumber(n), forTg)
				send(m.Chat.Id, "Коллекционный номер <code>"+prettyNumber(n)+"</code> создан, он "+who+".",
					tgKb([]map[string]interface{}{tgBtnCb("Создать ещё", "collect", "diamond")}, []map[string]interface{}{tgBtnCb("Мои номера", "numbers", "dial"), tgBtnCb("Назад", "menu", "back")}), false)
				return
			}
		}
		switch {
		case strings.HasPrefix(cmd, "/numbers"):
			t, kb := s.tgNumbersText(ctx, tgId)
			send(m.Chat.Id, t, kb, false)
		case strings.HasPrefix(cmd, "/download") || strings.HasPrefix(cmd, "/version"):
			send(m.Chat.Id, s.tgVersionText(ctx), tgBack(), false)
		case strings.HasPrefix(cmd, "/ios") || strings.HasPrefix(cmd, "/iphone"):
			send(m.Chat.Id, tgIOSText, s.tgIOSKb(), false)
		case strings.HasPrefix(cmd, "/help") || strings.HasPrefix(cmd, "/login"):
			send(m.Chat.Id, tgLoginText, tgBack(), false)
		default:
			tgWaitCollect.Delete(tgId)
			send(m.Chat.Id, s.tgWelcome(), s.tgMenu(owner(m.From)), true)
		}
		return
	}
	if c := u.Callback; c != nil {
		_ = tgCall(ctx, b, "answerCallbackQuery", map[string]interface{}{"callback_query_id": c.Id})
		if c.Message == nil || c.From == nil {
			return
		}
		chat, msg, tgId := c.Message.Chat.Id, c.Message.MessageId, c.From.Id
		switch c.Data {
		case "version":
			edit(chat, msg, s.tgVersionText(ctx), tgBack(), false)
		case "login":
			edit(chat, msg, tgLoginText, tgBack(), false)
		case "ios":
			edit(chat, msg, tgIOSText, s.tgIOSKb(), false)
		case "systems":
			edit(chat, msg, tgSystemsText, s.tgSystemsKb(), false)
		case "numbers":
			t, kb := s.tgNumbersText(ctx, tgId)
			edit(chat, msg, t, kb, false)
		case "getfree":
			n, fresh := s.tgIssueFree(ctx, tgId)
			if n == "" {
				send(chat, "Не удалось выдать номер, попробуйте позже.", nil, false)
				return
			}
			if fresh {
				send(chat, "Ваш номер ArcherGram: <code>"+prettyNumber(n)+"</code>\n\nВведите его в приложении — код для входа придёт сюда.", nil, false)
			}
			t, kb := s.tgNumbersText(ctx, tgId)
			edit(chat, msg, t, kb, false)
		case "linkphone":
			send(chat, "Нажмите кнопку ниже, чтобы отправить свой номер телефона. Номер будет использоваться только для входа в ArcherGram.",
				map[string]interface{}{"keyboard": [][]map[string]interface{}{{{"text": "Отправить мой номер", "request_contact": true}}},
					"resize_keyboard": true, "one_time_keyboard": true}, false)
		case "collect":
			if !owner(c.From) {
				return
			}
			tgWaitCollect.Store(tgId, true)
			edit(chat, msg, tgCollectText, tgBack(), false)
		default:
			tgWaitCollect.Delete(tgId)
			edit(chat, msg, s.tgWelcome(), s.tgMenu(owner(c.From)), true)
		}
	}
}

func (s *Service) startTelegramBot() {
	b := newBotAPI()
	if b == nil {
		logx.Infof("tgbot: ARCHER_BOT_TOKEN not set, @ArcherGrambot is off")
		return
	}
	go func() {
		time.Sleep(20 * time.Second)
		ctx := context.Background()
		_ = tgCall(ctx, b, "setMyCommands", map[string]interface{}{"commands": []map[string]string{
			{"command": "start", "description": "Меню"},
			{"command": "numbers", "description": "Мои номера"},
			{"command": "download", "description": "Скачать ArcherGram"},
			{"command": "ios", "description": "ArcherGram для iPhone"},
			{"command": "help", "description": "Как войти"},
		}})
		_ = tgCall(ctx, b, "setMyDescription", map[string]string{"description": "ArcherGram — быстрый и безопасный мессенджер. Здесь выдаются номера для входа и приходят коды, здесь же можно скачать приложение."})
		offset, _ := strconv.ParseInt(s.kvGet(ctx, "tgbot_offset", "0"), 10, 64)
		for {
			var ups []tgUpdate
			err := b.call(ctx, "getUpdates", map[string]interface{}{"offset": offset, "timeout": 50, "allowed_updates": []string{"message", "callback_query"}}, &ups)
			if err != nil {
				logx.Infof("tgbot: %v", err)
				time.Sleep(5 * time.Second)
				continue
			}
			for i := range ups {
				offset = ups[i].UpdateId + 1
				func() {
					defer func() {
						if e := recover(); e != nil {
							logx.Errorf("tgbot: %v", e)
						}
					}()
					s.tgHandle(ctx, b, &ups[i])
				}()
			}
			if len(ups) > 0 {
				s.kvSet(ctx, "tgbot_offset", strconv.FormatInt(offset, 10))
			}
		}
	}()
}

// tgCall - a Bot API call whose result is not needed
func tgCall(ctx context.Context, b *botAPI, method string, p interface{}) error {
	var r json.RawMessage
	return b.call(ctx, method, p, &r)
}
