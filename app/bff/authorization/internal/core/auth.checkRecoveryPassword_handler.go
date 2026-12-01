package core

import (
	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/teamgram-server/app/archerpw"
)

// AuthCheckRecoveryPassword - is the recovery code right
func (c *AuthorizationCore) AuthCheckRecoveryPassword(in *mtproto.TLAuthCheckRecoveryPassword) (*mtproto.Bool, error) {
	if c.MD.UserId == 0 {
		return nil, mtproto.ErrAuthKeyUnregistered
	}
	if !archerpw.PeekRecovery(c.ctx, c.MD.UserId, in.GetCode()) {
		return nil, archerpw.ErrCodeInvalid
	}
	return mtproto.BoolTrue, nil
}
