// ArcherGram: login email (see app/archermail)

package core

import (
	"strings"

	"google.golang.org/grpc/status"

	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/teamgram-server/app/archermail"
	"github.com/teamgram/teamgram-server/app/archerpw"
)

// AccountSendVerifyEmailCode
// account.sendVerifyEmailCode#98e037bb purpose:EmailVerifyPurpose email:string = account.SentEmailCode;
func (c *AuthorizationCore) AccountSendVerifyEmailCode(in *mtproto.TLAccountSendVerifyEmailCode) (*mtproto.Account_SentEmailCode, error) {
	if c.MD == nil || c.MD.UserId == 0 || in.GetPurpose().GetPredicateName() != mtproto.Predicate_emailVerifyPurposeLoginChange {
		return nil, status.Error(mtproto.ErrBadRequest, "EMAIL_NOT_ALLOWED")
	}
	if !archermail.Enabled() {
		return nil, status.Error(mtproto.ErrBadRequest, "EMAIL_NOT_ALLOWED")
	}
	// ArcherGram: a new session cannot change the login email for 7 days
	if c.MD != nil && c.MD.UserId != 0 && in.GetPurpose().GetPredicateName() == mtproto.Predicate_emailVerifyPurposeLoginChange {
		if err := archerpw.FreshPasswordError(c.ctx, c.MD.UserId, c.MD.PermAuthKeyId); err != nil {
			return nil, err
		}
	}
	email := strings.ToLower(strings.TrimSpace(in.GetEmail()))
	if !archermail.Valid(email) {
		return nil, status.Error(mtproto.ErrBadRequest, "EMAIL_INVALID")
	}
	code := archermail.NewCode(6)
	if err := archermail.SaveCode(c.ctx, c.MD.UserId, "login_change", email, code); err != nil {
		if strings.HasPrefix(err.Error(), "FLOOD_WAIT_") {
			return nil, mtproto.NewErrFloodWaitX(30)
		}
		return nil, mtproto.ErrInternalServerError
	}
	if err := archermail.SendCode(c.ctx, email, code, "setup"); err != nil {
		c.Logger.Errorf("account.sendVerifyEmailCode: %v", err)
		return nil, status.Error(mtproto.ErrBadRequest, "EMAIL_INVALID")
	}
	return mtproto.MakeTLAccountSentEmailCode(&mtproto.Account_SentEmailCode{EmailPattern: archermail.Pattern(email), Length: 6}).To_Account_SentEmailCode(), nil
}

// archerVerifyLoginEmail - checks the code and links the email
func (c *AuthorizationCore) archerVerifyLoginEmail(purpose *mtproto.EmailVerifyPurpose, v *mtproto.EmailVerification) (string, error) {
	if c.MD == nil || c.MD.UserId == 0 || purpose.GetPredicateName() != mtproto.Predicate_emailVerifyPurposeLoginChange {
		return "", status.Error(mtproto.ErrBadRequest, "EMAIL_NOT_ALLOWED")
	}
	if v.GetPredicateName() != mtproto.Predicate_emailVerificationCode {
		return "", status.Error(mtproto.ErrBadRequest, "EMAIL_TOKEN_INVALID")
	}
	email, err := archermail.CheckCode(c.ctx, c.MD.UserId, "login_change", v.GetCode())
	if err != nil {
		if err.Error() == "CODE_EXPIRED" {
			return "", status.Error(mtproto.ErrBadRequest, "EMAIL_VERIFY_EXPIRED")
		}
		return "", status.Error(mtproto.ErrBadRequest, "CODE_INVALID")
	}
	if err = archermail.SetLoginEmail(c.ctx, c.MD.UserId, email); err != nil {
		return "", mtproto.ErrInternalServerError
	}
	return email, nil
}
