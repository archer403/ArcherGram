package core

import (
	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/teamgram-server/app/messenger/sync/sync"
	userpb "github.com/teamgram/teamgram-server/app/service/biz/user/user"
)

// archerEditTarget - ArcherGram: photos.uploadProfilePhoto / photos.updateProfilePhoto with the `bot` field, like
// Telegram: the creator of a bot (and the owner accounts for system bots and the service notifications account 777000)
// changes the bot's photo. Returns 0 when the request is for the user's own profile.
func (c *UserChannelProfilesCore) archerEditTarget(bot *mtproto.InputUser) (int64, error) {
	if bot == nil || bot.GetPredicateName() == mtproto.Predicate_inputUserEmpty || bot.GetPredicateName() == mtproto.Predicate_inputUserSelf {
		return 0, nil
	}
	botId := bot.GetUserId()
	if botId == 0 || botId == c.MD.UserId {
		return 0, nil
	}
	u, err := c.svcCtx.Dao.UserClient.UserGetImmutableUser(c.ctx, &userpb.TLUserGetImmutableUser{Id: botId})
	if err != nil || u == nil || !u.ArcherCanEdit(c.MD.UserId) {
		return 0, mtproto.ErrPeerIdInvalid
	}
	return botId, nil
}

// archerPushEdited - sends the edited bot / service account to the editor's devices
func (c *UserChannelProfilesCore) archerPushEdited(targetId int64) {
	u, err := c.svcCtx.Dao.UserClient.UserGetImmutableUser(c.ctx, &userpb.TLUserGetImmutableUser{Id: targetId})
	if err != nil || u == nil {
		return
	}
	_, _ = c.svcCtx.Dao.SyncClient.SyncPushUpdates(c.ctx, &sync.TLSyncPushUpdates{
		UserId: c.MD.UserId,
		Updates: mtproto.MakeUpdatesByUpdatesUsers(
			[]*mtproto.User{u.ToUser(c.MD.UserId)},
			mtproto.MakeTLUpdateUser(&mtproto.Update{UserId: targetId}).To_Update()),
	})
}
