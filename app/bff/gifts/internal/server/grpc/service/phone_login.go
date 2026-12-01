package service

// The ArcherGram numbers and login codes (moved here from the xenvora.ru backend on 2026-11-18):
//   - every number belongs to a Telegram account: a free +999 XXX XXXX number from @ArcherGrambot, the user's own
//     phone shared as a contact, or a collectible +888 XXXX XXXX number created by the owner;
//   - auth.sendCode -> a 5-digit code goes to that Telegram account through @ArcherGrambot;
//   - auth.signIn/signUp -> the code is checked here (pkg/code/archergram LocalSend / LocalVerify).

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/big"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/teamgram/teamgram-server/pkg/code/archergram"
	"github.com/zeromicro/go-zero/core/logx"
)

const (
	codeTTL        = 5 * 60
	codeAttempts   = 5
	codeResend     = 30
	codesPerHour   = 6
	freePrefix     = "999"
	collectPrefix  = "888"
)

// the founder's Telegram id: numbers of this Telegram account get owner rights (env ARCHER_OWNER_TELEGRAM_ID)
func ownerTelegramId() int64 {
	if v, err := strconv.ParseInt(strings.TrimSpace(os.Getenv("ARCHER_OWNER_TELEGRAM_ID")), 10, 64); err == nil && v > 0 {
		return v
	}
	return 7773134835
}

func phoneDigits(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func prettyNumber(n string) string {
	n = phoneDigits(n)
	switch {
	case strings.HasPrefix(n, collectPrefix) && len(n) == 11:
		return "+" + n[:3] + " " + n[3:7] + " " + n[7:]
	case strings.HasPrefix(n, freePrefix) && len(n) == 10:
		return "+" + n[:3] + " " + n[3:6] + " " + n[6:]
	}
	return "+" + n
}

type phoneRow struct {
	Number  string `db:"number"`
	TgId    int64  `db:"telegram_id"`
	Premium bool   `db:"premium"`
	Created int64  `db:"created"`
}

func (s *Service) phoneLoginInit() {
	ctx := context.Background()
	_, _ = s.db().Exec(ctx, `create table if not exists archer_phone_numbers(number varchar(20) not null primary key, telegram_id bigint not null,
		premium tinyint not null default 0, created int not null, key(telegram_id))`)
	_, _ = s.db().Exec(ctx, `create table if not exists archer_login_codes(id bigint auto_increment primary key, number varchar(20) not null,
		code_hash char(64) not null, expires int not null, attempts int not null default 0, used tinyint not null default 0, created int not null, key(number, created))`)
	archergram.LocalSend = s.phoneSendCode
	archergram.LocalVerify = s.phoneVerifyCode
}

func (s *Service) codeSecret(ctx context.Context) string {
	v := s.kvGet(ctx, "login_code_secret", "")
	if v == "" {
		b := make([]byte, 32)
		_, _ = rand.Read(b)
		v = hex.EncodeToString(b)
		s.kvSet(ctx, "login_code_secret", v)
	}
	return v
}

func (s *Service) codeHash(ctx context.Context, number, code string) string {
	m := hmac.New(sha256.New, []byte(s.codeSecret(ctx)))
	m.Write([]byte(number + ":" + code))
	return hex.EncodeToString(m.Sum(nil))
}

func (s *Service) phoneRow(ctx context.Context, number string) *phoneRow {
	r := &phoneRow{}
	if s.db().QueryRowPartial(ctx, r, "select number, telegram_id, premium, created from archer_phone_numbers where number = ? limit 1", phoneDigits(number)) != nil {
		return nil
	}
	return r
}

func loginCodeText(code string) string {
	return "Код для входа в ArcherGram: <b>" + code + "</b>. Не давайте код <b>никому</b>, даже если его требуют от имени ArcherGram!\n\n" +
		"Этот код используется для входа в Ваш аккаунт в ArcherGram. Он не может быть использован для чего-либо ещё."
}

// phoneSendCode - a new code to the Telegram account of the number ("" or an error name)
func (s *Service) phoneSendCode(ctx context.Context, phone string) string {
	n := phoneDigits(phone)
	row := s.phoneRow(ctx, n)
	if row == nil {
		return "PHONE_NOT_FOUND"
	}
	now := time.Now().Unix()
	var last struct {
		Created int64 `db:"created"`
	}
	if s.db().QueryRowPartial(ctx, &last, "select created from archer_login_codes where number = ? order by id desc limit 1", n) == nil && now-last.Created < codeResend {
		return "FLOOD_WAIT_30"
	}
	var hour struct {
		C int64 `db:"c"`
	}
	_ = s.db().QueryRowPartial(ctx, &hour, "select count(*) c from archer_login_codes where number = ? and created > ?", n, now-3600)
	if hour.C >= codesPerHour {
		return "FLOOD_WAIT_HOUR"
	}
	v, _ := rand.Int(rand.Reader, big.NewInt(100000))
	code := fmt.Sprintf("%05d", v.Int64())
	_, _ = s.db().Exec(ctx, "update archer_login_codes set used = 1 where number = ? and used = 0", n)
	if _, err := s.db().Exec(ctx, "insert into archer_login_codes(number, code_hash, expires, created) values (?, ?, ?, ?)", n, s.codeHash(ctx, n, code), now+codeTTL, now); err != nil {
		return "INTERNAL"
	}
	b := newBotAPI()
	if b == nil {
		return "BOT_NOT_CONFIGURED"
	}
	if err := tgCall(ctx, b, "sendMessage", map[string]interface{}{"chat_id": row.TgId, "text": loginCodeText(code), "parse_mode": "HTML"}); err != nil {
		logx.WithContext(ctx).Errorf("login code to %s: %v", prettyNumber(n), err)
		return "BOT_SEND_FAILED"
	}
	logx.WithContext(ctx).Infof("login code sent for %s", prettyNumber(n))
	return ""
}

// phoneVerifyCode - the code of the number: ("" = right, or PHONE_CODE_INVALID / PHONE_CODE_EXPIRED); owner = the founder's number
func (s *Service) phoneVerifyCode(ctx context.Context, phone, code string) (bool, string) {
	n := phoneDigits(phone)
	var c struct {
		Id       int64  `db:"id"`
		Hash     string `db:"code_hash"`
		Expires  int64  `db:"expires"`
		Attempts int64  `db:"attempts"`
	}
	if s.db().QueryRowPartial(ctx, &c, "select id, code_hash, expires, attempts from archer_login_codes where number = ? and used = 0 order by id desc limit 1", n) != nil {
		return false, "PHONE_CODE_EXPIRED"
	}
	if c.Expires < time.Now().Unix() || c.Attempts >= codeAttempts {
		_, _ = s.db().Exec(ctx, "update archer_login_codes set used = 1 where id = ?", c.Id)
		return false, "PHONE_CODE_EXPIRED"
	}
	if !hmac.Equal([]byte(c.Hash), []byte(s.codeHash(ctx, n, phoneDigits(code)))) {
		_, _ = s.db().Exec(ctx, "update archer_login_codes set attempts = attempts + 1 where id = ?", c.Id)
		return false, "PHONE_CODE_INVALID"
	}
	// the code stays valid for a few minutes: Teamgram checks it at auth.signIn and again at auth.signUp
	row := s.phoneRow(ctx, n)
	return row != nil && row.TgId == ownerTelegramId(), ""
}

// ---------------------------------------------------------------- numbers of a Telegram account (the bot)

func (s *Service) tgNumbers(ctx context.Context, tgId int64) []phoneRow {
	var rows []phoneRow
	_ = s.db().QueryRowsPartial(ctx, &rows, "select number, telegram_id, premium, created from archer_phone_numbers where telegram_id = ? order by premium desc, created", tgId)
	return rows
}

func randDigits(n int) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		v, _ := rand.Int(rand.Reader, big.NewInt(10))
		b.WriteString(strconv.FormatInt(v.Int64(), 10))
	}
	return b.String()
}

// tgIssueFree - one free +999 number per Telegram account
func (s *Service) tgIssueFree(ctx context.Context, tgId int64) (string, bool) {
	for _, r := range s.tgNumbers(ctx, tgId) {
		if strings.HasPrefix(r.Number, freePrefix) && len(r.Number) == 10 {
			return r.Number, false
		}
	}
	for i := 0; i < 50; i++ {
		n := freePrefix + randDigits(7)
		if res, err := s.db().Exec(ctx, "insert ignore into archer_phone_numbers(number, telegram_id, premium, created) values (?, ?, 0, ?)", n, tgId, time.Now().Unix()); err == nil {
			if c, _ := res.RowsAffected(); c == 1 {
				return n, true
			}
		}
	}
	return "", false
}

// tgLinkOwnPhone - the user's own phone, shared as a Telegram contact
func (s *Service) tgLinkOwnPhone(ctx context.Context, tgId int64, phone string) (string, error) {
	n := phoneDigits(phone)
	if len(n) < 7 || len(n) > 15 {
		return "", fmt.Errorf("неверный номер")
	}
	if r := s.phoneRow(ctx, n); r != nil && r.TgId != tgId {
		return "", fmt.Errorf("этот номер уже привязан к другому аккаунту Telegram")
	}
	_, err := s.db().Exec(ctx, "insert into archer_phone_numbers(number, telegram_id, premium, created) values (?, ?, 0, ?) on duplicate key update telegram_id = values(telegram_id)", n, tgId, time.Now().Unix())
	return n, err
}

// tgCreateCollectible - the owner creates a collectible +888 XXXX XXXX number for himself or for another Telegram account
func (s *Service) tgCreateCollectible(ctx context.Context, raw string, forTg int64) (string, error) {
	n := phoneDigits(raw)
	if !strings.HasPrefix(n, collectPrefix) {
		n = collectPrefix + n
	}
	if len(n) != 11 {
		return "", fmt.Errorf("нужно 8 цифр после +888, например +888 0000 0001")
	}
	if r := s.phoneRow(ctx, n); r != nil {
		return "", fmt.Errorf("номер %s уже занят", prettyNumber(n))
	}
	if _, err := s.db().Exec(ctx, "insert into archer_phone_numbers(number, telegram_id, premium, created) values (?, ?, 1, ?)", n, forTg, time.Now().Unix()); err != nil {
		return "", err
	}
	return n, nil
}

// numberAccount - the ArcherGram account registered with the number, for the bot's list
func (s *Service) numberAccount(ctx context.Context, n string) string {
	var u struct {
		First    string `db:"first_name"`
		Username string `db:"username"`
	}
	if s.db().QueryRowPartial(ctx, &u, "select first_name, username from users where phone = ? and deleted = 0 limit 1", n) != nil {
		return ""
	}
	if u.Username != "" {
		return u.First + " (@" + u.Username + ")"
	}
	return u.First
}
