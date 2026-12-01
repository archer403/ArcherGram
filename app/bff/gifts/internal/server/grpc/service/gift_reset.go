package service

// One-time reset of the gift catalogue (2026-11-15, asked by the owner): every old gift is removed - from the catalogue
// and from all accounts - and the catalogue is rebuilt:
//  - 42 regular gifts of the GiftChanges emoji pack, up to 250 Stars, not upgradable;
//  - 124 collectible Telegram gifts (GiftChanges API, real models / symbols / backdrops on upgrade), over 250 Stars.
// A backup of the gift tables is taken on the host before this version is deployed. Runs once (archer_kv flag).

import (
	"context"
	"time"

	"github.com/zeromicro/go-zero/core/logx"
)

const giftResetFlag = "gift_reset_2026_11_15"

// upgradableFrom - gifts that cost more than this become collectible (NFT) when upgraded
const upgradableFrom = 250

func (s *Service) giftCatalogReset() {
	time.Sleep(25 * time.Second)
	ctx := context.Background()
	var f struct {
		N int64 `db:"n"`
	}
	if err := s.db().QueryRowPartial(ctx, &f, "select count(*) n from archer_kv where k = ?", giftResetFlag); err != nil || f.N > 0 {
		return
	}
	// worn collectibles: take them off (status + cache)
	var wearers []struct {
		Id int64 `db:"user_id"`
	}
	_ = s.db().QueryRowsPartial(ctx, &wearers, "select distinct user_id from archer_user_collectible")
	for _, w := range wearers {
		_ = s.setStatusDocument(ctx, w.Id, 0, 0)
	}
	_, _ = s.db().Exec(ctx, "delete from archer_user_collectible")

	// the gifts of all accounts
	var owners []struct {
		Id int64 `db:"owner_id"`
	}
	_ = s.db().QueryRowsPartial(ctx, &owners, "select distinct owner_id from archer_saved_gifts")
	for _, q := range []string{"delete from archer_saved_gifts", "delete from archer_unique_gifts", "delete from archer_gift_history"} {
		if _, err := s.db().Exec(ctx, q); err != nil {
			logx.Errorf("gift reset: %s: %v", q, err)
			return
		}
	}

	// the catalogue: hide everything, then show the new set with its prices
	_, _ = s.db().Exec(ctx, "update archer_star_gifts set hidden = 1")
	for id, g := range resetRegular {
		_, _ = s.db().Exec(ctx, "update archer_star_gifts set hidden = 0, limited = 0, title = ?, stars = ?, convert_stars = ?, sort_order = ? where id = ?",
			g.Title+gcCredit, g.Stars, g.Stars*85/100, int(g.Stars), id)
	}
	for name, stars := range resetCollectible {
		_, _ = s.db().Exec(ctx, "update archer_star_gifts set hidden = 0, preview_only = 0, limited = 0, stars = ?, convert_stars = ? where source = ? and title = ?",
			stars, stars*85/100, gcSource, name+gcCredit)
	}
	// the old ArcherGram / emoji-pack gifts are removed for good (nobody owns them any more)
	_, _ = s.db().Exec(ctx, "delete from archer_star_gifts where hidden = 1 and source <> ?", gcSource)

	_, _ = s.db().Exec(ctx, "insert into archer_kv(k, v) values (?, ?)", giftResetFlag, time.Now().Format(time.RFC3339))
	for _, o := range owners {
		s.flushUser(ctx, o.Id)
	}
	var c struct {
		N int64 `db:"n"`
	}
	_ = s.db().QueryRowPartial(ctx, &c, "select count(*) n from archer_star_gifts where hidden = 0")
	logx.Infof("gift reset: done, %d gifts in the catalogue, %d accounts cleared, %d statuses taken off", c.N, len(owners), len(wearers))
}
