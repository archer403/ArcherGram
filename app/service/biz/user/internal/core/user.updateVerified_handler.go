/*
 * Created from 'scheme.tl' by 'mtprotoc'
 *
 * Copyright (c) 2021-present,  Teamgram Studio (https://teamgram.io).
 *  All rights reserved.
 *
 * Author: teamgramio (teamgram.io@gmail.com)
 */

package core

import (
	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/teamgram-server/app/service/biz/user/user"
)

// UserUpdateVerified
// user.updateVerified user_id:long verified:Bool = Bool;
func (c *UserCore) UserUpdateVerified(in *user.TLUserUpdateVerified) (*mtproto.Bool, error) {
	// ArcherGram: through the cache, otherwise the cached user_data keeps the old flag and nobody sees the badge
	ok := c.svcCtx.Dao.UpdateUserVerified(c.ctx, in.UserId, mtproto.FromBool(in.Verified))
	return mtproto.ToBool(ok), nil
}
