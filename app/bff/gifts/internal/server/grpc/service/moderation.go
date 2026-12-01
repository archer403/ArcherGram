package service

// Moderation from the admin panel:
//   delete  - the account is closed: "Deleted account" for everybody, all sessions are logged out and the number
//             cannot log in again (auth.sendCode -> PHONE_NUMBER_BANNED); the client offers an appeal form;
//   restore - opens the account again (also from an appeal);
//   freeze  - like Telegram's frozen accounts: the user can log in and read, but writes only to support.

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/teamgram/proto/mtproto"
	syncpb "github.com/teamgram/teamgram-server/app/messenger/sync/sync"
	"github.com/teamgram/teamgram-server/app/service/authsession/authsession"
	"github.com/zeromicro/go-zero/core/logx"
)

const frozenForever = 2147483000

// supportUsername - frozen users may write only to this account (the founder)
func (s *Service) supportUsername(ctx context.Context) string {
	var r struct {
		U string `db:"username"`
	}
	_ = s.db().QueryRowPartial(ctx, &r, "select u.username from ("+ownerSQL+") o join users u on u.id = o.id where u.username <> '' order by u.id limit 1")
	return r.U
}

// appConfigFor - per-user keys of help.getAppConfig: the admin link for owners, the freeze for frozen users
func (s *Service) appConfigFor(ctx context.Context, userId int64) map[string]interface{} {
	out := map[string]interface{}{}
	if userId == 0 {
		return out
	}
	out["archergram_card_url"] = adminBaseURL + "/card/edit?t=" + adminSign(userId, time.Now().Add(24*time.Hour).Unix())
	out["archergram_decor_url"] = adminBaseURL + "/decor/edit?t=" + adminSign(userId, time.Now().Add(24*time.Hour).Unix())
	out["archergram_decor_base"] = adminBaseURL + "/decor/"
	out["archergram_gram_url"] = adminBaseURL + "/gram/topup?t=" + adminSign(userId, time.Now().Add(24*time.Hour).Unix())
	if s.isOwner(ctx, userId) {
		out["archergram_admin_url"] = adminBaseURL + "/auth?t=" + adminSign(userId, time.Now().Add(24*time.Hour).Unix())
	}
	var f struct {
		Since int64 `db:"since_date"`
		Until int64 `db:"until_date"`
	}
	if err := s.db().QueryRowPartial(ctx, &f, "select since_date, until_date from archer_frozen where user_id = ? and until_date > unix_timestamp() limit 1", userId); err == nil {
		out["freeze_since_date"] = float64(f.Since)
		out["freeze_until_date"] = float64(f.Until)
		out["freeze_appeal_url"] = "https://t.me/SpamBot" // like Telegram: the appeal goes through @SpamBot
	}
	return out
}

// kickUser - logs out every session of the user (like account.deleteAccount)
func (s *Service) kickUser(ctx context.Context, uid int64) {
	d := s.svcCtx.Dao
	if d.AuthsessionClient == nil {
		logx.Errorf("kick %d: no authsession client", uid)
		return
	}
	keys, err := d.AuthsessionClient.AuthsessionResetAuthorization(ctx, &authsession.TLAuthsessionResetAuthorization{UserId: uid})
	if err != nil {
		logx.Errorf("kick %d: %v", uid, err)
		return
	}
	if d.SyncClient != nil {
		for _, id := range keys.GetDatas() {
			_, _ = d.SyncClient.SyncUpdatesMe(ctx, &syncpb.TLSyncUpdatesMe{
				UserId:        uid,
				PermAuthKeyId: id,
				Updates:       mtproto.MakeTLUpdateAccountResetAuthorization(&mtproto.Updates{UserId: uid, AuthKeyId: id}).To_Updates(),
			})
		}
	}
	_, _ = d.AuthsessionClient.AuthsessionUnbindAuthKeyUser(ctx, &authsession.TLAuthsessionUnbindAuthKeyUser{UserId: uid})
}

func (s *Service) banUser(ctx context.Context, adminId, uid int64, reason string) error {
	var u struct {
		Phone string `db:"phone"`
	}
	if err := s.db().QueryRowPartial(ctx, &u, "select phone from users where id = ? limit 1", uid); err != nil || u.Phone == "" {
		return fmt.Errorf("пользователь не найден")
	}
	if reason == "" {
		reason = "Нарушение правил ArcherGram"
	}
	if _, err := s.db().Exec(ctx, "replace into archer_bans(phone, user_id, reason, admin_id, created) values (?, ?, ?, ?, ?)",
		u.Phone, uid, reason, adminId, time.Now().Unix()); err != nil {
		return err
	}
	// like Telegram: the account is deleted ("Deleted Account") and the number cannot sign up again
	if err := s.deleteAccountNow(ctx, uid, "archergram ban: "+reason); err != nil {
		return err
	}
	return nil
}

func (s *Service) unbanUser(ctx context.Context, uid int64) error {
	_, _ = s.db().Exec(ctx, "delete from archer_bans where user_id = ?", uid)
	_, _ = s.db().Exec(ctx, "update archer_appeals set status = 'accepted' where user_id = ? and status = 'new'", uid)
	return s.restoreAccount(ctx, uid)
}

// freezeUser - like Telegram: read-only with an appeal deadline (days <= 0: 30 days); without a successful appeal
// the account is deleted on the deadline. The freeze is shown only to the user himself (help.getAppConfig freeze_*).
func (s *Service) freezeUser(ctx context.Context, uid int64, on bool, days int64) error {
	if !on {
		_, _ = s.db().Exec(ctx, "delete from archer_frozen where user_id = ?", uid)
		_, _ = s.db().Exec(ctx, "delete from archer_mod_strikes where user_id = ?", uid) // a clean slate after the appeal
		s.clearSnowflake(ctx, uid, "frozen")
		s.pushConfig(ctx, uid)
		s.pushUserChanged(ctx, uid)
		return nil
	}
	if days <= 0 {
		days = freezeDefaultDays
	}
	until := time.Now().Unix() + days*86400
	if _, err := s.db().Exec(ctx, "replace into archer_frozen(user_id, since_date, until_date) values (?, ?, ?)", uid, time.Now().Unix(), until); err != nil {
		return err
	}
	s.setSnowflake(ctx, uid, "frozen", "Аккаунт заморожен")
	s.pushConfig(ctx, uid) // the phone shows the freeze at once
	s.pushUserChanged(ctx, uid)
	return nil
}

// ---------------------------------------------------------------- appeals (public page, opened from the "banned" dialog)

const appealPage = `<!doctype html><html lang="ru"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>ArcherGram — обжалование</title><style>
:root{--bg:#181818;--card:#212121;--t:#fff;--s:#8e8e93;--a:#3e88f7;--line:#2c2c2c}
@media(prefers-color-scheme:light){:root{--bg:#f0f0f0;--card:#fff;--t:#000;--s:#8a8a8e;--line:#e5e5e5}}
body{margin:0;background:var(--bg);color:var(--t);font:16px/1.4 Roboto,-apple-system,system-ui,sans-serif}
.w{max-width:520px;margin:0 auto;padding:24px 16px}.c{background:var(--card);border-radius:12px;padding:20px}
h1{font-size:22px;margin:0 0 8px;font-weight:500}p{color:var(--s);margin:0 0 16px}
input,textarea{width:100%;box-sizing:border-box;border:0;border-bottom:2px solid var(--a);background:transparent;color:var(--t);font:inherit;padding:8px 0;margin-bottom:16px;outline:none}
textarea{min-height:120px;resize:vertical}button{width:100%;border:0;border-radius:8px;background:var(--a);color:#fff;font:500 15px Roboto,system-ui;padding:14px;text-transform:uppercase}
.ok{color:#4cd964}</style></head><body><div class="w"><div class="c">{{BODY}}</div></div></body></html>`

func (s *Service) appealHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	ctx := r.Context()
	// ?format=json: the native appeal screen of the app (the login screen of a banned number)
	asJSON := r.URL.Query().Get("format") == "json"
	reply := func(ok bool, title, text string) {
		if asJSON {
			jsonOut(w, 200, map[string]interface{}{"ok": ok, "title": title, "text": text})
			return
		}
		cls := ""
		if ok {
			cls = " class='ok'"
		}
		back := ""
		if !ok {
			back = "<button onclick='history.back()'>Назад</button>"
		}
		writeAppeal(w, "<h1"+cls+">"+html.EscapeString(title)+"</h1><p>"+html.EscapeString(text)+"</p>"+back)
	}
	if r.Method == http.MethodPost {
		_ = r.ParseForm()
		phone := strings.Map(func(c rune) rune {
			if c >= '0' && c <= '9' {
				return c
			}
			return -1
		}, r.PostForm.Get("phone"))
		text := strings.TrimSpace(r.PostForm.Get("text"))
		contact := strings.TrimSpace(r.PostForm.Get("contact"))
		if len(phone) < 6 || len(phone) > 15 || text == "" || len([]rune(text)) > 2000 || len([]rune(contact)) > 100 {
			reply(false, "Ошибка", "Укажите номер и текст обращения (до 2000 символов).")
			return
		}
		var cnt struct {
			C int32 `db:"c"`
		}
		_ = s.db().QueryRowPartial(ctx, &cnt, "select count(*) c from archer_appeals where phone = ? and created > unix_timestamp() - 86400", phone)
		if cnt.C >= 3 {
			reply(false, "Обращение уже отправлено", "Можно отправить не больше 3 обращений в сутки. Дождитесь ответа администратора.")
			return
		}
		var b struct {
			UserId int64 `db:"user_id"`
		}
		_ = s.db().QueryRowPartial(ctx, &b, "select user_id from archer_bans where phone = ? limit 1", phone)
		_, _ = s.db().Exec(ctx, "insert into archer_appeals(phone, user_id, text, contact, status, created) values (?, ?, ?, ?, 'new', ?)",
			phone, b.UserId, text, contact, time.Now().Unix())
		// the owners see it at once in @SpamBot, with the buttons
		if bot := s.spamBotId(ctx); bot != 0 {
			for _, o := range s.ownerIds(ctx) {
				msg := fmt.Sprintf("Обжалование блокировки номера +%s (ID %d):\n%s", phone, b.UserId, text)
				if contact != "" {
					msg += "\nКонтакт: " + contact
				}
				var mk *mtproto.ReplyMarkup
				if b.UserId != 0 {
					mk = inlineMarkup([][]kbBtn{{cb("Восстановить", fmt.Sprintf("unfreeze:%d", b.UserId)).with("success", iconOk), cb("Отклонить", fmt.Sprintf("deny:%d", b.UserId)).with("danger", iconCross)}})
				}
				s.botSend(ctx, bot, o, msg, nil, mk)
			}
		}
		reply(true, "Обращение отправлено", "Администратор ArcherGram рассмотрит его. Если аккаунт восстановят, вы сможете снова войти по этому номеру.")
		return
	}
	phone := html.EscapeString(r.URL.Query().Get("phone"))
	writeAppeal(w, `<h1>Аккаунт заблокирован</h1><p>Этот номер заблокирован в ArcherGram. Если вы считаете, что это ошибка, опишите ситуацию — администратор рассмотрит обращение.</p>
<form method="post"><input name="phone" placeholder="Номер телефона" value="`+phone+`" inputmode="tel" required>
<textarea name="text" placeholder="Опишите, почему аккаунт нужно восстановить" maxlength="2000" required></textarea>
<input name="contact" placeholder="Как с вами связаться (необязательно)" maxlength="100">
<button type="submit">Отправить обращение</button></form>`)
}

type appealRow struct {
	Id      int64  `db:"id" json:"id"`
	Phone   string `db:"phone" json:"phone"`
	UserId  int64  `db:"user_id" json:"user_id"`
	Name    string `db:"name" json:"name"`
	Text    string `db:"text" json:"text"`
	Contact string `db:"contact" json:"contact"`
	Status  string `db:"status" json:"status"`
	Created int64  `db:"created" json:"created"`
	Reason  string `db:"reason" json:"reason"`
}

func (s *Service) listAppeals(ctx context.Context) []appealRow {
	var rows []appealRow
	_ = s.db().QueryRowsPartial(ctx, &rows, `select a.id, a.phone, a.user_id, coalesce(concat(u.first_name, ' ', u.last_name), '') name, a.text, a.contact, a.status, a.created,
 coalesce((select b.reason from archer_bans b where b.phone = a.phone limit 1), '') reason
 from archer_appeals a left join users u on u.id = a.user_id order by a.status = 'new' desc, a.id desc limit 100`)
	if rows == nil {
		rows = []appealRow{}
	}
	return rows
}

func (s *Service) decideAppeal(ctx context.Context, id int64, accept bool) error {
	var a struct {
		Phone  string `db:"phone"`
		UserId int64  `db:"user_id"`
	}
	if err := s.db().QueryRowPartial(ctx, &a, "select phone, user_id from archer_appeals where id = ? limit 1", id); err != nil {
		return fmt.Errorf("обращение не найдено")
	}
	if !accept {
		_, err := s.db().Exec(ctx, "update archer_appeals set status = 'rejected' where id = ?", id)
		return err
	}
	if a.UserId == 0 {
		var b struct {
			UserId int64 `db:"user_id"`
		}
		_ = s.db().QueryRowPartial(ctx, &b, "select user_id from archer_bans where phone = ? limit 1", a.Phone)
		a.UserId = b.UserId
	}
	if a.UserId != 0 {
		if err := s.unbanUser(ctx, a.UserId); err != nil {
			return err
		}
	} else {
		_, _ = s.db().Exec(ctx, "delete from archer_bans where phone = ?", a.Phone)
	}
	_, err := s.db().Exec(ctx, "update archer_appeals set status = 'accepted' where id = ?", id)
	return err
}

var _ = strconv.Itoa

func writeAppeal(w http.ResponseWriter, body string) {
	_, _ = w.Write([]byte(strings.Replace(appealPage, "{{BODY}}", body, 1)))
}
