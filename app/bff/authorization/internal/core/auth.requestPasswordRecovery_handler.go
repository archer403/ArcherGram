package core

import (
	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/teamgram-server/app/archerpw"
)

// AuthRequestPasswordRecovery - a code to the recovery email of the cloud password
func (c *AuthorizationCore) AuthRequestPasswordRecovery(in *mtproto.TLAuthRequestPasswordRecovery) (*mtproto.Auth_PasswordRecovery, error) {
	if c.MD.UserId == 0 {
		return nil, mtproto.ErrAuthKeyUnregistered
	}
	pattern, err := archerpw.RequestRecovery(c.ctx, c.MD.UserId)
	if err != nil {
		return nil, err
	}
	return mtproto.MakeTLAuthPasswordRecovery(&mtproto.Auth_PasswordRecovery{EmailPattern: pattern}).To_Auth_PasswordRecovery(), nil
}
