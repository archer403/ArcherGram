// Copyright 2022 Teamgram Authors
//  All rights reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//   http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
//
// Author: teamgramio (teamgram.io@gmail.com)
//

package core

import (
	"fmt"

	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/teamgram-server/app/archerpw"
	"github.com/teamgram/teamgram-server/app/bff/configuration/apphook"
	"google.golang.org/grpc/status"
)

// AccountDeleteAccount
// account.deleteAccount#a2c0cf74 flags:# reason:string password:flags.0?InputCheckPasswordSRP = Bool;
// ArcherGram, like Telegram (core.telegram.org/api/account-deletion):
//   - no cloud password, or the right one: the account is deleted at once;
//   - a cloud password but none given ("forgot password" -> reset): the deletion waits a week (2FA_CONFIRM_WAIT_<sec>),
//     after the week the same call deletes the account; logging in with the password cancels the wait.
func (c *AccountCore) AccountDeleteAccount(in *mtproto.TLAccountDeleteAccount) (*mtproto.Bool, error) {
	uid := c.MD.UserId
	if uid == 0 {
		return nil, mtproto.ErrAuthKeyUnregistered
	}
	if archerpw.Has(c.ctx, uid) {
		if pw := in.GetPassword(); pw != nil && pw.GetPredicateName() == mtproto.Predicate_inputCheckPasswordSRP {
			if err := archerpw.Check(c.ctx, uid, pw); err != nil {
				return nil, err
			}
		} else if apphook.AccountResetWait != nil {
			if left := apphook.AccountResetWait(c.ctx, uid); left > 0 {
				return nil, status.Error(420, fmt.Sprintf("2FA_CONFIRM_WAIT_%d", left))
			}
		}
	}
	if apphook.DeleteAccount == nil {
		return nil, mtproto.ErrInternalServerError
	}
	if err := apphook.DeleteAccount(c.ctx, uid, in.GetReason()); err != nil {
		c.Logger.Errorf("account.deleteAccount - error: %v", err)
		return nil, mtproto.ErrInternalServerError
	}
	return mtproto.BoolTrue, nil
}
