package service

// The last message a server-side bot (BotFather, ID bot, Volunteer Support) has handled, kept in archer_kv,
// so a restart neither skips messages that came in meanwhile nor answers old ones again.

import (
	"context"
	"fmt"
	"strconv"
)

func (s *Service) botCursor(ctx context.Context, botId int64) int64 {
	var r struct {
		V string `db:"v"`
	}
	if err := s.db().QueryRowPartial(ctx, &r, "select v from archer_kv where k = ? limit 1", fmt.Sprintf("bot_last:%d", botId)); err == nil && r.V != "" {
		if n, err := strconv.ParseInt(r.V, 10, 64); err == nil {
			return n
		}
	}
	var last struct {
		Id int64 `db:"id"`
	}
	_ = s.db().QueryRowPartial(ctx, &last, "select coalesce(max(id), 0) id from messages where user_id = ?", botId)
	return last.Id
}

func (s *Service) saveBotCursor(ctx context.Context, botId, lastId int64) {
	_, _ = s.db().Exec(ctx, "replace into archer_kv(k, v) values (?, ?)", fmt.Sprintf("bot_last:%d", botId), strconv.FormatInt(lastId, 10))
}
