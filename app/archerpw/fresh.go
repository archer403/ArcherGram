package archerpw

// Fresh sessions, like Telegram: a session that logged in recently, while the account has an older active session,
// may not terminate the other sessions (24 hours, FRESH_RESET_AUTHORISATION_FORBIDDEN) and may not change the cloud
// password or the login email (7 days). The first session of an account (no older one) is never "fresh".

import (
	"context"
	"time"

	"github.com/teamgram/teamgram-server/app/bff/configuration/apphook"
	"google.golang.org/grpc/status"
)

const (
	FreshResetAge    = 24 * time.Hour
	FreshPasswordAge = 7 * 24 * time.Hour
)

// SessionFresh - the session (perm auth key) is younger than maxAge and the account has an older active session
func SessionFresh(ctx context.Context, userId, permAuthKeyId int64, maxAge time.Duration) bool {
	if DB == nil || userId == 0 || permAuthKeyId == 0 {
		return false
	}
	var me struct {
		Created int64 `db:"date_created"`
	}
	if DB.QueryRowPartial(ctx, &me, "select date_created from auth_users where auth_key_id = ? and user_id = ? and deleted = 0 limit 1", permAuthKeyId, userId) != nil || me.Created <= 0 {
		return false
	}
	if time.Now().Unix()-me.Created >= int64(maxAge.Seconds()) {
		return false
	}
	var older struct {
		C int64 `db:"c"`
	}
	_ = DB.QueryRowPartial(ctx, &older, "select count(*) c from auth_users where user_id = ? and deleted = 0 and auth_key_id <> ? and date_created > 0 and date_created < ?", userId, permAuthKeyId, me.Created)
	return older.C > 0
}

// FreshResetError - for account.resetAuthorization / auth.resetAuthorizations
func FreshResetError(ctx context.Context, userId, permAuthKeyId int64) error {
	if SessionFresh(ctx, userId, permAuthKeyId, FreshResetAge) {
		// like Telegram: the app shows the explanation as a popup service notification (the 406 error itself is silent)
		if apphook.ServicePopup != nil {
			apphook.ServicePopup(ctx, userId, permAuthKeyId, "FRESH_RESET_AUTHORISATION_FORBIDDEN",
				"Завершение сеансов с нового устройства недоступно в целях безопасности. Пожалуйста, используйте устройство, где Вы авторизовались раньше, или попробуйте снова через несколько часов.")
		}
		return status.Error(406, "FRESH_RESET_AUTHORISATION_FORBIDDEN")
	}
	return nil
}

// FreshPasswordError - for changing the cloud password and the login email
func FreshPasswordError(ctx context.Context, userId, permAuthKeyId int64) error {
	if SessionFresh(ctx, userId, permAuthKeyId, FreshPasswordAge) {
		if apphook.ServicePopup != nil {
			apphook.ServicePopup(ctx, userId, permAuthKeyId, "FRESH_CHANGE_PASSWORD_FORBIDDEN",
				"Изменение облачного пароля и почты с нового устройства недоступно в целях безопасности первые 7 дней после входа. Пожалуйста, используйте устройство, где Вы авторизовались раньше.")
		}
		return status.Error(406, "FRESH_CHANGE_PASSWORD_FORBIDDEN")
	}
	return nil
}
