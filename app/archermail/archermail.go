// Package archermail - the ArcherGram login email (like Telegram's "Login email"): a user links an email in
// Privacy and Security, confirms it with a code, and after that login codes are also sent to that email.
// Mail goes out through Resend (https://resend.com) with the key from env RESEND_API_KEY, from noreply@archergram.com.
// The database is set by the gifts service (bff process): DB.
package archermail

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"math/big"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/teamgram/marmota/pkg/stores/sqlx"
	"github.com/zeromicro/go-zero/core/logx"
)

var (
	DB      *sqlx.DB
	once    sync.Once
	client  = &http.Client{Timeout: 20 * time.Second}
	emailRe = regexp.MustCompile(`^[A-Za-z0-9._%+\-]{1,64}@[A-Za-z0-9.\-]{1,190}\.[A-Za-z]{2,24}$`)
)

const From = "ArcherGram <noreply@archergram.com>"

// Init - the database (called by the gifts service at start)
func Init(db *sqlx.DB) {
	DB = db
	once.Do(func() {
		ctx := context.Background()
		_, _ = db.Exec(ctx, `create table if not exists archer_login_email(user_id bigint primary key, email varchar(255) not null, updated bigint not null default 0)`)
		_, _ = db.Exec(ctx, `create table if not exists archer_email_code(user_id bigint not null, purpose varchar(32) not null, email varchar(255) not null,
			code varchar(16) not null, expires bigint not null, tries int not null default 0, created bigint not null default 0, primary key(user_id, purpose))`)
	})
}

// apiKey - env RESEND_API_KEY, or the file named by RESEND_API_KEY_FILE (default /app/etc2/resend.key)
func apiKey() string {
	if k := strings.TrimSpace(os.Getenv("RESEND_API_KEY")); k != "" {
		return k
	}
	f := os.Getenv("RESEND_API_KEY_FILE")
	if f == "" {
		f = "/app/etc2/resend.key"
	}
	b, _ := os.ReadFile(f)
	return strings.TrimSpace(string(b))
}

func Enabled() bool { return DB != nil && apiKey() != "" }

func Valid(email string) bool { return emailRe.MatchString(strings.TrimSpace(email)) }

// Pattern - "ar*****@gmail.com", as Telegram shows a login email
func Pattern(email string) string {
	at := strings.LastIndexByte(email, '@')
	if at <= 0 {
		return email
	}
	name := []rune(email[:at])
	keep := 2
	if len(name) <= 2 {
		keep = 1
	}
	stars := len(name) - keep
	if stars < 3 {
		stars = 3
	}
	return string(name[:keep]) + strings.Repeat("*", stars) + email[at:]
}

// LoginEmail - the linked login email of a user ("" = none)
func LoginEmail(ctx context.Context, userId int64) string {
	if DB == nil {
		return ""
	}
	var r struct {
		Email string `db:"email"`
	}
	_ = DB.QueryRowPartial(ctx, &r, "select email from archer_login_email where user_id = ? limit 1", userId)
	return r.Email
}

func SetLoginEmail(ctx context.Context, userId int64, email string) error {
	_, err := DB.Exec(ctx, "replace into archer_login_email(user_id, email, updated) values (?, ?, ?)", userId, email, time.Now().Unix())
	return err
}

func NewCode(n int) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		d, _ := rand.Int(rand.Reader, big.NewInt(10))
		b.WriteString(d.String())
	}
	return b.String()
}

// SaveCode - a confirmation code for an email (at most one send every 30 seconds per purpose)
func SaveCode(ctx context.Context, userId int64, purpose, email, code string) error {
	var r struct {
		Created int64 `db:"created"`
	}
	if err := DB.QueryRowPartial(ctx, &r, "select created from archer_email_code where user_id = ? and purpose = ? limit 1", userId, purpose); err == nil && time.Now().Unix()-r.Created < 30 {
		return fmt.Errorf("FLOOD_WAIT_%d", 30-(time.Now().Unix()-r.Created))
	}
	now := time.Now().Unix()
	_, err := DB.Exec(ctx, "replace into archer_email_code(user_id, purpose, email, code, expires, tries, created) values (?, ?, ?, ?, ?, 0, ?)",
		userId, purpose, email, code, now+15*60, now)
	return err
}

// CheckCode - the email the code was sent to, if the code is right (5 tries, 15 minutes)
func CheckCode(ctx context.Context, userId int64, purpose, code string) (string, error) {
	var r struct {
		Email   string `db:"email"`
		Code    string `db:"code"`
		Expires int64  `db:"expires"`
		Tries   int    `db:"tries"`
	}
	if err := DB.QueryRowPartial(ctx, &r, "select email, code, expires, tries from archer_email_code where user_id = ? and purpose = ? limit 1", userId, purpose); err != nil || r.Email == "" {
		return "", fmt.Errorf("CODE_INVALID")
	}
	if time.Now().Unix() > r.Expires || r.Tries >= 5 {
		return "", fmt.Errorf("CODE_EXPIRED")
	}
	if strings.TrimSpace(code) != r.Code {
		_, _ = DB.Exec(ctx, "update archer_email_code set tries = tries + 1 where user_id = ? and purpose = ?", userId, purpose)
		return "", fmt.Errorf("CODE_INVALID")
	}
	_, _ = DB.Exec(ctx, "delete from archer_email_code where user_id = ? and purpose = ?", userId, purpose)
	return r.Email, nil
}

// PeekCode - is the code right, without using it up (auth.checkRecoveryPassword)
func PeekCode(ctx context.Context, userId int64, purpose, code string) bool {
	var r struct {
		Code    string `db:"code"`
		Expires int64  `db:"expires"`
		Tries   int    `db:"tries"`
	}
	if err := DB.QueryRowPartial(ctx, &r, "select code, expires, tries from archer_email_code where user_id = ? and purpose = ? limit 1", userId, purpose); err != nil || r.Code == "" {
		return false
	}
	return time.Now().Unix() <= r.Expires && r.Tries < 5 && strings.TrimSpace(code) == r.Code
}

// Send - one email through Resend
func Send(ctx context.Context, to, subject, htmlBody, text string) error {
	key := apiKey()
	if key == "" {
		return fmt.Errorf("email is not configured")
	}
	body, _ := json.Marshal(map[string]interface{}{"from": From, "to": []string{to}, "subject": subject, "html": htmlBody, "text": text})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.resend.com/emails", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("email: network error")
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode/100 != 2 {
		logx.Errorf("archermail: resend %d: %s", resp.StatusCode, string(raw))
		return fmt.Errorf("email: send failed (%d)", resp.StatusCode)
	}
	return nil
}

// SendCode - the branded email with a code
func SendCode(ctx context.Context, to, code, purpose string) error {
	return SendCodeKind(ctx, to, code, purpose)
}

// SendCodeKind - kind: login, setup (login email), recovery_setup (cloud password recovery email), recovery (password reset)
func SendCodeKind(ctx context.Context, to, code, kind string) error {
	title, lead := "Код для входа в ArcherGram", "Ваш код для входа в ArcherGram:"
	switch kind {
	case "setup":
		title, lead = "Подтверждение почты ArcherGram", "Код для подтверждения почты для входа в ArcherGram:"
	case "recovery_setup":
		title, lead = "Почта для восстановления пароля", "Код для подтверждения почты, на которую можно будет восстановить облачный пароль ArcherGram:"
	case "recovery":
		title, lead = "Восстановление облачного пароля", "Код для сброса облачного пароля ArcherGram:"
	}
	h := `<!doctype html><html><body style="margin:0;background:#f1f4f8;font-family:-apple-system,Roboto,'Segoe UI',Arial,sans-serif">
<table width="100%" cellpadding="0" cellspacing="0" style="padding:32px 12px"><tr><td align="center">
<table width="100%" cellpadding="0" cellspacing="0" style="max-width:460px;background:#fff;border-radius:16px;padding:32px 28px">
<tr><td align="center"><img src="https://www.archergram.com/assets/logo-64.png" width="56" height="56" alt="ArcherGram" style="border-radius:14px"></td></tr>
<tr><td align="center" style="padding-top:16px;font-size:20px;font-weight:700;color:#111">` + html.EscapeString(title) + `</td></tr>
<tr><td align="center" style="padding-top:10px;font-size:15px;color:#555">` + html.EscapeString(lead) + `</td></tr>
<tr><td align="center" style="padding:20px 0"><div style="display:inline-block;font-size:34px;font-weight:700;letter-spacing:8px;color:#1e88e5;background:#eef5ff;border-radius:12px;padding:12px 22px">` + html.EscapeString(code) + `</div></td></tr>
<tr><td align="center" style="font-size:13px;color:#888;line-height:1.5">Код действует 15 минут. Никому его не сообщайте — даже сотрудникам ArcherGram.<br>Если вы не запрашивали код, просто проигнорируйте это письмо.</td></tr>
</table><div style="padding-top:14px;font-size:12px;color:#99a">ArcherGram · <a href="https://www.archergram.com" style="color:#99a">archergram.com</a></div>
</td></tr></table></body></html>`
	text := lead + " " + code + "\n\nКод действует 15 минут. Никому его не сообщайте.\nЕсли вы не запрашивали код, проигнорируйте это письмо.\n\nArcherGram — https://www.archergram.com"
	return Send(ctx, to, title+": "+code, h, text)
}
