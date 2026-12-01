package service

// Wallpapers like Telegram: the chat themes and "Change wallpaper" use pattern wallpapers (a gzipped SVG doodle,
// application/x-tgwallpattern) over a 4-colour gradient. The pattern is the Telegram default doodle pattern,
// kept in MinIO + archer_tg_docs (doc_key "wallpattern:default").

import (
	"bytes"
	"context"
	_ "embed"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/teamgram/proto/mtproto"
	"github.com/zeromicro/go-zero/core/logx"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

//go:embed wallpattern/default.tgv
var wallPatternTGV []byte

var wallPatternDoc atomic.Pointer[mtproto.Document]

const wallPatternKey = "wallpattern:default"

func (s *Service) wallPatternInit() {
	for i := 0; i < 30; i++ {
		if d := s.ensureWallPattern(context.Background()); d != nil {
			wallPatternDoc.Store(d)
			return
		}
		time.Sleep(10 * time.Second)
	}
}

func (s *Service) ensureWallPattern(ctx context.Context) *mtproto.Document {
	if s.gc == nil {
		return nil
	}
	d := s.gc.cachedDoc(ctx, wallPatternKey)
	if d == nil {
		if s.gc.minio == nil {
			return nil
		}
		id := docIdFor(wallPatternKey)
		if _, err := s.gc.minio.PutObject(ctx, s.gc.bucket, fmt.Sprintf("%d.dat", id), bytes.NewReader(wallPatternTGV), int64(len(wallPatternTGV)),
			minio.PutObjectOptions{ContentType: "application/x-tgwallpattern"}); err != nil {
			logx.Errorf("wall pattern: %v", err)
			return nil
		}
		d = &tgDoc{DocumentId: id, AccessHash: int64(storageUnknown)<<32 | int64(id&0x7fffffff), DocSize: int64(len(wallPatternTGV))}
		_, _ = s.db().Exec(ctx, "insert ignore into archer_tg_docs(doc_key, document_id, access_hash, doc_size, created) values (?, ?, ?, ?, ?)",
			wallPatternKey, d.DocumentId, d.AccessHash, d.DocSize, time.Now().Unix())
	}
	return mtproto.MakeTLDocument(&mtproto.Document{
		Id: d.DocumentId, AccessHash: d.AccessHash, FileReference: []byte{}, Date: 1794000000,
		MimeType: "application/x-tgwallpattern", Size2: d.DocSize, Size2_INT32: int32(d.DocSize), Size2_INT64: d.DocSize, DcId: 1,
		Thumbs: []*mtproto.PhotoSize{},
		Attributes: []*mtproto.DocumentAttribute{
			mtproto.MakeTLDocumentAttributeImageSize(&mtproto.DocumentAttribute{W: 1440, H: 2960}).To_DocumentAttribute(),
			mtproto.MakeTLDocumentAttributeFilename(&mtproto.DocumentAttribute{FileName: "pattern.tgv"}).To_DocumentAttribute(),
		},
	}).To_Document()
}

type wallDef struct {
	slug  string
	dark  bool
	cols  []int32
	inten int32
}

// themeWallPaper - the wallpaper of a chat theme (light / dark)
func themeWallPaper(i int, dark bool) *mtproto.WallPaper {
	d := chatThemeDefs[i]
	w := wallDef{slug: fmt.Sprintf("archer-t%d-d", i), cols: d.DayBg, inten: 50}
	if dark {
		w = wallDef{slug: fmt.Sprintf("archer-t%d-n", i), dark: true, cols: d.NightBg, inten: -50}
	}
	return makeWall(int64(7_700_000+i*2)+map[bool]int64{false: 0, true: 1}[dark], w)
}

func makeWall(id int64, w wallDef) *mtproto.WallPaper {
	c1, c2, c3, c4 := themeColors(w.cols)
	st := mtproto.MakeTLWallPaperSettings(&mtproto.WallPaperSettings{
		BackgroundColor: c1, SecondBackgroundColor: c2, ThirdBackgroundColor: c3, FourthBackgroundColor: c4,
		Intensity: wrapperspb.Int32(w.inten), Rotation: wrapperspb.Int32(0),
	}).To_WallPaperSettings()
	doc := wallPatternDoc.Load()
	if doc == nil {
		return mtproto.MakeTLWallPaperNoFile(&mtproto.WallPaper{Id: id, Dark: w.dark, Settings: st}).To_WallPaper()
	}
	return mtproto.MakeTLWallPaper(&mtproto.WallPaper{
		Id: id, AccessHash: id ^ 0x5a5a5a5a, Pattern: true, Dark: w.dark, Slug: w.slug, Document: doc, Settings: st,
	}).To_WallPaper()
}

// the "Change wallpaper" list: the theme backgrounds, light and dark
func allWalls() []*mtproto.WallPaper {
	out := []*mtproto.WallPaper{}
	for i := range chatThemeDefs {
		out = append(out, themeWallPaper(i, false), themeWallPaper(i, true))
	}
	return out
}

func findWall(in *mtproto.InputWallPaper) *mtproto.WallPaper {
	if in == nil {
		return nil
	}
	for _, w := range allWalls() {
		if (in.GetSlug() != "" && strings.EqualFold(in.GetSlug(), w.GetSlug())) || (in.GetId() != 0 && in.GetId() == w.GetId()) {
			return w
		}
	}
	return nil
}

func (s *Service) AccountGetWallPapers(ctx context.Context, in *mtproto.TLAccountGetWallPapers) (*mtproto.Account_WallPapers, error) {
	return mtproto.MakeTLAccountWallPapers(&mtproto.Account_WallPapers{Hash: 0, Wallpapers: allWalls()}).To_Account_WallPapers(), nil
}

func (s *Service) AccountGetWallPaper(ctx context.Context, in *mtproto.TLAccountGetWallPaper) (*mtproto.WallPaper, error) {
	if w := findWall(in.GetWallpaper()); w != nil {
		return w, nil
	}
	return nil, status.Error(mtproto.ErrBadRequest, "WALLPAPER_INVALID")
}

func (s *Service) AccountGetMultiWallPapers(ctx context.Context, in *mtproto.TLAccountGetMultiWallPapers) (*mtproto.Vector_WallPaper, error) {
	out := &mtproto.Vector_WallPaper{Datas: []*mtproto.WallPaper{}}
	for _, x := range in.GetWallpapers() {
		if w := findWall(x); w != nil {
			out.Datas = append(out.Datas, w)
		}
	}
	return out, nil
}

func (s *Service) AccountSaveWallPaper(ctx context.Context, in *mtproto.TLAccountSaveWallPaper) (*mtproto.Bool, error) {
	return mtproto.BoolTrue, nil
}

func (s *Service) AccountInstallWallPaper(ctx context.Context, in *mtproto.TLAccountInstallWallPaper) (*mtproto.Bool, error) {
	return mtproto.BoolTrue, nil
}

func (s *Service) AccountResetWallPapers(ctx context.Context, in *mtproto.TLAccountResetWallPapers) (*mtproto.Bool, error) {
	return mtproto.BoolTrue, nil
}
