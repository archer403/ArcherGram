// Copyright 2025 Teamgram Authors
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
	"github.com/teamgram/teamgram-server/app/archerpaid"
	"github.com/teamgram/proto/mtproto"
)

// UsersGetRequirementsToContact
// users.getRequirementsToContact#d89a83a3 id:Vector<InputUser> = Vector<RequirementToContact>;
func (c *PrivacySettingsCore) UsersGetRequirementsToContact(in *mtproto.TLUsersGetRequirementsToContact) (*mtproto.Vector_RequirementToContact, error) {
	// ArcherGram: paid messages - a non-contact has to pay the price the user asked; contacts write for free
	list := make([]*mtproto.RequirementToContact, 0, len(in.Id))
	for _, iu := range in.Id {
		peer := mtproto.FromInputUser(c.MD.UserId, iu)
		if v := archerpaid.Required(c.ctx, c.MD.UserId, peer.PeerId); v > 0 {
			list = append(list, mtproto.MakeTLRequirementToContactPaidMessages(&mtproto.RequirementToContact{StarsAmount: v}).To_RequirementToContact())
		} else {
			list = append(list, mtproto.MakeTLRequirementToContactEmpty(nil).To_RequirementToContact())
		}
	}
	return &mtproto.Vector_RequirementToContact{Datas: list}, nil
}
