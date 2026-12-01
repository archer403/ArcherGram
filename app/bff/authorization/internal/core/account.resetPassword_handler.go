package core

import (
	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/teamgram-server/app/archerpw"
)

// AccountResetPassword - reset of a forgotten cloud password without the recovery email: 7 days after the request
func (c *AuthorizationCore) AccountResetPassword(in *mtproto.TLAccountResetPassword) (*mtproto.Account_ResetPasswordResult, error) {
	if c.MD.UserId == 0 {
		return nil, mtproto.ErrAuthKeyUnregistered
	}
	return archerpw.Reset(c.ctx, c.MD.UserId), nil
}
