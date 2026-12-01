package service

// Upgrading ArcherGram's own gifts (not from the Telegram catalogue), like Telegram collectibles:
// the model is the gift itself, symbols (patterns) and backdrops come from the pool already stored
// for Telegram gifts (GiftChanges), so every gift in the shop can be made unique.

import (
	"context"
	"encoding/json"
	"math/rand"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/teamgram/proto/mtproto"
)

const ownSymbolsPerGift = 24

type ownPool struct {
	mu        sync.Mutex
	loaded    time.Time
	patterns  []string          // pattern names (unique)
	patKeys   map[string]string // name -> doc_key
	backdrops []gcAttr
}

var pool ownPool

func (s *Service) loadOwnPool(ctx context.Context) {
	pool.mu.Lock()
	defer pool.mu.Unlock()
	if time.Since(pool.loaded) < 10*time.Minute && len(pool.patterns) > 0 {
		return
	}
	var keys []struct {
		Key string `db:"doc_key"`
	}
	_ = s.db().QueryRowsPartial(ctx, &keys, "select doc_key from archer_tg_docs where doc_key like 'pattern:%' order by doc_key")
	pk := map[string]string{}
	names := []string{}
	for _, k := range keys {
		parts := strings.SplitN(k.Key, ":", 3)
		if len(parts) != 3 || parts[2] == "" {
			continue
		}
		if _, ok := pk[parts[2]]; !ok {
			pk[parts[2]] = k.Key
			names = append(names, parts[2])
		}
	}
	var bodies []struct {
		Body []byte `db:"body"`
	}
	_ = s.db().QueryRowsPartial(ctx, &bodies, "select body from archer_tg_cache where cache_key like 'gift:%'")
	seen := map[string]bool{}
	bds := []gcAttr{}
	for _, b := range bodies {
		var d gcDetail
		if json.Unmarshal(b.Body, &d) != nil {
			continue
		}
		for _, a := range d.Backdrops {
			if a.Name != "" && !seen[a.Name] {
				seen[a.Name] = true
				bds = append(bds, a)
			}
		}
	}
	sort.Slice(bds, func(i, j int) bool { return bds[i].Name < bds[j].Name })
	pool.patterns, pool.patKeys, pool.backdrops, pool.loaded = names, pk, bds, time.Now()
}

// ownDetail - the variants of an ArcherGram gift: always the same for the same gift
func (s *Service) ownDetail(ctx context.Context, g *giftDO) *gcDetail {
	s.loadOwnPool(ctx)
	pool.mu.Lock()
	defer pool.mu.Unlock()
	rng := rand.New(rand.NewSource(g.Id))
	d := &gcDetail{}
	d.Gift.Name = baseTitle(g.Title)
	d.Models = []gcAttr{{Name: baseTitle(g.Title), RarityPermille: 1000}}
	idx := rng.Perm(len(pool.patterns))
	for i := 0; i < len(idx) && i < ownSymbolsPerGift; i++ {
		d.Symbols = append(d.Symbols, gcAttr{Name: pool.patterns[idx[i]], RarityPermille: int32(5 + rng.Intn(36))})
	}
	d.Backdrops = append(d.Backdrops, pool.backdrops...)
	return d
}

// ownPatternDoc - the stored animation of a symbol by its name
func (s *Service) ownPatternDoc(ctx context.Context, name string) *tgDoc {
	s.loadOwnPool(ctx)
	pool.mu.Lock()
	key, ok := pool.patKeys[name]
	pool.mu.Unlock()
	if !ok || s.gc == nil {
		return nil
	}
	return s.gc.cachedDoc(ctx, key)
}

// ownPreview - sample attributes for the "variants" screen of an ArcherGram gift
func (s *Service) ownPreview(ctx context.Context, g *giftDO) []*mtproto.StarGiftAttribute {
	d := s.ownDetail(ctx, g)
	attrs := []*mtproto.StarGiftAttribute{
		mtproto.MakeTLStarGiftAttributeModel(&mtproto.StarGiftAttribute{
			Name: d.Models[0].Name, Document: makeDocument(g), Rarity: rarity(1000), RarityPermille: 1000,
		}).To_StarGiftAttribute(),
	}
	for _, p := range sample(d.Symbols, gcSampleEach) {
		if doc := s.ownPatternDoc(ctx, p.Name); doc != nil {
			attrs = append(attrs, mtproto.MakeTLStarGiftAttributePattern(&mtproto.StarGiftAttribute{
				Name: p.Name, Document: tgsDocument(doc, "⭐"), Rarity: rarity(p.RarityPermille), RarityPermille: p.RarityPermille,
			}).To_StarGiftAttribute())
		}
	}
	for _, b := range sample(d.Backdrops, gcSampleEach) {
		attrs = append(attrs, mtproto.MakeTLStarGiftAttributeBackdrop(&mtproto.StarGiftAttribute{
			Name: b.Name, BackdropId: b.BackdropId, CenterColor: b.CenterColor, EdgeColor: b.EdgeColor,
			PatternColor: b.PatternColor, TextColor: b.TextColor, Rarity: rarity(b.RarityPermille), RarityPermille: b.RarityPermille,
		}).To_StarGiftAttribute())
	}
	return attrs
}
