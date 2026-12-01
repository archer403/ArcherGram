// Package archerbadge keeps the ArcherGram badges (archer_user_badge: user_id -> custom emoji icon) in memory
// and hands them to mtproto.ArcherBadgeIcon, so every user object a service builds carries
// bot_verification_icon - the icon the apps draw before the name in the chat list, the chat header and the profile.
// Started by every service that builds user objects for clients (bff, msg, biz).
package archerbadge

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/teamgram/marmota/pkg/stores/sqlx"
	"github.com/teamgram/proto/mtproto"
)

var (
	once  sync.Once
	icons  atomic.Value // map[int64]int64
	frozen atomic.Value // map[int64]bool - the frozen accounts (others see "Аккаунт заморожен")
)

// Start - loads the badges now and refreshes them every 30 seconds
func Start(db *sqlx.DB) {
	if db == nil {
		return
	}
	once.Do(func() {
		icons.Store(map[int64]int64{})
		frozen.Store(map[int64]bool{})
		load(db)
		mtproto.ArcherBadgeIcon = Icon
		mtproto.ArcherFrozen = Frozen
		go func() {
			for {
				time.Sleep(30 * time.Second)
				load(db)
			}
		}()
	})
}

func load(db *sqlx.DB) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var rows []struct {
		UserId int64 `db:"user_id"`
		Icon   int64 `db:"icon"`
	}
	if err := db.QueryRowsPartial(ctx, &rows, "select user_id, icon from archer_user_badge where icon <> 0"); err != nil {
		return // the table is created by the gifts service; until then there are no badges
	}
	m := make(map[int64]int64, len(rows))
	for _, r := range rows {
		m[r.UserId] = r.Icon
	}
	icons.Store(m)
	var fr []struct {
		UserId int64 `db:"user_id"`
	}
	if err := db.QueryRowsPartial(ctx, &fr, "select user_id from archer_frozen where until_date > unix_timestamp()"); err == nil {
		f := make(map[int64]bool, len(fr))
		for _, r := range fr {
			f[r.UserId] = true
		}
		frozen.Store(f)
	}
}

// Frozen - the account is frozen now
func Frozen(userId int64) bool {
	m, _ := frozen.Load().(map[int64]bool)
	return m[userId]
}

// Icon - the badge icon of a user (0 = none)
func Icon(userId int64) int64 {
	m, _ := icons.Load().(map[int64]int64)
	return m[userId]
}

// Refresh - reload right away (after a badge is given or taken)
func Refresh(db *sqlx.DB) { load(db) }
