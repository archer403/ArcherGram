// Package archerpaid - paid messages ("Messages for Stars", privacy setting "Сообщения за звёзды").
// A user sets a price in Stars; everyone who is not in the user's contacts (and not in the free-sending
// exceptions) pays that price for every message. The sender's Stars go to the recipient (85%, like Telegram).
// The database is set by the gifts service (bff process); the price list is cached in memory for the user objects.
package archerpaid

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/teamgram/marmota/pkg/stores/sqlx"
	"github.com/teamgram/proto/mtproto"
	"github.com/zeromicro/go-zero/core/logx"
	"google.golang.org/grpc/status"
)

// ReceiverShare - the part of the price the recipient gets (percent)
const ReceiverShare = 85

var (
	DB     *sqlx.DB
	once   sync.Once
	prices atomic.Value // map[int64]int64: user -> price in Stars
)

// Start - tables, the price cache and the mtproto hook (every service that builds user objects calls it)
func Start(db *sqlx.DB) {
	if db == nil {
		return
	}
	once.Do(func() {
		DB = db
		ctx := context.Background()
		_, _ = db.Exec(ctx, `create table if not exists archer_paid_msg(user_id bigint primary key, stars bigint not null default 0, updated bigint not null default 0)`)
		_, _ = db.Exec(ctx, `create table if not exists archer_paid_free(user_id bigint not null, free_user_id bigint not null, primary key(user_id, free_user_id))`)
		prices.Store(map[int64]int64{})
		load()
		mtproto.ArcherPaidStars = Price
		go func() {
			for {
				time.Sleep(20 * time.Second)
				load()
			}
		}()
	})
}

func load() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var rows []struct {
		UserId int64 `db:"user_id"`
		Stars  int64 `db:"stars"`
	}
	if err := DB.QueryRowsPartial(ctx, &rows, "select user_id, stars from archer_paid_msg where stars > 0"); err != nil {
		return
	}
	m := make(map[int64]int64, len(rows))
	for _, r := range rows {
		m[r.UserId] = r.Stars
	}
	prices.Store(m)
}

// Price - the price a user asked for his messages (0 = free), from the memory cache
func Price(userId int64) int64 {
	m, _ := prices.Load().(map[int64]int64)
	return m[userId]
}

// SetPrice - saves the price of a user (0 turns it off)
func SetPrice(ctx context.Context, userId, stars int64) {
	if DB == nil {
		return
	}
	if stars < 0 {
		stars = 0
	}
	if _, err := DB.Exec(ctx, "insert into archer_paid_msg(user_id, stars, updated) values (?, ?, ?) on duplicate key update stars = values(stars), updated = values(updated)",
		userId, stars, time.Now().Unix()); err != nil {
		logx.WithContext(ctx).Errorf("archerpaid: set price: %v", err)
		return
	}
	m, _ := prices.Load().(map[int64]int64)
	n := make(map[int64]int64, len(m)+1)
	for k, v := range m {
		n[k] = v
	}
	if stars > 0 {
		n[userId] = stars
	} else {
		delete(n, userId)
	}
	prices.Store(n)
}

// exempt - does the recipient let the sender write for free (contacts, the exceptions list, service accounts)
func exempt(ctx context.Context, sender, receiver int64) bool {
	if sender == receiver || sender < 1000 || sender == 777000 {
		return true
	}
	var one []struct {
		N int `db:"n"`
	}
	_ = DB.QueryRowsPartial(ctx, &one, "select 1 as n from user_contacts where owner_user_id = ? and contact_user_id = ? and is_deleted = 0 limit 1", receiver, sender)
	if len(one) > 0 {
		return true
	}
	one = nil
	_ = DB.QueryRowsPartial(ctx, &one, "select 1 as n from archer_paid_free where user_id = ? and free_user_id = ? limit 1", receiver, sender)
	return len(one) > 0
}

// Required - how many Stars the sender has to pay to write to the receiver (0 = free)
func Required(ctx context.Context, sender, receiver int64) int64 {
	if DB == nil {
		return 0
	}
	price := Price(receiver)
	if price <= 0 || exempt(ctx, sender, receiver) {
		return 0
	}
	return price
}

// Charge - takes price Stars from the sender and gives the recipient his 85% (both lines go to the Stars history)
func Charge(ctx context.Context, sender, receiver, price int64) error {
	if DB == nil || price <= 0 {
		return nil
	}
	res, err := DB.Exec(ctx, "update archer_stars_balance set balance = balance - ? where user_id = ? and balance >= ?", price, sender, price)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return status.Error(mtproto.ErrBadRequest, "BALANCE_TOO_LOW")
	}
	get := price * ReceiverShare / 100
	if _, err = DB.Exec(ctx, "insert into archer_stars_balance(user_id, balance) values (?, ?) on duplicate key update balance = balance + ?", receiver, get, get); err != nil {
		// give the sender his Stars back: the recipient was not paid
		_, _ = DB.Exec(ctx, "update archer_stars_balance set balance = balance + ? where user_id = ?", price, sender)
		return err
	}
	now := time.Now().Unix()
	_, _ = DB.Exec(ctx, "insert into archer_stars_tx(user_id, peer_id, amount, ton, kind, title, gift_id, date) values (?, ?, ?, 0, 'paid_message', 'Paid message', 0, ?)", sender, receiver, -price, now)
	_, _ = DB.Exec(ctx, "insert into archer_stars_tx(user_id, peer_id, amount, ton, kind, title, gift_id, date) values (?, ?, ?, 0, 'paid_message', 'Paid message', 0, ?)", receiver, sender, get, now)
	return nil
}

// AddFree / RemoveFree - the "free sending" exceptions of a user
func AddFree(ctx context.Context, userId, free int64) {
	if DB != nil {
		_, _ = DB.Exec(ctx, "insert ignore into archer_paid_free(user_id, free_user_id) values (?, ?)", userId, free)
	}
}

func RemoveFree(ctx context.Context, userId, free int64) {
	if DB != nil {
		_, _ = DB.Exec(ctx, "delete from archer_paid_free where user_id = ? and free_user_id = ?", userId, free)
	}
}
