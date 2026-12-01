package core

import (
	"github.com/teamgram/proto/mtproto"
)

// AccountVerifyEmailECBA39DB - the older layer's account.verifyEmail email:string code:string = Bool
func (c *AuthorizationCore) AccountVerifyEmailECBA39DB(in *mtproto.TLAccountVerifyEmailECBA39DB) (*mtproto.Bool, error) {
	purpose := mtproto.MakeTLEmailVerifyPurposeLoginChange(nil).To_EmailVerifyPurpose()
	v := mtproto.MakeTLEmailVerificationCode(&mtproto.EmailVerification{Code: in.GetCode()}).To_EmailVerification()
	if _, err := c.archerVerifyLoginEmail(purpose, v); err != nil {
		return nil, err
	}
	return mtproto.BoolTrue, nil
}
