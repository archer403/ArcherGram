package core

// ArcherGram profile extras: the Stars rating (level) and the verification badge given in the admin panel.

import (
	"github.com/teamgram/teamgram-server/app/archerpaid"
	"github.com/teamgram/proto/mtproto"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// ArcherRatingLevels - stars needed for each level (index = level); shared with the admin panel
// (levels 1..10 as before; every level after the 10th costs 1 000 000 more stars, up to level 100)
var ArcherRatingLevels = archerBuildLevels()

func archerBuildLevels() []int64 {
	l := []int64{0, 1, 3000, 12000, 30000, 70000, 150000, 300000, 600000, 1000000, 2000000}
	for len(l) <= 100 {
		l = append(l, l[len(l)-1]+1000000)
	}
	return l
}

func archerLevel(stars int64) (level int32, cur int64, next *wrapperspb.Int64Value) {
	for i := len(ArcherRatingLevels) - 1; i >= 1; i-- {
		if stars >= ArcherRatingLevels[i] {
			level, cur = int32(i), ArcherRatingLevels[i]
			if i+1 < len(ArcherRatingLevels) {
				next = wrapperspb.Int64(ArcherRatingLevels[i+1])
			}
			return
		}
	}
	return 0, 0, wrapperspb.Int64(ArcherRatingLevels[1])
}

// archerRating - stars spent on gifts and upgrades + the bonus from the admin panel (like Telegram's rating)
func (c *UsersCore) archerRating(userId int64) *mtproto.StarsRating {
	if c.svcCtx.Dao.DB == nil {
		return nil
	}
	var r struct {
		S int64 `db:"s"`
	}
	_ = c.svcCtx.Dao.DB.QueryRowPartial(c.ctx, &r,
		"select coalesce((select -sum(amount) from archer_stars_tx where user_id = ? and ton = 0 and kind in ('gift', 'upgrade') and amount < 0), 0)"+
			" + coalesce((select rating_bonus from archer_user_extra where user_id = ?), 0) s", userId, userId)
	if r.S <= 0 {
		return nil
	}
	level, cur, next := archerLevel(r.S)
	return mtproto.MakeTLStarsRating(&mtproto.StarsRating{Level: level, CurrentLevelStars: cur, Stars: r.S, NextLevelStars: next}).To_StarsRating()
}

// archerBadge - "verified by ArcherGram" with the chosen icon
func (c *UsersCore) archerBadge(userId int64) *mtproto.BotVerification {
	if c.svcCtx.Dao.DB == nil {
		return nil
	}
	var b struct {
		Icon int64  `db:"icon"`
		Text string `db:"text"`
	}
	if err := c.svcCtx.Dao.DB.QueryRowPartial(c.ctx, &b, "select icon, text from archer_user_badge where user_id = ? limit 1", userId); err != nil || b.Icon == 0 {
		return nil
	}
	return mtproto.MakeTLBotVerification(&mtproto.BotVerification{
		BotId: 777000, Icon: b.Icon, Description_STRING: b.Text,
		Description_TEXTWITHENTITIES: mtproto.MakeTLTextWithEntities(&mtproto.TextWithEntities{Text: b.Text, Entities: []*mtproto.MessageEntity{}}).To_TextWithEntities(),
	}).To_BotVerification()
}

// archerPaid - the Stars the viewer must pay for a message to peer (nil: free for him, e.g. a contact)
func (c *UsersCore) archerPaid(peerId int64) *wrapperspb.Int64Value {
	if v := archerpaid.Required(c.ctx, c.MD.UserId, peerId); v > 0 {
		return wrapperspb.Int64(v)
	}
	return nil
}
