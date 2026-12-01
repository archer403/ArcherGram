package service

// The account lifecycle like Telegram (core.telegram.org/api/account-deletion, the frozen accounts of 2025):
//   - deletion: the account becomes "Deleted Account": the number and the usernames are free, the contacts,
//     the cloud password and the sessions are gone; the messages stay in the chats of the others;
//   - account.deleteAccount with a cloud password and without it: the deletion waits a week (2FA_CONFIRM_WAIT_604800),
//     logging in with the password cancels it;
//   - a frozen account is read-only; without a successful appeal it is deleted on freeze_until_date;
//   - "delete my account if away for" (account.setAccountTTL): inactive accounts are deleted.

import (
	"context"
	"time"

	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/teamgram-server/app/archerbadge"
	"github.com/teamgram/teamgram-server/app/bff/configuration/apphook"
	syncpb "github.com/teamgram/teamgram-server/app/messenger/sync/sync"
	userpb "github.com/teamgram/teamgram-server/app/service/biz/user/user"
	"github.com/zeromicro/go-zero/core/logx"
)

const (
	accountResetWait  = 7 * 86400  // like Telegram: a week
	freezeDefaultDays = 30         // the appeal deadline of a freeze without an explicit term
)

func (s *Service) lifecycleInit() {
	ctx := context.Background()
	_, _ = s.db().Exec(ctx, "create table if not exists archer_account_reset(user_id bigint not null primary key, until_date int not null, created int not null)")
	// what the account was, so that the admin can restore a wrongly deleted one
	_, _ = s.db().Exec(ctx, `create table if not exists archer_deleted_profile(user_id bigint not null primary key, phone varchar(32) not null,
		first_name varchar(255) not null, last_name varchar(255) not null, username varchar(64) not null, about varchar(512) not null,
		photo_id bigint not null, reason varchar(255) not null, deleted_at int not null) default charset=utf8mb4`)
	// the snowflake for the accounts frozen or deleted before it existed
	go func() {
		time.Sleep(30 * time.Second)
		var fr []struct {
			U int64 `db:"user_id"`
		}
		_ = s.db().QueryRowsPartial(ctx, &fr, "select user_id from archer_frozen where until_date > unix_timestamp()")
		for _, f := range fr {
			s.setSnowflake(ctx, f.U, "frozen", "Аккаунт заморожен")
		}
		// like Telegram: a deleted account is just "Deleted Account", without a snowflake or a line
		_, _ = s.db().Exec(ctx, "delete from archer_user_badge where badge_key = 'deleted'")
		archerbadge.Refresh(s.db())
		if s.kvGet(ctx, "deleted_push_v1", "") == "" {
			var del []struct {
				U int64 `db:"id"`
			}
			_ = s.db().QueryRowsPartial(ctx, &del, "select id from users where deleted = 1 and user_type = 2")
			for _, u := range del {
				s.pushUserChanged(ctx, u.U)
			}
			s.kvSet(ctx, "deleted_push_v1", "1")
		}
	}()
	apphook.DeleteAccount = s.deleteAccountNow
	apphook.ServicePopup = s.servicePopup
	apphook.AccountResetWait = s.accountResetWait
	apphook.AccountResetCancel = func(ctx context.Context, userId int64) {
		_, _ = s.db().Exec(ctx, "delete from archer_account_reset where user_id = ?", userId)
	}
	go s.lifecycleLoop()
}

func (s *Service) accountResetWait(ctx context.Context, uid int64) int64 {
	now := time.Now().Unix()
	var r struct {
		Until int64 `db:"until_date"`
	}
	if err := s.db().QueryRowPartial(ctx, &r, "select until_date from archer_account_reset where user_id = ? limit 1", uid); err == nil {
		if r.Until <= now {
			_, _ = s.db().Exec(ctx, "delete from archer_account_reset where user_id = ?", uid)
			return 0
		}
		return r.Until - now
	}
	_, _ = s.db().Exec(ctx, "replace into archer_account_reset(user_id, until_date, created) values (?, ?, ?)", uid, now+accountResetWait, now)
	return accountResetWait
}

// deleteAccountNow - "Deleted Account": the number is free for a new account (unless it is banned)
func (s *Service) deleteAccountNow(ctx context.Context, uid int64, reason string) error {
	var u struct {
		Phone    string `db:"phone"`
		Username string `db:"username"`
		Deleted  bool   `db:"deleted"`
	}
	if err := s.db().QueryRowPartial(ctx, &u, "select phone, username, deleted from users where id = ? limit 1", uid); err != nil {
		return err
	}
	if u.Deleted {
		return nil
	}
	if reason == "" {
		reason = "deleted"
	}
	_, _ = s.db().Exec(ctx, `replace into archer_deleted_profile(user_id, phone, first_name, last_name, username, about, photo_id, reason, deleted_at)
		select id, phone, first_name, last_name, username, about, photo_id, ?, unix_timestamp() from users where id = ?`, reason, uid)
	d := s.svcCtx.Dao
	if u.Username != "" {
		_, _ = d.UserClient.UserDeleteUsername(ctx, &userpb.TLUserDeleteUsername{Username: u.Username})
	}
	if _, err := d.UserClient.UserDeleteUser(ctx, &userpb.TLUserDeleteUser{UserId: uid, Reason: reason, Phone: u.Phone}); err != nil {
		return err
	}
	for _, q := range []string{
		"update users set first_name = '', last_name = '', username = '', about = '', photo_id = 0, emoji_status_document_id = 0 where id = ?",
		"delete from username where peer_type = 2 and peer_id = ?",
		"delete from user_contacts where owner_user_id = ?",
		"delete from archer_password where user_id = ?",
		"delete from archer_frozen where user_id = ?",
		"delete from archer_account_reset where user_id = ?",
		"delete from archer_user_badge where user_id = ?",
		"delete from archer_profile_cover where user_id = ?",
		"delete from archer_decor_selected where user_id = ?",
	} {
		if _, err := s.db().Exec(ctx, q, uid); err != nil {
			logx.WithContext(ctx).Infof("delete account %d: %s: %v", uid, q, err)
		}
	}
	s.kickUser(ctx, uid)
	s.flushUser(ctx, uid)
	s.pushUserChanged(ctx, uid)
	logx.WithContext(ctx).Infof("account %d deleted (%s)", uid, reason)
	return nil
}

func (s *Service) lifecycleLoop() {
	time.Sleep(time.Minute)
	for {
		ctx := context.Background()
		now := time.Now().Unix()
		// the freeze without a successful appeal: the account is deleted on freeze_until_date
		var frozen []struct {
			U int64 `db:"user_id"`
		}
		_ = s.db().QueryRowsPartial(ctx, &frozen, "select user_id from archer_frozen where until_date <= ? and until_date < ?", now, frozenForever)
		for _, f := range frozen {
			if s.isOwner(ctx, f.U) {
				continue
			}
			_ = s.deleteAccountNow(ctx, f.U, "frozen: no appeal")
		}
		// "delete my account if away for": not online for account_days_ttl days
		var away []struct {
			U int64 `db:"id"`
		}
		_ = s.db().QueryRowsPartial(ctx, &away, `select u.id from users u join user_presences p on p.user_id = u.id
			where u.deleted = 0 and u.user_type = 2 and u.support = 0 and u.id <> 777000 and u.account_days_ttl > 0
			and p.last_seen_at > 0 and p.last_seen_at < ? - u.account_days_ttl * 86400 limit 100`, now)
		for _, a := range away {
			if s.isOwner(ctx, a.U) {
				continue
			}
			_ = s.deleteAccountNow(ctx, a.U, "account ttl")
		}
		time.Sleep(10 * time.Minute)
	}
}

// restoreAccount - the admin "restore": the profile as it was before the deletion (the number if it is still free)
func (s *Service) restoreAccount(ctx context.Context, uid int64) error {
	var p struct {
		Phone string `db:"phone"`
		First string `db:"first_name"`
		Last  string `db:"last_name"`
		User  string `db:"username"`
		About string `db:"about"`
		Photo int64  `db:"photo_id"`
	}
	if err := s.db().QueryRowPartial(ctx, &p, "select phone, first_name, last_name, username, about, photo_id from archer_deleted_profile where user_id = ? limit 1", uid); err != nil {
		// deleted before the lifecycle existed: only the flag
		_, err2 := s.db().Exec(ctx, "update users set deleted = 0, delete_reason = '' where id = ?", uid)
		s.flushUser(ctx, uid)
		return err2
	}
	var taken struct {
		C int64 `db:"c"`
	}
	_ = s.db().QueryRowPartial(ctx, &taken, "select count(*) c from users where phone = ? and id <> ? and deleted = 0", p.Phone, uid)
	phone := p.Phone
	if taken.C > 0 {
		phone = "-" + p.Phone // the number was registered again by someone: the account comes back without it
	}
	if _, err := s.db().Exec(ctx, "update users set deleted = 0, delete_reason = '', phone = ?, first_name = ?, last_name = ?, about = ?, photo_id = ? where id = ?",
		phone, p.First, p.Last, p.About, p.Photo, uid); err != nil {
		return err
	}
	if p.User != "" {
		_, _ = s.db().Exec(ctx, "insert ignore into username(username, peer_type, peer_id, editable, active, order2) values (?, 2, ?, 1, 1, 0)", p.User, uid)
		_, _ = s.db().Exec(ctx, "update users set username = ? where id = ? and not exists(select 1 from username where username = ? and peer_id <> ?)", p.User, uid, p.User, uid)
	}
	_, _ = s.db().Exec(ctx, "delete from archer_deleted_profile where user_id = ?", uid)
	s.clearSnowflake(ctx, uid, "deleted")
	s.flushUser(ctx, uid)
	s.pushUserChanged(ctx, uid)
	s.flushUsernames(ctx, uid)
	return nil
}

var _ = mtproto.BoolTrue

// ---------------------------------------------------------------- the snowflake: frozen and deleted accounts
// next to the name (the badge icon) and the line under the profile: "Аккаунт заморожен" / "Аккаунт удалён"

func (s *Service) snowflakeDoc(ctx context.Context) int64 {
	for _, b := range s.ensureBadges(ctx) {
		if b.Key == "snowflake" {
			return b.DocId
		}
	}
	return 0
}

func (s *Service) setSnowflake(ctx context.Context, uid int64, key, text string) {
	if id := s.snowflakeDoc(ctx); id != 0 {
		_, _ = s.db().Exec(ctx, "replace into archer_user_badge(user_id, icon, text, badge_key) values (?, ?, ?, ?)", uid, id, text, key)
		archerbadge.Refresh(s.db())
	}
}

func (s *Service) clearSnowflake(ctx context.Context, uid int64, key string) {
	_, _ = s.db().Exec(ctx, "delete from archer_user_badge where user_id = ? and badge_key = ?", uid, key)
	archerbadge.Refresh(s.db())
}

// pushUserChanged - everyone who has a chat with the user gets the new user object at once (updateUser + users),
// so "Test, online" turns into "Deleted Account" without reopening the app
func (s *Service) pushUserChanged(ctx context.Context, uid int64) {
	d := s.svcCtx.Dao
	if d.SyncClient == nil {
		return
	}
	var peers []struct {
		U int64 `db:"user_id"`
	}
	_ = s.db().QueryRowsPartial(ctx, &peers, "select distinct user_id from dialogs where peer_type = 2 and peer_id = ? limit 1000", uid)
	ids := []int64{uid}
	for _, p := range peers {
		if p.U != uid {
			ids = append(ids, p.U)
		}
	}
	mu, err := d.UserClient.UserGetMutableUsers(ctx, &userpb.TLUserGetMutableUsers{Id: ids})
	if err != nil {
		return
	}
	for _, p := range peers {
		if p.U == uid {
			continue
		}
		users := mu.GetUserListByIdList(p.U, uid)
		_, _ = d.SyncClient.SyncPushUpdates(ctx, &syncpb.TLSyncPushUpdates{
			UserId:  p.U,
			Updates: mtproto.MakeUpdatesByUpdatesUsers(users, mtproto.MakeTLUpdateUser(&mtproto.Update{UserId: uid}).To_Update()),
		})
	}
}
