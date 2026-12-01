package service

// GiftService: real Telegram gifts from the public GiftChanges API (https://api.changes.tg, CDN https://cdn.changes.tg).
// Thanks to @GiftChanges for this API. No API key is needed.
//
// The Telegram gifts are VIEW ONLY in ArcherGram (the artwork belongs to Telegram): they are listed in the gift catalogue,
// their models / symbols (patterns) / backdrops are shown in the client's native "variants" preview, and buying them
// is refused. Every title carries the "GiftChanges" credit.
//
// Caching: gift details (JSON) live in archer_tg_cache, animations (TGS) in MinIO documents/<id>.dat with their ids in
// archer_tg_docs. The catalogue is refreshed every 6 hours; when the API is down the cached data keeps being served.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"net/http"
	"net/url"
	"sort"
	"sync"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/teamgram/marmota/pkg/stores/sqlx"
	"github.com/teamgram/proto/mtproto"
	"github.com/zeromicro/go-zero/core/logx"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

const (
	gcAPI          = "https://api.changes.tg"
	gcCredit       = " · GiftChanges"
	gcSource       = "giftchanges"
	gcRefresh      = 6 * time.Hour
	gcDetailTTL    = 12 * time.Hour
	gcSortBase     = 100000
	gcSampleEach   = 8
	gcPrice        = 500 // default price of a Telegram gift (editable in archer_star_gifts.stars)
	gcUpgradeStars = 500
	storageUnknown = int32(-1433977595) // storage.fileUnknown 0xaa963b05 as int32
)

var errPreviewOnly = status.Error(mtproto.ErrBadRequest, "STARGIFT_PREVIEW_ONLY")

type giftChanges struct {
	db       *sqlx.DB
	minio    *minio.Client
	bucket   string
	http     *http.Client
	mu       sync.Mutex // guards inflight
	inflight map[string]chan struct{}
	limiter  chan struct{}
}

func newGiftChanges(db *sqlx.DB, endpoint, key, secret, bucket string) *giftChanges {
	g := &giftChanges{
		db:      db,
		bucket:  bucket,
		http:    &http.Client{Timeout: 30 * time.Second},
		limiter: make(chan struct{}, 4), // be gentle with the free API
	}
	if endpoint != "" {
		mc, err := minio.New(endpoint, &minio.Options{Creds: credentials.NewStaticV4(key, secret, ""), Secure: false})
		if err != nil {
			logx.Errorf("giftchanges: minio: %v", err)
		} else {
			g.minio = mc
		}
	}
	return g
}

// ---------------------------------------------------------------- HTTP

func (g *giftChanges) get(ctx context.Context, path string) ([]byte, error) {
	g.limiter <- struct{}{}
	defer func() { <-g.limiter }()
	var lastErr error
	for i := 0; i < 3; i++ {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, gcAPI+path, nil)
		req.Header.Set("User-Agent", "ArcherGram-GiftService/1.0 (+GiftChanges credit shown in app)")
		resp, err := g.http.Do(req)
		if err != nil {
			lastErr = err
		} else {
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode == 200 {
				return body, nil
			}
			lastErr = fmt.Errorf("GiftChanges %s: HTTP %d", path, resp.StatusCode)
			if resp.StatusCode == 400 || resp.StatusCode == 404 {
				return nil, lastErr // not retryable
			}
		}
		time.Sleep(time.Duration(i+1) * time.Second)
	}
	return nil, lastErr
}

// cached JSON: fresh copy from the API, or the last stored one when the API is unreachable
func (g *giftChanges) cachedJSON(ctx context.Context, key, path string, ttl time.Duration) ([]byte, error) {
	var row struct {
		Body      string `db:"body"`
		FetchedAt int64  `db:"fetched_at"`
	}
	err := g.db.QueryRowPartial(ctx, &row, "select body, fetched_at from archer_tg_cache where cache_key = ? limit 1", key)
	have := err == nil
	if have && time.Since(time.Unix(row.FetchedAt, 0)) < ttl {
		return []byte(row.Body), nil
	}
	body, err := g.get(ctx, path)
	if err != nil {
		if have {
			logx.WithContext(ctx).Infof("giftchanges: %s unavailable, serving cache: %v", path, err)
			return []byte(row.Body), nil
		}
		return nil, err
	}
	_, _ = g.db.Exec(ctx, "insert into archer_tg_cache(cache_key, body, fetched_at) values (?, ?, ?) on duplicate key update body = values(body), fetched_at = values(fetched_at)",
		key, string(body), time.Now().Unix())
	return body, nil
}

// ---------------------------------------------------------------- animations (TGS) in MinIO

type tgDoc struct {
	DocumentId int64 `db:"document_id"`
	AccessHash int64 `db:"access_hash"`
	DocSize    int64 `db:"doc_size"`
}

func docIdFor(key string) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte("archergram/giftchanges/" + key))
	return int64(h.Sum64()&0x3fffffffffffffff) | 0x4000000000000000 // positive, never collides with small ids
}

// ensureDoc downloads a TGS once and keeps it in MinIO as documents/<id>.dat (the path dfs serves documents from)
func (g *giftChanges) ensureDoc(ctx context.Context, key, path string) (*tgDoc, error) {
	d := &tgDoc{}
	if err := g.db.QueryRowPartial(ctx, d, "select document_id, access_hash, doc_size from archer_tg_docs where doc_key = ? limit 1", key); err == nil {
		return d, nil
	} else if !errors.Is(err, sqlx.ErrNotFound) {
		return nil, err
	}
	if g.minio == nil {
		return nil, errors.New("giftchanges: no storage")
	}
	data, err := g.get(ctx, path)
	if err != nil {
		return nil, err
	}
	id := docIdFor(key)
	if _, err = g.minio.PutObject(ctx, g.bucket, fmt.Sprintf("%d.dat", id), bytes.NewReader(data), int64(len(data)),
		minio.PutObjectOptions{ContentType: "application/x-tgsticker"}); err != nil {
		return nil, err
	}
	d = &tgDoc{DocumentId: id, AccessHash: int64(storageUnknown)<<32 | int64(id&0x7fffffff), DocSize: int64(len(data))}
	_, err = g.db.Exec(ctx, "insert ignore into archer_tg_docs(doc_key, document_id, access_hash, doc_size, created) values (?, ?, ?, ?, ?)",
		key, d.DocumentId, d.AccessHash, d.DocSize, time.Now().Unix())
	return d, err
}

func tgsDocument(d *tgDoc, alt string) *mtproto.Document {
	return mtproto.MakeTLDocument(&mtproto.Document{
		Id:            d.DocumentId,
		AccessHash:    d.AccessHash,
		FileReference: []byte{},
		Date:          int32(time.Now().Unix()),
		MimeType:      "application/x-tgsticker",
		Size2:         d.DocSize,
		Size2_INT32:   int32(d.DocSize),
		Size2_INT64:   d.DocSize,
		DcId:          1,
		Thumbs:        tgsThumbs("application/x-tgsticker"),
		Attributes: []*mtproto.DocumentAttribute{
			mtproto.MakeTLDocumentAttributeImageSize(&mtproto.DocumentAttribute{W: 512, H: 512}).To_DocumentAttribute(),
			mtproto.MakeTLDocumentAttributeSticker(&mtproto.DocumentAttribute{
				Alt:        alt,
				Stickerset: mtproto.MakeTLInputStickerSetEmpty(nil).To_InputStickerSet(),
			}).To_DocumentAttribute(),
			mtproto.MakeTLDocumentAttributeFilename(&mtproto.DocumentAttribute{FileName: "sticker.tgs"}).To_DocumentAttribute(),
		},
	}).To_Document()
}

// ---------------------------------------------------------------- catalogue sync

type gcDate struct {
	Id         string `json:"id"`
	Name       string `json:"name"`
	ReleasedAt int64  `json:"releasedAt"`
	Upgradable bool   `json:"upgradable"`
}

// syncCatalog puts every upgradable Telegram gift (name + original animation) into archer_star_gifts as view-only
func (g *giftChanges) syncCatalog(ctx context.Context) error {
	body, err := g.cachedJSON(ctx, "ids", "/ids", gcRefresh)
	if err != nil {
		return err
	}
	names := map[string]string{}
	if err = json.Unmarshal(body, &names); err != nil {
		return err
	}
	dates := []gcDate{}
	if b, err := g.cachedJSON(ctx, "dates", "/dates", gcRefresh); err == nil {
		_ = json.Unmarshal(b, &dates)
	}
	released := map[string]int64{}
	for _, d := range dates {
		released[d.Id] = d.ReleasedAt
	}
	ids := make([]string, 0, len(names))
	for id := range names {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return released[ids[i]] < released[ids[j]] })

	ok := 0
	for i, id := range ids {
		var tgId int64
		if _, err := fmt.Sscan(id, &tgId); err != nil || tgId <= 0 {
			continue
		}
		doc, err := g.ensureDoc(ctx, "original:"+id, "/original/"+id+".tgs")
		if err != nil {
			logx.WithContext(ctx).Errorf("giftchanges: original %s: %v", id, err)
			continue
		}
		_, err = g.db.Exec(ctx, `insert into archer_star_gifts (id, title, stars, convert_stars, limited, availability_total, availability_remains,
			document_id, access_hash, doc_size, mime_type, width, height, duration, emoji, sort_order, date_created, source, preview_only, hidden)
			values (?, ?, ?, ?, 0, 0, 0, ?, ?, ?, 'application/x-tgsticker', 512, 512, 0, ?, ?, ?, ?, 0, 1)
			on duplicate key update title = values(title), document_id = values(document_id), access_hash = values(access_hash),
			doc_size = values(doc_size), sort_order = values(sort_order)`,
			tgId, names[id]+gcCredit, gcPrice, gcPrice*85/100, doc.DocumentId, doc.AccessHash, doc.DocSize, "\U0001F381", gcSortBase+i, released[id], gcSource)
		if err == nil {
			ok++
		}
	}
	logx.WithContext(ctx).Infof("giftchanges: catalogue synced, %d Telegram gifts (view only)", ok)
	return nil
}

func (g *giftChanges) loop() {
	time.Sleep(20 * time.Second)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		if err := g.syncCatalog(ctx); err != nil {
			logx.Errorf("giftchanges: sync failed, keeping cached catalogue: %v", err)
		}
		cancel()
		g.prefetch()
		time.Sleep(gcRefresh)
	}
}

// ---------------------------------------------------------------- variants preview

type gcAttr struct {
	Name           string `json:"name"`
	RarityPermille int32  `json:"rarityPermille"`
	BackdropId     int32  `json:"backdropId"`
	CenterColor    int32  `json:"centerColor"`
	EdgeColor      int32  `json:"edgeColor"`
	PatternColor   int32  `json:"patternColor"`
	TextColor      int32  `json:"textColor"`
}

type gcDetail struct {
	Gift struct {
		Name string `json:"name"`
	} `json:"gift"`
	Models    []gcAttr `json:"models"`
	Backdrops []gcAttr `json:"backdrops"`
	Symbols   []gcAttr `json:"symbols"`
}

// sample: rarest first, then evenly spread up to n items
func sample(list []gcAttr, n int) []gcAttr {
	sort.Slice(list, func(i, j int) bool { return list[i].RarityPermille < list[j].RarityPermille })
	if len(list) <= n {
		return list
	}
	out := make([]gcAttr, 0, n)
	step := float64(len(list)) / float64(n)
	for i := 0; i < n; i++ {
		out = append(out, list[int(float64(i)*step)])
	}
	return out
}

func rarity(permille int32) *mtproto.StarGiftAttributeRarity {
	return mtproto.MakeTLStarGiftAttributeRarity(&mtproto.StarGiftAttributeRarity{Permille: permille}).To_StarGiftAttributeRarity()
}

// docReq - one animation to have in storage
type docReq struct{ key, path string }

func modelReq(giftId, name string) docReq {
	return docReq{"model:" + giftId + ":" + name, "/model/" + giftId + "/" + url.PathEscape(name) + ".tgs"}
}

func patternReq(giftId, name string) docReq {
	return docReq{"pattern:" + giftId + ":" + name, "/pattern/" + giftId + "/" + url.PathEscape(name) + ".tgs"}
}

// cachedDoc - only what is already stored (fast, no network)
func (g *giftChanges) cachedDoc(ctx context.Context, key string) *tgDoc {
	d := &tgDoc{}
	if err := g.db.QueryRowPartial(ctx, d, "select document_id, access_hash, doc_size from archer_tg_docs where doc_key = ? limit 1", key); err != nil {
		return nil
	}
	return d
}

// fetchDocs returns the stored animations right away and downloads the missing ones in the background,
// waiting for them at most `wait` (the client gives a request only ~5 seconds).
func (g *giftChanges) fetchDocs(ctx context.Context, reqs []docReq, wait time.Duration) map[string]*tgDoc {
	out := map[string]*tgDoc{}
	type res struct {
		key string
		doc *tgDoc
	}
	ch := make(chan res, len(reqs))
	pending := 0
	for _, r := range reqs {
		if d := g.cachedDoc(ctx, r.key); d != nil {
			out[r.key] = d
			continue
		}
		pending++
		r := r
		go func() {
			bg, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			d, err := g.ensureDocOnce(bg, r.key, r.path)
			if err != nil {
				d = nil
			}
			ch <- res{r.key, d}
		}()
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for pending > 0 {
		select {
		case r := <-ch:
			pending--
			if r.doc != nil {
				out[r.key] = r.doc
			}
		case <-timer.C:
			return out
		}
	}
	return out
}

// ensureDocOnce - like ensureDoc, but concurrent callers of the same file share one download
func (g *giftChanges) ensureDocOnce(ctx context.Context, key, path string) (*tgDoc, error) {
	g.mu.Lock()
	if g.inflight == nil {
		g.inflight = map[string]chan struct{}{}
	}
	if c, ok := g.inflight[key]; ok {
		g.mu.Unlock()
		<-c
		if d := g.cachedDoc(ctx, key); d != nil {
			return d, nil
		}
		return nil, errors.New("giftchanges: download failed")
	}
	c := make(chan struct{})
	g.inflight[key] = c
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		delete(g.inflight, key)
		g.mu.Unlock()
		close(c)
	}()
	return g.ensureDoc(ctx, key, path)
}

func (g *giftChanges) detail(ctx context.Context, tgId int64) (*gcDetail, error) {
	id := fmt.Sprintf("%d", tgId)
	body, err := g.cachedJSON(ctx, "gift:"+id, "/gift/"+id, gcDetailTTL)
	if err != nil {
		return nil, err
	}
	var d gcDetail
	if err = json.Unmarshal(body, &d); err != nil {
		return nil, err
	}
	return &d, nil
}

func (g *giftChanges) preview(ctx context.Context, tgId int64) ([]*mtproto.StarGiftAttribute, error) {
	id := fmt.Sprintf("%d", tgId)
	d, err := g.detail(ctx, tgId)
	if err != nil {
		return nil, err
	}
	models, symbols := sample(d.Models, gcSampleEach), sample(d.Symbols, gcSampleEach)
	reqs := []docReq{}
	for _, m := range models {
		reqs = append(reqs, modelReq(id, m.Name))
	}
	for _, p := range symbols {
		reqs = append(reqs, patternReq(id, p.Name))
	}
	docs := g.fetchDocs(ctx, reqs, 3*time.Second)

	attrs := []*mtproto.StarGiftAttribute{}
	for _, m := range models {
		if doc := docs[modelReq(id, m.Name).key]; doc != nil {
			attrs = append(attrs, mtproto.MakeTLStarGiftAttributeModel(&mtproto.StarGiftAttribute{
				Name: m.Name, Document: tgsDocument(doc, "\U0001F381"), Rarity: rarity(m.RarityPermille), RarityPermille: m.RarityPermille,
			}).To_StarGiftAttribute())
		}
	}
	for _, p := range symbols {
		if doc := docs[patternReq(id, p.Name).key]; doc != nil {
			attrs = append(attrs, mtproto.MakeTLStarGiftAttributePattern(&mtproto.StarGiftAttribute{
				Name: p.Name, Document: tgsDocument(doc, "\u2B50"), Rarity: rarity(p.RarityPermille), RarityPermille: p.RarityPermille,
			}).To_StarGiftAttribute())
		}
	}
	for _, b := range sample(d.Backdrops, gcSampleEach) {
		attrs = append(attrs, mtproto.MakeTLStarGiftAttributeBackdrop(&mtproto.StarGiftAttribute{
			Name: b.Name, BackdropId: b.BackdropId, CenterColor: b.CenterColor, EdgeColor: b.EdgeColor,
			PatternColor: b.PatternColor, TextColor: b.TextColor, Rarity: rarity(b.RarityPermille), RarityPermille: b.RarityPermille,
		}).To_StarGiftAttribute())
	}
	return attrs, nil
}

// prefetch - after a catalogue sync, download the preview animations of every Telegram gift in the background,
// so the "variants" screen and upgrades open instantly
func (g *giftChanges) prefetch() {
	var ids []struct {
		Id int64 `db:"id"`
	}
	ctx := context.Background()
	if err := g.db.QueryRowsPartial(ctx, &ids, "select id from archer_star_gifts where source = ?", gcSource); err != nil {
		return
	}
	done := 0
	for _, v := range ids {
		d, err := g.detail(ctx, v.Id)
		if err != nil {
			continue
		}
		id := fmt.Sprintf("%d", v.Id)
		for _, m := range sample(d.Models, gcSampleEach) {
			r := modelReq(id, m.Name)
			if _, err := g.ensureDocOnce(ctx, r.key, r.path); err == nil {
				done++
			}
		}
		for _, p := range sample(d.Symbols, gcSampleEach) {
			r := patternReq(id, p.Name)
			if _, err := g.ensureDocOnce(ctx, r.key, r.path); err == nil {
				done++
			}
		}
	}
	logx.Infof("giftchanges: prefetched %d preview animations", done)
}

// PaymentsGetStarGiftUpgradePreview - models / symbols / backdrops of a Telegram gift (GiftChanges data)
func (s *Service) PaymentsGetStarGiftUpgradePreview(ctx context.Context, in *mtproto.TLPaymentsGetStarGiftUpgradePreview) (*mtproto.Payments_StarGiftUpgradePreview, error) {
	attrs := []*mtproto.StarGiftAttribute{}
	if g, err := s.loadGift(ctx, in.GetGiftId()); err == nil && g != nil && g.Source != gcSource && s.gc != nil {
		attrs = s.ownPreview(ctx, g)
	} else if err == nil && g != nil && g.Source == gcSource && s.gc != nil {
		if a, err := s.gc.preview(ctx, g.Id); err != nil {
			logx.WithContext(ctx).Errorf("giftchanges preview %d: %v", g.Id, err)
		} else {
			attrs = a
		}
	}
	return mtproto.MakeTLPaymentsStarGiftUpgradePreview(&mtproto.Payments_StarGiftUpgradePreview{
		SampleAttributes: attrs,
		Prices: []*mtproto.StarGiftUpgradePrice{
			mtproto.MakeTLStarGiftUpgradePrice(&mtproto.StarGiftUpgradePrice{
				Date: int32(time.Now().Unix()), UpgradeStars: gcUpgradeStars,
			}).To_StarGiftUpgradePrice(),
		},
		NextPrices: []*mtproto.StarGiftUpgradePrice{},
	}).To_Payments_StarGiftUpgradePreview(), nil
}

var _ = wrapperspb.Int64
