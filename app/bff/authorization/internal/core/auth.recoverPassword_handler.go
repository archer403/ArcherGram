package core

import (
	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/teamgram-server/app/archerpw"
)

// AuthRecoverPassword - the recovery code removes (or replaces) the cloud password; during a login it finishes the login
func (c *AuthorizationCore) AuthRecoverPassword(in *mtproto.TLAuthRecoverPassword) (*mtproto.Auth_Authorization, error) {
	if c.MD.UserId == 0 {
		return nil, mtproto.ErrAuthKeyUnregistered
	}
	if err := archerpw.Recover(c.ctx, c.MD.UserId, in.GetCode(), in.GetNewSettings()); err != nil {
		return nil, err
	}
	return c.archerLoginUser(c.MD.UserId)
}
