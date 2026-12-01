package service

// The automatic moderation of @SpamBot (Spam Info Bot), by the rules at archergram.com/rules/:
// every new message is checked against the rules; the first violation brings a warning from @SpamBot,
// a new violation within 30 days (after the warning was read for at least 5 minutes) freezes the account
// like Telegram (read-only, 30 days to appeal, then deletion). Owners, bots and support are never checked.
// The phone learns about a freeze at once: updateConfig makes the app reload help.getAppConfig (freeze_*).

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/teamgram/proto/mtproto"
	syncpb "github.com/teamgram/teamgram-server/app/messenger/sync/sync"
	"github.com/zeromicro/go-zero/core/logx"
)

const rulesURL = "https://www.archergram.com/rules/"

type modRule struct {
	Code, Title string
}

var (
	ruleSpam    = modRule{"1.1", "Спам: одинаковые или незапрошенные сообщения многим людям"}
	ruleFlood   = modRule{"1.2", "Флуд ссылками"}
	ruleScam    = modRule{"2.1", "Мошенничество: просьба сообщить код входа, пароль или данные карты"}
	ruleGiveaway = modRule{"2.2", "Мошенничество: фальшивые раздачи звёзд, Premium и подарков"}
	ruleDrugs   = modRule{"3.1", "Продажа запрещённых веществ"}
)

var (
	reAskCode  = regexp.MustCompile(`(?i)(скинь|скиньте|отправь|отправьте|пришли|пришлите|продиктуй|продиктуйте|назови|назовите|напиши|напишите|скажи|скажите|дай|дайте)[^.!?\n]{0,40}(код|пароль|cvv|cvc|смс|sms|номер карты)`)
	reGiveaway = regexp.MustCompile(`(?i)(бесплатн\S*|халяв\S*|раздач\S*|free)[^\n]{0,60}(звёзд|звезд|stars|premium|премиум|подар|gram|грам)[^\n]{0,200}(https?://|t\.me/)`)
	reDrugs    = regexp.MustCompile(`(?i)(закладк|мефедрон|\bмеф\b|гашиш|кокаин|амфетамин|a-?pvp|\bсоль\b[^\n]{0,15}(альфа|кристалл))`)
	reSell     = regexp.MustCompile(`(?i)(продам|продаю|купить|в наличии|прайс|опт|доставка|магазин)`)
	reLink     = regexp.MustCompile(`(?i)(https?://|t\.me/|www\.)`)
)

func (s *Service) automodInit() {
	ctx := context.Background()
	_, _ = s.db().Exec(ctx, `create table if not exists archer_mod_strikes(id bigint auto_increment primary key, user_id bigint not null,
		rule varchar(8) not null, detail varchar(255) not null, action varchar(16) not null, created int not null, key(user_id, created)) default charset=utf8mb4`)
	go s.automodLoop()
}

// pushConfig - the app reloads help.getAppConfig now (the freeze banner appears or disappears at once)
func (s *Service) pushConfig(ctx context.Context, uid int64) {
	if s.svcCtx.Dao.SyncClient == nil {
		return
	}
	_, _ = s.svcCtx.Dao.SyncClient.SyncPushUpdates(ctx, &syncpb.TLSyncPushUpdates{
		UserId:  uid,
		Updates: mtproto.MakeUpdatesByUpdates(mtproto.MakeTLUpdateConfig(&mtproto.Update{}).To_Update()),
	})
}

func (s *Service) spamBotId(ctx context.Context) int64 {
	var u struct {
		Id int64 `db:"peer_id"`
	}
	_ = s.db().QueryRowPartial(ctx, &u, "select peer_id from username where username = 'SpamBot' and deleted = 0 limit 1")
	return u.Id
}

func (s *Service) automodExempt(ctx context.Context, uid int64) bool {
	var u struct {
		Type    int32 `db:"user_type"`
		Support bool  `db:"support"`
		Deleted bool  `db:"deleted"`
	}
	if err := s.db().QueryRowPartial(ctx, &u, "select user_type, support, deleted from users where id = ? limit 1", uid); err != nil {
		return true
	}
	return u.Type != 2 || u.Support || u.Deleted || uid == 777000 || s.isOwner(ctx, uid)
}

type modMsg struct {
	Id       int64  `db:"id"`
	User     int64  `db:"user_id"`
	PeerType int32  `db:"peer_type"`
	Peer     int64  `db:"peer_id"`
	Text     string `db:"message"`
	Date     int64  `db:"date2"`
}

func (s *Service) automodLoop() {
	time.Sleep(40 * time.Second)
	ctx := context.Background()
	last, _ := strconv.ParseInt(s.kvGet(ctx, "automod_last", "0"), 10, 64)
	if last == 0 { // start from now: old messages are not judged by new rules
		var m struct {
			Id int64 `db:"id"`
		}
		_ = s.db().QueryRowPartial(ctx, &m, "select coalesce(max(id), 0) id from messages")
		last = m.Id
		s.kvSet(ctx, "automod_last", strconv.FormatInt(last, 10))
	}
	for {
		var rows []modMsg
		_ = s.db().QueryRowsPartial(ctx, &rows, `select id, user_id, peer_type, peer_id, message, date2 from messages
			where id > ? and user_id = sender_user_id and deleted = 0 order by id limit 500`, last)
		exempt := map[int64]bool{}
		for _, m := range rows {
			last = m.Id
			ex, ok := exempt[m.User]
			if !ok {
				ex = s.automodExempt(ctx, m.User)
				exempt[m.User] = ex
			}
			if ex || strings.TrimSpace(m.Text) == "" {
				continue
			}
			func() {
				defer func() {
					if e := recover(); e != nil {
						logx.Errorf("automod: %v", e)
					}
				}()
				if r, detail := s.automodCheck(ctx, &m); r != nil {
					s.strike(ctx, m.User, *r, detail)
				}
			}()
		}
		if len(rows) > 0 {
			s.kvSet(ctx, "automod_last", strconv.FormatInt(last, 10))
		}
		time.Sleep(5 * time.Second)
	}
}

func (s *Service) automodCheck(ctx context.Context, m *modMsg) (*modRule, string) {
	text := m.Text
	// a private message to a bot (e.g. a test of @SpamBot itself) is not judged
	if m.PeerType == mtproto.PEER_USER {
		var p struct {
			T int32 `db:"user_type"`
		}
		if s.db().QueryRowPartial(ctx, &p, "select user_type from users where id = ? limit 1", m.Peer) == nil && p.T != 2 {
			return nil, ""
		}
	}
	if reAskCode.MatchString(text) {
		return &ruleScam, "сообщение с просьбой прислать код или пароль"
	}
	if reGiveaway.MatchString(text) {
		return &ruleGiveaway, "ссылка на «бесплатные» звёзды, Premium или подарки"
	}
	if reDrugs.MatchString(text) && reSell.MatchString(text) {
		return &ruleDrugs, "предложение купить запрещённые вещества"
	}
	// the same text to many chats in 30 minutes
	if len([]rune(text)) >= 10 {
		var c struct {
			N int64 `db:"n"`
		}
		_ = s.db().QueryRowPartial(ctx, &c, `select count(distinct peer_type, peer_id) n from messages
			where user_id = ? and sender_user_id = ? and message = ? and date2 > ? and deleted = 0`, m.User, m.User, text, m.Date-1800)
		if c.N >= 8 {
			return &ruleSpam, fmt.Sprintf("одинаковое сообщение в %d чатов за 30 минут", c.N)
		}
	}
	// private messages to many people who never wrote back, in an hour
	if m.PeerType == mtproto.PEER_USER {
		var c struct {
			N int64 `db:"n"`
		}
		_ = s.db().QueryRowPartial(ctx, &c, `select count(distinct o.peer_id) n from messages o
			where o.user_id = ? and o.sender_user_id = ? and o.peer_type = 2 and o.date2 > ? and o.deleted = 0
			and not exists (select 1 from messages r where r.user_id = ? and r.peer_type = 2 and r.peer_id = o.peer_id and r.sender_user_id = o.peer_id)`,
			m.User, m.User, m.Date-3600, m.User)
		if c.N >= 25 {
			return &ruleSpam, fmt.Sprintf("личные сообщения %d людям, которые вам не писали, за час", c.N)
		}
	}
	// links: 15 messages with links in 10 minutes
	if reLink.MatchString(text) {
		var c struct {
			N int64 `db:"n"`
		}
		_ = s.db().QueryRowPartial(ctx, &c, `select count(*) n from messages where user_id = ? and sender_user_id = ? and date2 > ? and deleted = 0
			and (message like '%http%' or message like '%t.me/%' or message like '%www.%')`, m.User, m.User, m.Date-600)
		if c.N >= 15 {
			return &ruleFlood, fmt.Sprintf("%d сообщений со ссылками за 10 минут", c.N)
		}
	}
	return nil, ""
}

// strike - the first violation: a warning; a new one within 30 days (5+ minutes after the warning): the freeze
func (s *Service) strike(ctx context.Context, uid int64, r modRule, detail string) {
	now := time.Now().Unix()
	if s.frozenUntil(ctx, uid) > 0 {
		return
	}
	var last struct {
		Created int64  `db:"created"`
		Action  string `db:"action"`
	}
	hasWarn := s.db().QueryRowPartial(ctx, &last, "select created, action from archer_mod_strikes where user_id = ? and created > ? order by id desc limit 1", uid, now-30*86400) == nil
	bot := s.spamBotId(ctx)
	if hasWarn && now-last.Created < 300 {
		return // the warning is fresh: give the user time to read it
	}
	if !hasWarn {
		_, _ = s.db().Exec(ctx, "insert into archer_mod_strikes(user_id, rule, detail, action, created) values (?, ?, ?, 'warning', ?)", uid, r.Code, detail, now)
		if bot != 0 {
			s.botSend(ctx, bot, uid, fmt.Sprintf("Предупреждение\n\nВаш аккаунт нарушил правила ArcherGram — п. %s «%s» (%s).\n\n"+
				"Ознакомьтесь с правилами: %s\n\nЭто первое и единственное предупреждение. Если нарушение повторится в течение 30 дней, аккаунт будет заморожен.",
				r.Code, r.Title, detail, rulesURL), nil, nil)
		}
		logx.WithContext(ctx).Infof("automod: warning %d rule %s (%s)", uid, r.Code, detail)
		return
	}
	_, _ = s.db().Exec(ctx, "insert into archer_mod_strikes(user_id, rule, detail, action, created) values (?, ?, ?, 'freeze', ?)", uid, r.Code, detail, now)
	if err := s.freezeUser(ctx, uid, true, freezeDefaultDays); err != nil {
		logx.WithContext(ctx).Errorf("automod: freeze %d: %v", uid, err)
		return
	}
	until := time.Now().Unix() + freezeDefaultDays*86400
	when := time.Unix(until, 0).In(time.FixedZone("MSK", 3*3600)).Format("02.01.2006")
	if bot != 0 {
		s.botSend(ctx, bot, uid, fmt.Sprintf("Ваш аккаунт заморожен\n\nПосле предупреждения аккаунт снова нарушил правила ArcherGram — п. %s «%s» (%s).\n\n"+
			"Аккаунт работает только для чтения. Если вы считаете, что это ошибка, подайте апелляцию до %s — нажмите /start и «Подать апелляцию». "+
			"Если до этого срока аккаунт не разморозят, он будет удалён.\n\nПравила: %s", r.Code, r.Title, detail, when, rulesURL), nil, nil)
		var u struct {
			Name string `db:"first_name"`
		}
		_ = s.db().QueryRowPartial(ctx, &u, "select first_name from users where id = ? limit 1", uid)
		for _, o := range s.ownerIds(ctx) {
			s.botSend(ctx, bot, o, fmt.Sprintf("Автомодерация: заморожен %s (ID %d)\nп. %s «%s»: %s", u.Name, uid, r.Code, r.Title, detail), nil,
				inlineMarkup([][]kbBtn{{cb("Разморозить", fmt.Sprintf("unfreeze:%d", uid)).with("success", iconOk)}}))
		}
	}
	logx.WithContext(ctx).Infof("automod: freeze %d rule %s (%s)", uid, r.Code, detail)
}

// servicePopup - like Telegram: a popup service notification (title "ArcherGram") on one device of the user
func (s *Service) servicePopup(ctx context.Context, userId, permAuthKeyId int64, kind, text string) {
	if s.svcCtx.Dao.SyncClient == nil {
		return
	}
	now := time.Now().Unix()
	upd := mtproto.MakeTLUpdateServiceNotification(&mtproto.Update{
		Popup:          true,
		InboxDate:      mtproto.MakeFlagsInt32(int32(now)),
		Type:           fmt.Sprintf("%s_%d", kind, now),
		Message_STRING: text,
		Media:          mtproto.MakeTLMessageMediaEmpty(nil).To_MessageMedia(),
		Entities:       []*mtproto.MessageEntity{},
	}).To_Update()
	if permAuthKeyId != 0 {
		_, _ = s.svcCtx.Dao.SyncClient.SyncUpdatesMe(ctx, &syncpb.TLSyncUpdatesMe{UserId: userId, PermAuthKeyId: permAuthKeyId, Updates: mtproto.MakeUpdatesByUpdates(upd)})
		return
	}
	_, _ = s.svcCtx.Dao.SyncClient.SyncPushUpdates(ctx, &syncpb.TLSyncPushUpdates{UserId: userId, Updates: mtproto.MakeUpdatesByUpdates(upd)})
}
