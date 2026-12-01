// Package archerpw - the cloud password (two-step verification) of ArcherGram, as in Telegram:
// SRP-2048 (https://core.telegram.org/api/srp). The server keeps only the verifier v = g^x mod p and salt1, never
// the password; every check uses a fresh srp_id with its own random b (B = k*v + g^b).
// A recovery email is confirmed with a code (sent through archermail); without it the password can be reset after 7 days.
package archerpw

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/binary"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/teamgram/marmota/pkg/stores/sqlx"
	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/proto/mtproto/crypto"
	"github.com/teamgram/teamgram-server/app/archermail"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

var (
	DB   *sqlx.DB
	once sync.Once
)

// the server's algorithm: Telegram's 2048-bit safe prime p, g = 3 (the client adds 32 random bytes to salt1)
var (
	algoSalt1 = []byte{0xEC, 0xF8, 0x73, 0x76, 0x65, 0xBC, 0x77, 0x5A}
	algoSalt2 = []byte{0xBE, 0xDE, 0x48, 0x88, 0x8C, 0x0F, 0x42, 0xAC, 0x34, 0xFF, 0xD1, 0xD4, 0x93, 0x5D, 0x8B, 0x21}
	algoP     = []byte{
		0xc7, 0x1c, 0xae, 0xb9, 0xc6, 0xb1, 0xc9, 0x04, 0x8e, 0x6c, 0x52, 0x2f, 0x70, 0xf1, 0x3f, 0x73, 0x98, 0x0d, 0x40, 0x23, 0x8e, 0x3e, 0x21, 0xc1,
		0x49, 0x34, 0xd0, 0x37, 0x56, 0x3d, 0x93, 0x0f, 0x48, 0x19, 0x8a, 0x0a, 0xa7, 0xc1, 0x40, 0x58, 0x22, 0x94, 0x93, 0xd2, 0x25, 0x30, 0xf4, 0xdb,
		0xfa, 0x33, 0x6f, 0x6e, 0x0a, 0xc9, 0x25, 0x13, 0x95, 0x43, 0xae, 0xd4, 0x4c, 0xce, 0x7c, 0x37, 0x20, 0xfd, 0x51, 0xf6, 0x94, 0x58, 0x70, 0x5a,
		0xc6, 0x8c, 0xd4, 0xfe, 0x6b, 0x6b, 0x13, 0xab, 0xdc, 0x97, 0x46, 0x51, 0x29, 0x69, 0x32, 0x84, 0x54, 0xf1, 0x8f, 0xaf, 0x8c, 0x59, 0x5f, 0x64,
		0x24, 0x77, 0xfe, 0x96, 0xbb, 0x2a, 0x94, 0x1d, 0x5b, 0xcd, 0x1d, 0x4a, 0xc8, 0xcc, 0x49, 0x88, 0x07, 0x08, 0xfa, 0x9b, 0x37, 0x8e, 0x3c, 0x4f,
		0x3a, 0x90, 0x60, 0xbe, 0xe6, 0x7c, 0xf9, 0xa4, 0xa4, 0xa6, 0x95, 0x81, 0x10, 0x51, 0x90, 0x7e, 0x16, 0x27, 0x53, 0xb5, 0x6b, 0x0f, 0x6b, 0x41,
		0x0d, 0xba, 0x74, 0xd8, 0xa8, 0x4b, 0x2a, 0x14, 0xb3, 0x14, 0x4e, 0x0e, 0xf1, 0x28, 0x47, 0x54, 0xfd, 0x17, 0xed, 0x95, 0x0d, 0x59, 0x65, 0xb4,
		0xb9, 0xdd, 0x46, 0x58, 0x2d, 0xb1, 0x17, 0x8d, 0x16, 0x9c, 0x6b, 0xc4, 0x65, 0xb0, 0xd6, 0xff, 0x9c, 0xa3, 0x92, 0x8f, 0xef, 0x5b, 0x9a, 0xe4,
		0xe4, 0x18, 0xfc, 0x15, 0xe8, 0x3e, 0xbe, 0xa0, 0xf8, 0x7f, 0xa9, 0xff, 0x5e, 0xed, 0x70, 0x05, 0x0d, 0xed, 0x28, 0x49, 0xf4, 0x7b, 0xf9, 0x59,
		0xd9, 0x56, 0x85, 0x0c, 0xe9, 0x29, 0x85, 0x1f, 0x0d, 0x81, 0x15, 0xf6, 0x35, 0xb1, 0x05, 0xee, 0x2e, 0x4e, 0x15, 0xd0, 0x4b, 0x24, 0x54, 0xbf,
		0x6f, 0x4f, 0xad, 0xf0, 0x34, 0xb1, 0x04, 0x03, 0x11, 0x9c, 0xd8, 0xe3, 0xb9, 0x2f, 0xcc, 0x5b,
	}
	algoG           = int32(3)
	secureAlgoSalt  = []byte{0x7D, 0x04, 0xB3, 0x4B, 0x94, 0x82, 0x8C, 0x3D}
	ResetWaitPeriod = int64(7 * 24 * 3600)
)

func NewAlgo() *mtproto.PasswordKdfAlgo {
	return mtproto.MakeTLPasswordKdfAlgoModPow(&mtproto.PasswordKdfAlgo{Salt1: algoSalt1, Salt2: algoSalt2, G: algoG, P: algoP}).To_PasswordKdfAlgo()
}

func NewSecureAlgo() *mtproto.SecurePasswordKdfAlgo {
	return mtproto.MakeTLSecurePasswordKdfAlgoPBKDF2(&mtproto.SecurePasswordKdfAlgo{Salt: secureAlgoSalt}).To_SecurePasswordKdfAlgo()
}

func srpUtil(salt1 []byte) *crypto.SRPUtil {
	return crypto.MakeSRPUtil(&crypto.PasswordKdfAlgoModPow{Salt1: salt1, Salt2: algoSalt2, G: algoG, P: algoP})
}

func badRequest(msg string) error { return status.Error(mtproto.ErrBadRequest, msg) }

var (
	ErrPasswordHashInvalid = badRequest("PASSWORD_HASH_INVALID")
	ErrSrpIdInvalid        = badRequest("SRP_ID_INVALID")
	ErrPasswordMissing     = badRequest("PASSWORD_MISSING")
	ErrNewSaltInvalid      = badRequest("NEW_SALT_INVALID")
	ErrNewSettingsInvalid  = badRequest("NEW_SETTINGS_INVALID")
	ErrEmailInvalid        = badRequest("EMAIL_INVALID")
	ErrCodeInvalid         = badRequest("CODE_INVALID")
	ErrRecoveryNA          = badRequest("PASSWORD_RECOVERY_NA")
)

func Init(db *sqlx.DB) {
	DB = db
	once.Do(func() {
		ctx := context.Background()
		_, _ = db.Exec(ctx, `create table if not exists archer_password(user_id bigint primary key, salt1 varbinary(64) not null, v varbinary(512) not null,
			hint varchar(128) not null default '', email varchar(255) not null default '', email_unconfirmed varchar(255) not null default '',
			reset_date bigint not null default 0, updated bigint not null default 0)`)
		_, _ = db.Exec(ctx, `create table if not exists archer_srp(srp_id bigint primary key, user_id bigint not null, b varbinary(512) not null,
			gb varbinary(512) not null, created bigint not null, key(user_id))`)
		_, _ = db.Exec(ctx, `create table if not exists archer_password_attempt(user_id bigint primary key, fails int not null default 0, last bigint not null default 0)`)
	})
}

type Record struct {
	UserId           int64  `db:"user_id"`
	Salt1            []byte `db:"salt1"`
	V                []byte `db:"v"`
	Hint             string `db:"hint"`
	Email            string `db:"email"`
	EmailUnconfirmed string `db:"email_unconfirmed"`
	ResetDate        int64  `db:"reset_date"`
}

// Get - the user's password record (nil = no password)
func Get(ctx context.Context, userId int64) *Record {
	if DB == nil {
		return nil
	}
	var r Record
	if err := DB.QueryRowPartial(ctx, &r, "select user_id, salt1, v, hint, email, email_unconfirmed, reset_date from archer_password where user_id = ? limit 1", userId); err != nil || r.UserId == 0 {
		return nil
	}
	return &r
}

func Has(ctx context.Context, userId int64) bool { return Get(ctx, userId) != nil }

func randomInt64() int64 {
	b := crypto.RandomBytes(8)
	return int64(binary.BigEndian.Uint64(b) & 0x7fffffffffffffff)
}

// Password - account.password for the user: the current algorithm with a fresh SRP challenge when a password is set
func Password(ctx context.Context, userId int64) *mtproto.Account_Password {
	pw := &mtproto.Account_Password{
		NewAlgo:       NewAlgo(),
		NewSecureAlgo: NewSecureAlgo(),
		SecureRandom:  crypto.RandomBytes(256),
	}
	if email := archermail.LoginEmail(ctx, userId); email != "" {
		pw.LoginEmailPattern = wrapperspb.String(archermail.Pattern(email))
	}
	if r := Get(ctx, userId); r != nil {
		srp := srpUtil(r.Salt1)
		b, gb := srp.CalcSRPB(r.V)
		srpId := randomInt64()
		now := time.Now().Unix()
		_, _ = DB.Exec(ctx, "delete from archer_srp where user_id = ? and created < ?", userId, now-3600)
		_, _ = DB.Exec(ctx, "insert into archer_srp(srp_id, user_id, b, gb, created) values (?, ?, ?, ?, ?)", srpId, userId, b, gb, now)
		pw.HasPassword = true
		pw.HasRecovery = r.Email != ""
		pw.CurrentAlgo = mtproto.MakeTLPasswordKdfAlgoModPow(&mtproto.PasswordKdfAlgo{Salt1: r.Salt1, Salt2: algoSalt2, G: algoG, P: algoP}).To_PasswordKdfAlgo()
		pw.Srp_B = gb
		pw.SrpId = wrapperspb.Int64(srpId)
		if r.Hint != "" {
			pw.Hint = wrapperspb.String(r.Hint)
		}
		if r.ResetDate > 0 {
			pw.PendingResetDate = wrapperspb.Int32(int32(r.ResetDate))
		}
	}
	if r := Get(ctx, userId); r != nil && r.EmailUnconfirmed != "" {
		pw.EmailUnconfirmedPattern = wrapperspb.String(archermail.Pattern(r.EmailUnconfirmed))
	}
	return mtproto.MakeTLAccountPassword(pw).To_Account_Password()
}

// Check - verifies inputCheckPasswordSRP against the user's password (brute force: a growing pause after 5 failures)
func Check(ctx context.Context, userId int64, in *mtproto.InputCheckPasswordSRP) error {
	r := Get(ctx, userId)
	if r == nil {
		return ErrPasswordMissing
	}
	if in == nil || in.GetPredicateName() == mtproto.Predicate_inputCheckPasswordEmpty {
		return ErrPasswordHashInvalid
	}
	var att struct {
		Fails int   `db:"fails"`
		Last  int64 `db:"last"`
	}
	_ = DB.QueryRowPartial(ctx, &att, "select fails, last from archer_password_attempt where user_id = ? limit 1", userId)
	if att.Fails >= 5 {
		wait := int64(60) << uint(minInt(att.Fails-5, 6))
		if left := att.Last + wait - time.Now().Unix(); left > 0 {
			return status.Error(mtproto.ErrFlood, fmt.Sprintf("FLOOD_WAIT_%d", left))
		}
	}
	var e struct {
		B  []byte `db:"b"`
		GB []byte `db:"gb"`
	}
	if err := DB.QueryRowPartial(ctx, &e, "select b, gb from archer_srp where srp_id = ? and user_id = ? limit 1", in.GetSrpId(), userId); err != nil || len(e.B) == 0 {
		return ErrSrpIdInvalid
	}
	_, _ = DB.Exec(ctx, "delete from archer_srp where srp_id = ?", in.GetSrpId())
	m := srpUtil(r.Salt1).CalcM(r.Salt1, r.V, in.GetA(), e.B, e.GB)
	if m == nil || subtle.ConstantTimeCompare(m, in.GetM1()) != 1 {
		_, _ = DB.Exec(ctx, "insert into archer_password_attempt(user_id, fails, last) values (?, 1, ?) on duplicate key update fails = fails + 1, last = values(last)", userId, time.Now().Unix())
		return ErrPasswordHashInvalid
	}
	_, _ = DB.Exec(ctx, "delete from archer_password_attempt where user_id = ?", userId)
	return nil
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// Update - account.updatePasswordSettings: set / change / remove the password, change the hint or the recovery email.
// Returns the email the code was sent to when a new recovery email waits for confirmation (EMAIL_UNCONFIRMED_x).
func Update(ctx context.Context, userId int64, cur *mtproto.InputCheckPasswordSRP, s *mtproto.Account_PasswordInputSettings) (string, error) {
	r := Get(ctx, userId)
	if r != nil {
		if err := Check(ctx, userId, cur); err != nil {
			return "", err
		}
	}
	if s == nil {
		return "", ErrNewSettingsInvalid
	}
	now := time.Now().Unix()
	algo := s.GetNewAlgo()
	switch {
	case algo != nil && algo.GetPredicateName() == mtproto.Predicate_passwordKdfAlgoUnknown:
		// remove the password
		_, _ = DB.Exec(ctx, "delete from archer_password where user_id = ?", userId)
		_, _ = DB.Exec(ctx, "delete from archer_srp where user_id = ?", userId)
		return "", nil
	case algo != nil:
		if !bytes.Equal(algo.GetSalt2(), algoSalt2) || algo.GetG() != algoG || !bytes.Equal(algo.GetP(), algoP) {
			return "", badRequest("NEW_SETTINGS_INVALID")
		}
		salt1 := algo.GetSalt1()
		if len(salt1) < 16 || len(salt1) > 64 || !bytes.Equal(salt1[:8], algoSalt1) {
			return "", ErrNewSaltInvalid
		}
		v := s.GetNewPasswordHash()
		if len(v) == 0 || len(v) > 256 {
			return "", ErrNewSettingsInvalid
		}
		hint := strings.TrimSpace(s.GetHint().GetValue())
		if len([]rune(hint)) > 64 {
			hint = string([]rune(hint)[:64])
		}
		if r == nil {
			_, err := DB.Exec(ctx, "insert into archer_password(user_id, salt1, v, hint, updated) values (?, ?, ?, ?, ?)", userId, salt1, v, hint, now)
			if err != nil {
				return "", err
			}
		} else {
			_, _ = DB.Exec(ctx, "update archer_password set salt1 = ?, v = ?, hint = ?, reset_date = 0, updated = ? where user_id = ?", salt1, v, hint, now, userId)
		}
		_, _ = DB.Exec(ctx, "delete from archer_srp where user_id = ?", userId)
	default:
		if r == nil {
			return "", ErrPasswordMissing
		}
		if s.GetHint() != nil {
			_, _ = DB.Exec(ctx, "update archer_password set hint = ? where user_id = ?", strings.TrimSpace(s.GetHint().GetValue()), userId)
		}
	}
	// the recovery email
	if e := s.GetEmail(); e != nil {
		email := strings.ToLower(strings.TrimSpace(e.GetValue()))
		if email == "" {
			_, _ = DB.Exec(ctx, "update archer_password set email = '', email_unconfirmed = '' where user_id = ?", userId)
			return "", nil
		}
		if !archermail.Valid(email) {
			return "", ErrEmailInvalid
		}
		if err := sendEmailCode(ctx, userId, email); err != nil {
			return "", err
		}
		_, _ = DB.Exec(ctx, "update archer_password set email_unconfirmed = ? where user_id = ?", email, userId)
		return email, nil
	}
	return "", nil
}

func sendEmailCode(ctx context.Context, userId int64, email string) error {
	if !archermail.Enabled() {
		return badRequest("EMAIL_NOT_ALLOWED")
	}
	code := archermail.NewCode(6)
	if err := archermail.SaveCode(ctx, userId, "pw_email", email, code); err != nil {
		if strings.HasPrefix(err.Error(), "FLOOD_WAIT_") {
			return status.Error(mtproto.ErrFlood, err.Error())
		}
		return err
	}
	return archermail.SendCodeKind(ctx, email, code, "recovery_setup")
}

// ConfirmEmail - account.confirmPasswordEmail
func ConfirmEmail(ctx context.Context, userId int64, code string) error {
	email, err := archermail.CheckCode(ctx, userId, "pw_email", code)
	if err != nil {
		if err.Error() == "CODE_EXPIRED" {
			return badRequest("CODE_EXPIRED")
		}
		return ErrCodeInvalid
	}
	_, _ = DB.Exec(ctx, "update archer_password set email = ?, email_unconfirmed = '' where user_id = ?", email, userId)
	return nil
}

func ResendEmail(ctx context.Context, userId int64) error {
	r := Get(ctx, userId)
	if r == nil || r.EmailUnconfirmed == "" {
		return badRequest("EMAIL_HASH_EXPIRED")
	}
	return sendEmailCode(ctx, userId, r.EmailUnconfirmed)
}

func CancelEmail(ctx context.Context, userId int64) {
	_, _ = DB.Exec(ctx, "update archer_password set email_unconfirmed = '' where user_id = ?", userId)
}

// Settings - account.getPasswordSettings (after the password check)
func Settings(ctx context.Context, userId int64, cur *mtproto.InputCheckPasswordSRP) (*mtproto.Account_PasswordSettings, error) {
	if err := Check(ctx, userId, cur); err != nil {
		return nil, err
	}
	ps := &mtproto.Account_PasswordSettings{}
	if r := Get(ctx, userId); r != nil && r.Email != "" {
		ps.Email = wrapperspb.String(r.Email)
	}
	return mtproto.MakeTLAccountPasswordSettings(ps).To_Account_PasswordSettings(), nil
}

// RequestRecovery - auth.requestPasswordRecovery: a code to the confirmed recovery email
func RequestRecovery(ctx context.Context, userId int64) (string, error) {
	r := Get(ctx, userId)
	if r == nil {
		return "", ErrPasswordMissing
	}
	if r.Email == "" || !archermail.Enabled() {
		return "", ErrRecoveryNA
	}
	code := archermail.NewCode(6)
	if err := archermail.SaveCode(ctx, userId, "pw_recover", r.Email, code); err != nil {
		if strings.HasPrefix(err.Error(), "FLOOD_WAIT_") {
			return "", status.Error(mtproto.ErrFlood, err.Error())
		}
		return "", err
	}
	if err := archermail.SendCodeKind(ctx, r.Email, code, "recovery"); err != nil {
		return "", err
	}
	return archermail.Pattern(r.Email), nil
}

// PeekRecovery - auth.checkRecoveryPassword: is the code right (without using it up)
func PeekRecovery(ctx context.Context, userId int64, code string) bool {
	return archermail.PeekCode(ctx, userId, "pw_recover", code)
}

// Recover - auth.recoverPassword: the code removes the password (or sets new settings)
func Recover(ctx context.Context, userId int64, code string, s *mtproto.Account_PasswordInputSettings) error {
	if _, err := archermail.CheckCode(ctx, userId, "pw_recover", code); err != nil {
		return ErrCodeInvalid
	}
	_, _ = DB.Exec(ctx, "delete from archer_password where user_id = ?", userId)
	_, _ = DB.Exec(ctx, "delete from archer_srp where user_id = ?", userId)
	_, _ = DB.Exec(ctx, "delete from archer_password_attempt where user_id = ?", userId)
	if s != nil && s.GetNewAlgo() != nil && s.GetNewAlgo().GetPredicateName() != mtproto.Predicate_passwordKdfAlgoUnknown {
		if _, err := Update(ctx, userId, nil, s); err != nil {
			return err
		}
	}
	return nil
}

// Reset - account.resetPassword without the password: possible 7 days after the request
func Reset(ctx context.Context, userId int64) *mtproto.Account_ResetPasswordResult {
	r := Get(ctx, userId)
	now := time.Now().Unix()
	if r == nil {
		return mtproto.MakeTLAccountResetPasswordOk(nil).To_Account_ResetPasswordResult()
	}
	if r.ResetDate > 0 && now >= r.ResetDate {
		_, _ = DB.Exec(ctx, "delete from archer_password where user_id = ?", userId)
		_, _ = DB.Exec(ctx, "delete from archer_srp where user_id = ?", userId)
		return mtproto.MakeTLAccountResetPasswordOk(nil).To_Account_ResetPasswordResult()
	}
	if r.ResetDate == 0 {
		r.ResetDate = now + ResetWaitPeriod
		_, _ = DB.Exec(ctx, "update archer_password set reset_date = ? where user_id = ?", r.ResetDate, userId)
	}
	return mtproto.MakeTLAccountResetPasswordRequestedWait(&mtproto.Account_ResetPasswordResult{UntilDate: int32(r.ResetDate)}).To_Account_ResetPasswordResult()
}

func DeclineReset(ctx context.Context, userId int64) {
	_, _ = DB.Exec(ctx, "update archer_password set reset_date = 0 where user_id = ?", userId)
}

// DhPrime / DhG - the 2048-bit safe prime and generator of the DH exchange (calls, secret chats; same as Telegram's)
func DhPrime() []byte { return append([]byte{}, algoP...) }
func DhG() int32       { return algoG }
