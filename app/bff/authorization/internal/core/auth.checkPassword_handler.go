package core

import (
	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/teamgram-server/app/archerpw"
	"github.com/teamgram/teamgram-server/app/bff/configuration/apphook"
	userpb "github.com/teamgram/teamgram-server/app/service/biz/user/user"
)

// AuthCheckPassword
// auth.checkPassword#d18b4d16 password:InputCheckPasswordSRP = auth.Authorization;
// ArcherGram: the SRP check of the cloud password, then the key is bound (the login finishes)
func (c *AuthorizationCore) AuthCheckPassword(in *mtproto.TLAuthCheckPassword) (*mtproto.Auth_Authorization, error) {
	if c.MD.UserId == 0 {
		return nil, mtproto.ErrAuthKeyUnregistered
	}
	if err := archerpw.Check(c.ctx, c.MD.UserId, in.GetPassword()); err != nil {
		return nil, err
	}
	// like Telegram: the owner proved the password, a pending account reset is cancelled
	if apphook.AccountResetCancel != nil {
		apphook.AccountResetCancel(c.ctx, c.MD.UserId)
	}
	return c.archerLoginUser(c.MD.UserId)
}

func (c *AuthorizationCore) archerLoginUser(userId int64) (*mtproto.Auth_Authorization, error) {
	user, err := c.svcCtx.Dao.UserClient.UserGetImmutableUser(c.ctx, &userpb.TLUserGetImmutableUser{Id: userId})
	if err != nil {
		c.Logger.Errorf("auth login - error: %v", err)
		return nil, err
	}
	return c.archerFinishLogin(user), nil
}
