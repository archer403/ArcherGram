package core

import (
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// archerGiftsCount - number of gifts on a profile (ArcherGram gifts module), so the client shows the "Gifts" tab.
// Hidden (unsaved) gifts are counted only for the owner himself.
func (c *UsersCore) archerGiftsCount(ownerId int64) *wrapperspb.Int32Value {
	if c.svcCtx.Dao.DB == nil {
		return nil
	}
	q := "select count(*) c from archer_saved_gifts where owner_id = ?"
	if ownerId != c.MD.UserId {
		q += " and unsaved = 0"
	}
	var r struct {
		C int32 `db:"c"`
	}
	if err := c.svcCtx.Dao.DB.QueryRowPartial(c.ctx, &r, q, ownerId); err != nil || r.C == 0 {
		return nil
	}
	return wrapperspb.Int32(r.C)
}
