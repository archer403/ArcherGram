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
	"github.com/teamgram/proto/mtproto"
	userpb "github.com/teamgram/teamgram-server/app/service/biz/user/user"
)

// ArcherGram: the official bots, shown as the suggestions row when the chat search is opened
var archerOfficialBots = []string{"VerifyBot", "SpamBot", "PremiumBot", "BotFather", "ArcherMarketBot", "ArcherIDBot"}

// ContactsGetTopPeers
// contacts.getTopPeers#973478b6 flags:# correspondents:flags.0?true bots_pm:flags.1?true bots_inline:flags.2?true phone_calls:flags.3?true forward_users:flags.4?true forward_chats:flags.5?true groups:flags.10?true channels:flags.15?true offset:int limit:int hash:long = contacts.TopPeers;
func (c *ContactsCore) ContactsGetTopPeers(in *mtproto.TLContactsGetTopPeers) (*mtproto.Contacts_TopPeers, error) {
	topPeers := mtproto.MakeTLContactsTopPeers(&mtproto.Contacts_TopPeers{
		Categories: []*mtproto.TopPeerCategoryPeers{},
		Chats:      []*mtproto.Chat{},
		Users:      []*mtproto.User{},
	}).To_Contacts_TopPeers()

	if !in.GetCorrespondents() || in.GetOffset() > 0 {
		return topPeers, nil
	}

	var ids []int64
	for _, name := range archerOfficialBots {
		peer, err := c.svcCtx.Dao.UserClient.UserResolveUsername(c.ctx, &userpb.TLUserResolveUsername{Username: name})
		if err != nil || peer.GetUserId() == 0 || peer.GetUserId() == c.MD.UserId {
			continue
		}
		ids = append(ids, peer.GetUserId())
	}
	if len(ids) == 0 {
		return topPeers, nil
	}

	users, err := c.svcCtx.UserClient.UserGetMutableUsers(c.ctx, &userpb.TLUserGetMutableUsers{
		Id: append([]int64{c.MD.UserId}, ids...),
		To: []int64{c.MD.UserId},
	})
	if err != nil {
		c.Logger.Errorf("contacts.getTopPeers - getMutableUsers error: %v", err)
		return topPeers, nil
	}

	peers := make([]*mtproto.TopPeer, 0, len(ids))
	for i, id := range ids {
		peers = append(peers, mtproto.MakeTLTopPeer(&mtproto.TopPeer{
			Peer:   mtproto.MakePeerUser(id),
			Rating: float64(len(ids) - i),
		}).To_TopPeer())
	}
	topPeers.Categories = append(topPeers.Categories, mtproto.MakeTLTopPeerCategoryPeers(&mtproto.TopPeerCategoryPeers{
		Category: mtproto.MakeTLTopPeerCategoryCorrespondents(nil).To_TopPeerCategory(),
		Count:    int32(len(peers)),
		Peers:    peers,
	}).To_TopPeerCategoryPeers())
	topPeers.Users = users.GetUserListByIdList(c.MD.UserId, ids...)

	return topPeers, nil
}
