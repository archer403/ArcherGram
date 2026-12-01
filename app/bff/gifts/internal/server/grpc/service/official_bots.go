package service

// Official ArcherGram bots and the official channel, as in Telegram:
//   @SpamBot     - "Good news, no limits are applied to your account" / the freeze status with an appeal;
//   @VerifyBot   - a request for the verification badge (personal account, bot, channel, company); the owners get the
//                  request with "Approve" / "Reject" buttons, approval sets the badge;
//   @PremiumBot  - ArcherGram Premium for Stars (1 / 3 / 12 months);
//   @ArcherGram  - the official verified channel with news (owned by the founder).

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/teamgram/proto/mtproto"
	userpb "github.com/teamgram/teamgram-server/app/service/biz/user/user"
	"github.com/zeromicro/go-zero/core/logx"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// ---------------------------------------------------------------- a tiny server-side bot runner

type officialBot struct {
	s        *Service
	username string
	name     string
	about    string
	id       int64
	lastId   int64
	commands [][2]string // the "Menu" button of the chat, like the bots of Telegram
	handle   func(ctx context.Context, b *officialBot, uid int64, text string, m *mtproto.Message)
	callback func(ctx context.Context, b *officialBot, uid int64, msgId int32, data string) (string, bool)
}

func (b *officialBot) ensure(ctx context.Context) bool {
	var u struct {
		Id int64 `db:"peer_id"`
	}
	if err := b.s.db().QueryRowPartial(ctx, &u, "select peer_id from username where username = ? and deleted = 0 limit 1", b.username); err == nil && u.Id != 0 {
		b.id = u.Id
		return true
	}
	id, _, err := b.s.createBotUser(ctx, 0, b.name, b.username, b.about, true)
	if err != nil {
		logx.Errorf("%s: create: %v", b.username, err)
		return false
	}
	_, _ = b.s.db().Exec(ctx, "update users set about = ?, verified = 1 where id = ?", b.about, id)
	b.s.flushUser(ctx, id)
	b.id = id
	return true
}

func (b *officialBot) run() {
	time.Sleep(25 * time.Second)
	ctx := context.Background()
	for !b.ensure(ctx) {
		time.Sleep(time.Minute)
	}
	if len(b.commands) > 0 {
		_, _ = b.s.db().Exec(ctx, "delete from bot_commands where bot_id = ?", b.id)
		for _, c := range b.commands {
			_, _ = b.s.db().Exec(ctx, "insert into bot_commands(bot_id, command, description) values (?, ?, ?)", b.id, c[0], c[1])
		}
		b.s.flushUser(ctx, b.id)
	}
	if b.callback != nil {
		registerBotCallbacks(b.id, func(ctx context.Context, uid int64, msgId int32, data string) (string, bool) {
			return b.callback(ctx, b, uid, msgId, data)
		})
	}
	b.lastId = b.s.botCursor(ctx, b.id)
	for {
		var rows []struct {
			Id     int64  `db:"id"`
			Sender int64  `db:"sender_user_id"`
			Data   string `db:"message_data"`
		}
		_ = b.s.db().QueryRowsPartial(ctx, &rows, "select id, sender_user_id, message_data from messages where user_id = ? and id > ? and sender_user_id <> ? and peer_type = ? order by id limit 50",
			b.id, b.lastId, b.id, mtproto.PEER_USER)
		for _, r := range rows {
			b.lastId = r.Id
			func() {
				defer func() {
					if e := recover(); e != nil {
						logx.Errorf("%s: %v", b.username, e)
					}
				}()
				m := &mtproto.Message{}
				_ = json.Unmarshal([]byte(r.Data), m)
				b.handle(ctx, b, r.Sender, strings.TrimSpace(m.GetMessage()), m)
			}()
		}
		if len(rows) > 0 {
			b.s.saveBotCursor(ctx, b.id, b.lastId)
		}
		time.Sleep(time.Second)
	}
}

func (b *officialBot) send(ctx context.Context, to int64, text string, rows [][]kbBtn) {
	var mk *mtproto.ReplyMarkup
	if len(rows) > 0 {
		mk = inlineMarkup(rows)
	}
	b.s.botSend(ctx, b.id, to, text, nil, mk)
}

func (s *Service) startOfficialBots() {
	go func() {
		time.Sleep(15 * time.Second)
		s.officialInit()
	}()
	go (&officialBot{s: s, username: "SpamBot", name: "Spam Info Bot",
		commands: [][2]string{{"start", "Проверить ограничения аккаунта"}, {"appeal", "Подать апелляцию"}, {"rules", "Правила ArcherGram"}},
		about: "Проверка ограничений аккаунта и апелляции ArcherGram.", handle: spamHandle, callback: spamCallback}).run()
	go (&officialBot{s: s, username: "VerifyBot", name: "Verification",
		commands: [][2]string{{"start", "Подать заявку на значок"}, {"rules", "Правила ArcherGram"}},
		about: "Заявка на значок верификации ArcherGram для аккаунта, бота или канала.", handle: verifyHandle, callback: verifyCallback}).run()
	go (&officialBot{s: s, username: "PremiumBot", name: "ArcherGram Premium",
		commands: [][2]string{{"start", "Купить ArcherGram Premium"}},
		about: "Подписка ArcherGram Premium за звёзды.", handle: premiumHandle, callback: premiumCallback}).run()
	go s.officialChannel()
}

func (s *Service) officialInit() {
	ctx := context.Background()
	_, _ = s.db().Exec(ctx, `create table if not exists archer_verify_requests(id bigint not null auto_increment primary key, user_id bigint not null,
		kind varchar(16) not null, target varchar(128) not null default '', reason text not null, status varchar(16) not null default 'draft',
		created int not null, decided int not null default 0, key(user_id)) default charset=utf8mb4`)
	_, _ = s.db().Exec(ctx, "alter table archer_channels add column verified tinyint not null default 0")
}

// per-user "waiting for text" state of the bots
var botWait = struct {
	sync.Mutex
	m map[string]string
}{m: map[string]string{}}

func setWait(bot string, uid int64, v string) {
	botWait.Lock()
	defer botWait.Unlock()
	k := bot + ":" + strconv.FormatInt(uid, 10)
	if v == "" {
		delete(botWait.m, k)
	} else {
		botWait.m[k] = v
	}
}

func getWait(bot string, uid int64) string {
	botWait.Lock()
	defer botWait.Unlock()
	return botWait.m[bot+":"+strconv.FormatInt(uid, 10)]
}

// ---------------------------------------------------------------- @SpamBot

func (s *Service) frozenUntil(ctx context.Context, uid int64) int64 {
	var f struct {
		Until int64 `db:"until_date"`
	}
	if err := s.db().QueryRowPartial(ctx, &f, "select until_date from archer_frozen where user_id = ? and until_date > unix_timestamp() limit 1", uid); err != nil {
		return 0
	}
	return f.Until
}

func spamHandle(ctx context.Context, b *officialBot, uid int64, text string, m *mtproto.Message) {
	if spamDialog(ctx, b, uid, strings.TrimSpace(text)) {
		return
	}
	switch strings.ToLower(strings.SplitN(strings.TrimSpace(text), "@", 2)[0]) {
	case "/rules":
		b.send(ctx, uid, "Правила ArcherGram: "+rulesURL+"\n\nЗа первое нарушение — предупреждение, за повторное в течение 30 дней — заморозка аккаунта.", nil)
		return
	case "/appeal":
		if b.s.frozenUntil(ctx, uid) == 0 {
			b.send(ctx, uid, "На ваш аккаунт не наложено ограничений — подавать апелляцию не нужно.", nil)
			return
		}
		setWait("spam", uid, "appeal")
		b.send(ctx, uid, "Опишите одним сообщением, почему вы считаете, что ограничение наложено по ошибке.", nil)
		return
	}
	if getWait("spam", uid) == "appeal" && text != "" && !strings.HasPrefix(text, "/") {
		setWait("spam", uid, "")
		var ph struct {
			P string `db:"phone"`
		}
		_ = b.s.db().QueryRowPartial(ctx, &ph, "select phone from users where id = ? limit 1", uid)
		// the same table as the appeals of the admin panel
		if _, err := b.s.db().Exec(ctx, "insert into archer_appeals(phone, user_id, text, contact, status, created) values (?, ?, ?, '', 'new', ?)", ph.P, uid, text, time.Now().Unix()); err != nil {
			logx.Errorf("spambot appeal: %v", err)
		}
		var u struct {
			Name string `db:"first_name"`
		}
		_ = b.s.db().QueryRowPartial(ctx, &u, "select first_name from users where id = ? limit 1", uid)
		for _, o := range b.s.ownerIds(ctx) {
			b.send(ctx, o, fmt.Sprintf("Апелляция от %s (ID %d):\n%s", u.Name, uid, text),
				[][]kbBtn{{cb("Разморозить", fmt.Sprintf("unfreeze:%d", uid)).with("success", iconOk), cb("Отклонить", fmt.Sprintf("deny:%d", uid)).with("danger", iconCross)}})
		}
		b.send(ctx, uid, "Спасибо! Ваша апелляция отправлена модераторам ArcherGram. Мы сообщим о решении здесь.", nil)
		return
	}
	if until := b.s.frozenUntil(ctx, uid); until > 0 {
		when := "бессрочно"
		if until < frozenForever {
			when = "до " + time.Unix(until, 0).In(time.FixedZone("MSK", 3*3600)).Format("02.01.2006 15:04")
		}
		b.send(ctx, uid, "К сожалению, ваш аккаунт заморожен за нарушение условий использования ArcherGram.\n\n"+
			"Пока аккаунт заморожен, он работает только для чтения: вы можете читать сообщения, но не можете писать в чаты, "+
			"вступать в группы и каналы, менять профиль.\n\n"+
			"Подайте апелляцию "+when+". Если до этого срока аккаунт не разморозят, он будет удалён.",
			[][]kbBtn{{cb("Подать апелляцию", "appeal").with("primary", 0)}})
		return
	}
	var ban struct {
		R string `db:"reason"`
	}
	if err := b.s.db().QueryRowPartial(ctx, &ban, "select reason from archer_bans where user_id = ? limit 1", uid); err == nil {
		b.send(ctx, uid, "Ваш аккаунт заблокирован: "+ban.R, [][]kbBtn{{cb("Подать апелляцию", "appeal").with("primary", 0)}})
		return
	}
	b.s.botSend(ctx, b.id, uid, "Ваш аккаунт свободен от каких-либо ограничений.", nil,
		replyKeyboard([]string{spamOk}, []string{spamCantWrite}))
}

const (
	spamOk        = "Хорошо, спасибо"
	spamCantWrite = "Но я не могу писать неконтактам"
	spamYes       = "Да"
	spamNo        = "Нет"
)

// spamDialog - the answers of the keyboard of @SpamBot, like the original
func spamDialog(ctx context.Context, b *officialBot, uid int64, text string) bool {
	switch text {
	case spamOk:
		b.s.botSend(ctx, b.id, uid, "Рады помочь! Если что-то случится, напишите /start.", nil, replyKeyboard())
	case spamCantWrite:
		setWait("spam", uid, "lifted?")
		b.s.botSend(ctx, b.id, uid, "С Вашего аккаунта недавно снимали ограничения?", nil, replyKeyboard([]string{spamYes, spamNo}))
	case spamYes:
		if getWait("spam", uid) != "lifted?" {
			return false
		}
		setWait("spam", uid, "")
		b.s.botSend(ctx, b.id, uid, "Такое возможно в течение суток после снятия ограничений. Пожалуйста, попробуйте завтра.\n\n"+
			"Причиной также могло стать большое количество однотипных действий, выполненных одновременно — в этом случае временные ограничения "+
			"будут вскоре сняты автоматически. Попробуйте позже или оформите подписку ArcherGram Premium (@PremiumBot): с ней у аккаунта меньше ограничений.", nil, replyKeyboard())
	case spamNo:
		if getWait("spam", uid) != "lifted?" {
			return false
		}
		setWait("spam", uid, "appeal")
		b.s.botSend(ctx, b.id, uid, "Понятно. Опишите одним сообщением, кому и что вы пытаетесь написать и что при этом происходит — "+
			"модераторы ArcherGram проверят Ваш аккаунт и ответят здесь.", nil, replyKeyboard())
	default:
		return false
	}
	return true
}

func spamCallback(ctx context.Context, b *officialBot, uid int64, msgId int32, data string) (string, bool) {
	switch {
	case data == "appeal":
		setWait("spam", uid, "appeal")
		b.send(ctx, uid, "Опишите одним сообщением, почему вы считаете, что ограничение наложено по ошибке.", nil)
		return "", false
	case strings.HasPrefix(data, "unfreeze:") || strings.HasPrefix(data, "deny:"):
		if !b.s.isOwner(ctx, uid) {
			return "Только для администраторов", true
		}
		target, _ := strconv.ParseInt(data[strings.Index(data, ":")+1:], 10, 64)
		if strings.HasPrefix(data, "unfreeze:") {
			_ = b.s.freezeUser(ctx, target, false, 0)
			_ = b.s.unbanUser(ctx, target)
			b.send(ctx, target, "Апелляция одобрена: ограничения с вашего аккаунта сняты.", nil)
			return "Аккаунт разморожен", false
		}
		b.send(ctx, target, "Апелляция рассмотрена: ограничения оставлены без изменений.", nil)
		return "Апелляция отклонена", false
	}
	return "", false
}

func (s *Service) ownerIds(ctx context.Context) []int64 {
	var rows []struct {
		Id int64 `db:"id"`
	}
	_ = s.db().QueryRowsPartial(ctx, &rows, ownerSQL)
	out := make([]int64, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.Id)
	}
	return out
}

// ---------------------------------------------------------------- @VerifyBot

var verifyKinds = map[string]string{"user": "Личный аккаунт", "bot": "Бот", "channel": "Канал", "company": "Компания / бренд"}

func verifyHandle(ctx context.Context, b *officialBot, uid int64, text string, m *mtproto.Message) {
	w := getWait("verify", uid)
	if strings.HasPrefix(text, "/start") || w == "" {
		setWait("verify", uid, "")
		b.send(ctx, uid, "Здравствуйте! Здесь можно подать заявку на значок верификации ArcherGram.\n\n"+
			"Значок получают известные люди, официальные каналы, боты и компании, чтобы пользователи могли отличить их от подделок.\n\nЧто нужно верифицировать?",
			[][]kbBtn{{cb("Личный аккаунт", "k:user"), cb("Канал", "k:channel")}, {cb("Бот", "k:bot"), cb("Компания / бренд", "k:company")}})
		return
	}
	parts := strings.SplitN(w, ":", 3) // target:<kind> | reason:<kind>:<target>
	switch parts[0] {
	case "target":
		t := strings.TrimPrefix(strings.TrimSpace(text), "https://t.me/")
		if !strings.HasPrefix(t, "@") {
			t = "@" + t
		}
		setWait("verify", uid, "reason:"+parts[1]+":"+t)
		b.send(ctx, uid, "Почему "+t+" нужен значок? Укажите, кто вы, ссылки на официальные сайты и соцсети — одним сообщением.", nil)
	case "reason":
		if len(parts) < 3 {
			setWait("verify", uid, "")
			return
		}
		setWait("verify", uid, "")
		res, err := b.s.db().Exec(ctx, "insert into archer_verify_requests(user_id, kind, target, reason, status, created) values (?, ?, ?, ?, 'pending', ?)",
			uid, parts[1], parts[2], text, time.Now().Unix())
		if err != nil {
			b.send(ctx, uid, "Не получилось сохранить заявку, попробуйте позже.", nil)
			return
		}
		id, _ := res.LastInsertId()
		var u struct {
			Name string `db:"first_name"`
		}
		_ = b.s.db().QueryRowPartial(ctx, &u, "select first_name from users where id = ? limit 1", uid)
		for _, o := range b.s.ownerIds(ctx) {
			b.send(ctx, o, fmt.Sprintf("Заявка на верификацию №%d\nОт: %s (ID %d)\nТип: %s\nЧто: %s\n\n%s", id, u.Name, uid, verifyKinds[parts[1]], parts[2], text),
				[][]kbBtn{{cb("Выдать значок", fmt.Sprintf("ok:%d", id)).with("success", iconOk), cb("Отклонить", fmt.Sprintf("no:%d", id)).with("danger", iconCross)}})
		}
		b.send(ctx, uid, fmt.Sprintf("Заявка №%d отправлена. Обычно рассмотрение занимает до нескольких дней — ответ придёт сюда.", id), nil)
	}
}

func verifyCallback(ctx context.Context, b *officialBot, uid int64, msgId int32, data string) (string, bool) {
	if strings.HasPrefix(data, "k:") {
		kind := data[2:]
		if kind == "user" {
			setWait("verify", uid, "reason:user:"+fmt.Sprintf("ID %d", uid))
			b.send(ctx, uid, "Почему вашему аккаунту нужен значок? Укажите, кто вы, и ссылки на официальные страницы — одним сообщением.", nil)
		} else {
			setWait("verify", uid, "target:"+kind)
			b.send(ctx, uid, "Пришлите @username "+map[string]string{"bot": "бота", "channel": "канала", "company": "аккаунта или канала компании"}[kind]+".", nil)
		}
		return "", false
	}
	if !strings.HasPrefix(data, "ok:") && !strings.HasPrefix(data, "no:") {
		return "", false
	}
	if !b.s.isOwner(ctx, uid) {
		return "Только для администраторов", true
	}
	id, _ := strconv.ParseInt(data[3:], 10, 64)
	var r struct {
		User   int64  `db:"user_id"`
		Kind   string `db:"kind"`
		Target string `db:"target"`
		Status string `db:"status"`
	}
	if err := b.s.db().QueryRowPartial(ctx, &r, "select user_id, kind, target, status from archer_verify_requests where id = ? limit 1", id); err != nil {
		return "Заявка не найдена", true
	}
	if r.Status != "pending" {
		return "Заявка уже рассмотрена", false
	}
	if strings.HasPrefix(data, "no:") {
		_, _ = b.s.db().Exec(ctx, "update archer_verify_requests set status = 'rejected', decided = ? where id = ?", time.Now().Unix(), id)
		b.send(ctx, r.User, fmt.Sprintf("Заявка №%d на верификацию отклонена. Вы можете подать новую позже.", id), nil)
		return "Отклонено", false
	}
	// the target: the user himself, or @username of a user / bot / channel
	ok := false
	if r.Kind == "user" {
		ok = b.s.setVerified(ctx, mtproto.PEER_USER, r.User)
	} else {
		var p struct {
			T  int32 `db:"peer_type"`
			Id int64 `db:"peer_id"`
		}
		if err := b.s.db().QueryRowPartial(ctx, &p, "select peer_type, peer_id from username where username = ? and deleted = 0 limit 1", strings.TrimPrefix(r.Target, "@")); err == nil {
			ok = b.s.setVerified(ctx, p.T, p.Id)
		}
	}
	if !ok {
		return "Не нашёл " + r.Target, true
	}
	_, _ = b.s.db().Exec(ctx, "update archer_verify_requests set status = 'approved', decided = ? where id = ?", time.Now().Unix(), id)
	b.send(ctx, r.User, fmt.Sprintf("Поздравляем! Заявка №%d одобрена: %s получил значок верификации.", id, r.Target), nil)
	return "Значок выдан", false
}

// setVerified - the verification badge for a user / bot (users.verified) or a channel (archer_channels.verified)
func (s *Service) setVerified(ctx context.Context, peerType int32, id int64) bool {
	if peerType == mtproto.PEER_CHANNEL {
		res, err := s.db().Exec(ctx, "update archer_channels set verified = 1 where id = ?", id)
		n, _ := res.RowsAffected()
		return err == nil && n > 0
	}
	if _, err := s.svcCtx.Dao.UserClient.UserUpdateVerified(ctx, &userpb.TLUserUpdateVerified{UserId: id, Verified: mtproto.BoolTrue}); err != nil {
		return false
	}
	s.flushUser(ctx, id)
	return true
}

func (s *Service) channelVerified(ctx context.Context, id int64) bool {
	var v struct {
		V int32 `db:"verified"`
	}
	return s.db().QueryRowPartial(ctx, &v, "select verified from archer_channels where id = ? limit 1", id) == nil && v.V != 0
}

// ---------------------------------------------------------------- @PremiumBot

var premiumPlans = []struct {
	Months int32
	Stars  int64
	Title  string
}{{1, 250, "1 месяц"}, {3, 650, "3 месяца"}, {12, 2000, "12 месяцев"}}

// premiumFree - false: @PremiumBot sells Premium only for Stars, to everyone (the owner too)
const premiumFree = false

func premiumHandle(ctx context.Context, b *officialBot, uid int64, text string, m *mtproto.Message) {
	rows := [][]kbBtn{}
	for i, p := range premiumPlans {
		rows = append(rows, []kbBtn{cb(fmt.Sprintf("%s — %d ⭐️", p.Title, p.Stars), fmt.Sprintf("buy:%d", i)).with("primary", 0)})
	}
	b.send(ctx, uid, "ArcherGram Premium — больше возможностей:\n\n"+
		"• статус-эмодзи и анимированные аватары\n• больше папок, закреплённых чатов и каналов\n• загрузка файлов до 4 ГБ и быстрее\n"+
		"• голосовые в текст, реакции и стикеры Premium\n• значок Premium рядом с именем\n\nВыберите срок подписки (оплата звёздами ArcherGram):", rows)
}

func premiumCallback(ctx context.Context, b *officialBot, uid int64, msgId int32, data string) (string, bool) {
	if !strings.HasPrefix(data, "buy:") {
		return "", false
	}
	i, _ := strconv.Atoi(data[4:])
	if i < 0 || i >= len(premiumPlans) {
		return "", false
	}
	p := premiumPlans[i]
	// only for Stars, for everyone (premiumFree = false)
	owner := premiumFree
	if !owner {
		res, err := b.s.db().Exec(ctx, "update archer_stars_balance set balance = balance - ? where user_id = ? and balance >= ?", p.Stars, uid, p.Stars)
		if err != nil {
			return "Ошибка, попробуйте позже", true
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fmt.Sprintf("Недостаточно звёзд: нужно %d ⭐️. Пополните баланс в Настройки → Звёзды.", p.Stars), true
		}
		b.s.logTx(ctx, uid, b.id, -p.Stars, false, "premium", "ArcherGram Premium, "+p.Title, 0)
	}
	if _, err := b.s.svcCtx.Dao.UserClient.UserUpdatePremium(ctx, &userpb.TLUserUpdatePremium{UserId: uid, Premium: mtproto.BoolTrue, Months: wrapperspb.Int32(p.Months)}); err != nil {
		if !owner {
			_, _ = b.s.db().Exec(ctx, "update archer_stars_balance set balance = balance + ? where user_id = ?", p.Stars, uid)
		}
		return "Не удалось оформить подписку", true
	}
	b.s.flushUser(ctx, uid)
	b.send(ctx, uid, "Готово! ArcherGram Premium оформлен на "+p.Title+". Перезапустите приложение, если значок не появился сразу.", nil)
	return "Premium оформлен", false
}

// ---------------------------------------------------------------- the official channel @ArcherGram

func (s *Service) officialChannel() {
	time.Sleep(40 * time.Second)
	ctx := context.Background()
	s.channelsInit()
	var c struct {
		Id int64 `db:"peer_id"`
	}
	if err := s.db().QueryRowPartial(ctx, &c, "select peer_id from username where username = 'ArcherGram' and deleted = 0 limit 1"); err == nil && c.Id != 0 {
		return
	}
	owners := s.ownerIds(ctx)
	if len(owners) == 0 {
		return
	}
	creator := owners[0]
	var next struct {
		Id int64 `db:"n"`
	}
	_ = s.db().QueryRowPartial(ctx, &next, "select greatest(coalesce(max(id), 0) + 1, 1000000001) n from archer_channels")
	now := time.Now().Unix()
	if _, err := s.db().Exec(ctx, "insert into archer_channels(id, access_hash, creator, title, about, username, photo, broadcast, megagroup, date, members, verified) values (?, ?, ?, ?, ?, 'ArcherGram', '', 1, 0, ?, 1, 1)",
		next.Id, rand.Int63(), creator, "ArcherGram", "Официальный канал ArcherGram: новости, обновления и новые функции.", now); err != nil {
		logx.Errorf("official channel: %v", err)
		return
	}
	_, _ = s.db().Exec(ctx, "insert into archer_channel_members(channel_id, user_id, role, date) values (?, ?, 'creator', ?)", next.Id, creator, now)
	_, _ = s.db().Exec(ctx, "insert into username(username, peer_type, peer_id, editable, active, order2) values ('ArcherGram', ?, ?, 1, 1, 0)", mtproto.PEER_CHANNEL, next.Id)
	if ch := s.loadChannel(ctx, next.Id); ch != nil {
		msg := &mtproto.Message{Message: "Добро пожаловать в официальный канал ArcherGram! Здесь — новости, обновления приложения и новые функции.", Entities: []*mtproto.MessageEntity{}}
		_, _ = s.channelPost(ctx, next.Id, creator, msg, rand.Int63())
	}
	logx.Infof("official channel @ArcherGram created (%d)", next.Id)
}
