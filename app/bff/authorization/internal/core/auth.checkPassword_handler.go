package core

import (
	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/teamgram-server/app/archerpw"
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
