package core

import (
	"github.com/teamgram/proto/mtproto"
)

// AccountVerifyEmail32DA4CF
// account.verifyEmail#32da4cf purpose:EmailVerifyPurpose verification:EmailVerification = account.EmailVerified;
func (c *AuthorizationCore) AccountVerifyEmail32DA4CF(in *mtproto.TLAccountVerifyEmail32DA4CF) (*mtproto.Account_EmailVerified, error) {
	email, err := c.archerVerifyLoginEmail(in.GetPurpose(), in.GetVerification())
	if err != nil {
		return nil, err
	}
	return mtproto.MakeTLAccountEmailVerified(&mtproto.Account_EmailVerified{Email: email}).To_Account_EmailVerified(), nil
}
