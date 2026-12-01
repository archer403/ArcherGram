package service

// One-off grant of every Telegram collection (GiftChanges catalogue) as a unique collectible: the rarest model of each gift,
// a chosen backdrop (e.g. "Black"), a symbol picked as in an upgrade. Requested by setting archer_kv
// "archer_grant_collection" = "<user id>:<backdrop name>"; the job runs, logs and removes the key.
// Gifts the user already has as a unique with that backdrop are skipped, so running it twice adds nothing.

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"strconv"
	"strings"
	"time"

	"github.com/zeromicro/go-zero/core/logx"
)

func (s *Service) grantCollectionLoop() {
	for {
		time.Sleep(30 * time.Second)
		ctx := context.Background()
		var r struct {
			V string `db:"v"`
		}
		if err := s.db().QueryRowPartial(ctx, &r, "select v from archer_kv where k = 'archer_grant_collection' limit 1"); err != nil || r.V == "" {
			continue
		}
		_, _ = s.db().Exec(ctx, "delete from archer_kv where k = 'archer_grant_collection'")
		uidStr, backdrop, _ := strings.Cut(r.V, ":")
		uid, _ := strconv.ParseInt(strings.TrimSpace(uidStr), 10, 64)
		if uid == 0 || strings.TrimSpace(backdrop) == "" {
			continue
		}
		n, skipped, failed := s.grantCollection(ctx, uid, strings.TrimSpace(backdrop))
		msg := fmt.Sprintf("grant collection to %d (%s): %d new, %d already had, %d failed", uid, backdrop, n, skipped, failed)
		logx.Info(msg)
		s.kvSet(ctx, "archer_grant_collection_result", msg+" at "+time.Now().UTC().Format(time.RFC3339))
	}
}

func (s *Service) grantCollection(ctx context.Context, uid int64, backdropName string) (added, skipped, failed int) {
	if s.gc == nil {
		return 0, 0, -1
	}
	var gifts []giftDO
	_ = s.db().QueryRowsPartial(ctx, &gifts, "select "+giftCols+" from archer_star_gifts where source = ? order by sort_order, id", gcSource)
	for i := range gifts {
		g := &gifts[i]
		var have struct {
			N int `db:"n"`
		}
		_ = s.db().QueryRowPartial(ctx, &have, "select count(*) n from archer_unique_gifts where gift_id = ? and owner_id = ? and backdrop_name = ?", g.Id, uid, backdropName)
		if have.N > 0 {
			skipped++
			continue
		}
		body, err := s.gc.cachedJSON(ctx, fmt.Sprintf("gift:%d", g.Id), fmt.Sprintf("/gift/%d", g.Id), gcDetailTTL)
		var d gcDetail
		if err != nil || json.Unmarshal(body, &d) != nil || len(d.Models) == 0 || len(d.Symbols) == 0 || len(d.Backdrops) == 0 {
			failed++
			continue
		}
		// the rarest model; among equally rare ones the first
		m := d.Models[0]
		for _, x := range d.Models {
			if x.RarityPermille > 0 && (m.RarityPermille <= 0 || x.RarityPermille < m.RarityPermille) {
				m = x
			}
		}
		var b *gcAttr
		for j := range d.Backdrops {
			if strings.EqualFold(d.Backdrops[j].Name, backdropName) {
				b = &d.Backdrops[j]
			}
		}
		if b == nil {
			failed++ // this collection has no such backdrop
			continue
		}
		p := pick(d.Symbols)
		gid := fmt.Sprintf("%d", g.Id)
		docs := s.gc.fetchDocs(ctx, []docReq{modelReq(gid, m.Name), patternReq(gid, p.Name)}, 15*time.Second)
		if docs[modelReq(gid, m.Name).key] == nil {
			failed++ // the model's animation could not be downloaded: no half-made collectible
			continue
		}
		if docs[patternReq(gid, p.Name).key] == nil {
			p = s.storedVariant(ctx, gid, d.Symbols, false, p)
		}
		now := time.Now().Unix()
		res, err := s.db().Exec(ctx, "insert into archer_saved_gifts(owner_id, from_id, gift_id, message, name_hidden, unsaved, date) values (?, 0, ?, '', 0, 0, ?)", uid, g.Id, now)
		if err != nil {
			failed++
			continue
		}
		savedId, _ := res.LastInsertId()
		var cnt struct {
			C int32 `db:"c"`
		}
		_ = s.db().QueryRowPartial(ctx, &cnt, "select coalesce(max(num), 0) c from archer_unique_gifts where gift_id = ?", g.Id)
		title := baseTitle(g.Title)
		u := &uniqueDO{
			Id: rand.Int63n(1<<62) + 1, GiftId: g.Id, Num: cnt.C + 1, Title: title, OwnerId: uid, SavedId: savedId,
			ModelName: m.Name, ModelPermille: m.RarityPermille, PatternName: p.Name, PatternPermille: p.RarityPermille,
			BackdropName: b.Name, BackdropId: b.BackdropId, CenterColor: b.CenterColor, EdgeColor: b.EdgeColor,
			PatternColor: b.PatternColor, TextColor: b.TextColor, BackdropPermille: b.RarityPermille, Created: int32(now),
		}
		u.Slug = uniqueSlug(title, u.Num)
		if _, err = s.db().Exec(ctx, "insert into archer_unique_gifts ("+uniqueCols+") values (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
			u.Id, u.GiftId, u.Num, u.Slug, u.Title, u.OwnerId, u.SavedId, u.ModelName, u.ModelPermille, u.PatternName, u.PatternPermille,
			u.BackdropName, u.BackdropId, u.CenterColor, u.EdgeColor, u.PatternColor, u.TextColor, u.BackdropPermille, u.Created); err != nil {
			_, _ = s.db().Exec(ctx, "delete from archer_saved_gifts where id = ?", savedId)
			failed++
			continue
		}
		_, _ = s.db().Exec(ctx, "update archer_saved_gifts set unique_id = ? where id = ?", u.Id, savedId)
		s.giftHistory(ctx, u.Id, "grant", 0, uid, 0, false)
		added++
	}
	return
}
