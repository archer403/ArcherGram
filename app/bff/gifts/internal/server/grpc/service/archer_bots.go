package service

// ArcherGram: editing a bot from its profile like in Telegram (the pencil on the bot's profile -> name, about,
// description, photo). Only the bot's creator may do it; system bots (BotFather, support - creator 0) and the
// service notifications account 777000 are edited by the owner accounts.

import (
	"context"
	"sync"
	"time"

	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/proto/mtproto/rpc/metadata"
	"github.com/zeromicro/go-zero/core/logx"
)

var archerOwners struct {
	sync.RWMutex
	ids map[int64]bool
}

// ownerCacheLoop keeps the owner accounts in memory for mtproto.ArcherOwnerCheck (used when users are sent to clients)
func (s *Service) ownerCacheLoop() {
	mtproto.ArcherOwnerCheck = func(userId int64) bool {
		archerOwners.RLock()
		defer archerOwners.RUnlock()
		return archerOwners.ids[userId]
	}
	for {
		var rows []struct {
			Id int64 `db:"id"`
		}
		if err := s.db().QueryRowsPartial(context.Background(), &rows, ownerSQL); err == nil {
			m := make(map[int64]bool, len(rows))
			for _, r := range rows {
				m[r.Id] = true
			}
			archerOwners.Lock()
			archerOwners.ids = m
			archerOwners.Unlock()
		}
		time.Sleep(time.Minute)
	}
}

// canEditBot - the same rule as mtproto.ImmutableUser.ArcherCanEdit, checked against the database
func (s *Service) canEditBot(ctx context.Context, userId, botId int64) bool {
	if botId == 777000 {
		return s.isOwner(ctx, userId)
	}
	var sup struct {
		S int32 `db:"support"`
	}
	if err := s.db().QueryRowPartial(ctx, &sup, "select support from users where id = ? limit 1", botId); err == nil && sup.S != 0 {
		return s.isOwner(ctx, userId) // the Volunteer Support account
	}
	var b struct {
		Creator int64 `db:"creator_user_id"`
	}
	if err := s.db().QueryRowPartial(ctx, &b, "select creator_user_id from bots where bot_id = ? limit 1", botId); err != nil {
		return false
	}
	if b.Creator == 0 {
		return s.isOwner(ctx, userId)
	}
	return b.Creator == userId
}

// BotsSetBotInfo
// bots.setBotInfo#10cf3123 flags:# bot:flags.2?InputUser lang_code:string name:flags.3?string about:flags.0?string description:flags.1?string = Bool;
func (s *Service) BotsSetBotInfo(ctx context.Context, in *mtproto.TLBotsSetBotInfo) (*mtproto.Bool, error) {
	md := metadata.RpcMetadataFromIncoming(ctx)
	botId := in.GetBot().GetUserId()
	if botId == 0 || !s.canEditBot(ctx, md.UserId, botId) {
		return nil, mtproto.ErrPeerIdInvalid
	}
	if v := in.GetName(); v != nil {
		if l := len([]rune(v.GetValue())); l == 0 || l > 64 {
			return nil, mtproto.ErrFirstnameInvalid
		}
		_, _ = s.db().Exec(ctx, "update users set first_name = ? where id = ?", v.GetValue(), botId)
	}
	if v := in.GetAbout(); v != nil {
		if len([]rune(v.GetValue())) > 120 {
			return nil, mtproto.ErrAboutTooLong
		}
		_, _ = s.db().Exec(ctx, "update users set about = ? where id = ?", v.GetValue(), botId)
	}
	if v := in.GetDescription(); v != nil && botId != 777000 && !s.isSupportAccount(ctx, botId) {
		if len([]rune(v.GetValue())) > 512 {
			return nil, mtproto.ErrAboutTooLong
		}
		_, _ = s.db().Exec(ctx, "update bots set description = ?, bot_info_version = bot_info_version + 1 where bot_id = ?", v.GetValue(), botId)
	}
	s.flushUser(ctx, botId)
	logx.Infof("archergram: user %d edited bot %d", md.UserId, botId)
	return mtproto.BoolTrue, nil
}

func (s *Service) isSupportAccount(ctx context.Context, id int64) bool {
	var sup struct {
		S int32 `db:"support"`
	}
	return s.db().QueryRowPartial(ctx, &sup, "select support from users where id = ? limit 1", id) == nil && sup.S != 0
}
