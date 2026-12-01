package service

// Static badge pictures (WebP, 512x512, transparent background) next to the animated TGS badges.
// They are stored like the TGS badges (MinIO + archer_tg_docs, doc_key "badgeimg:<key>") and served to the app
// as sticker documents with image/webp.

import (
	"bytes"
	"context"
	"embed"
	"fmt"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/teamgram/proto/mtproto"
	"github.com/zeromicro/go-zero/core/logx"
)

//go:embed badge_img/*.webp
var badgeImgFS embed.FS

type badgeImgDef struct{ key, name, file string }

// the role badges are TGS now (badgeDefs in stars_ledger.go); the webp pictures are no longer offered
var badgeImgDefs = []badgeImgDef{}

const badgeImgPrefix = "badgeimg:"

// ensureBadges - the TGS badges and the picture badges, as the admin panel lists them
func (s *Service) ensureBadges(ctx context.Context) []Badge {
	out := s.ensureBadgesTGS(ctx)
	return append(out, s.ensureBadgeImages(ctx)...)
}

func (s *Service) ensureBadgeImages(ctx context.Context) []Badge {
	out := []Badge{}
	if s.gc == nil || s.gc.minio == nil {
		return out
	}
	for _, b := range badgeImgDefs {
		key := badgeImgPrefix + b.key
		if d := s.gc.cachedDoc(ctx, key); d != nil {
			out = append(out, Badge{b.key, b.name, d.DocumentId})
			continue
		}
		data, err := badgeImgFS.ReadFile("badge_img/" + b.file)
		if err != nil {
			logx.Errorf("badge image %s: %v", b.key, err)
			continue
		}
		id := docIdFor(key)
		if _, err := s.gc.minio.PutObject(ctx, s.gc.bucket, fmt.Sprintf("%d.dat", id), bytes.NewReader(data), int64(len(data)),
			minio.PutObjectOptions{ContentType: "image/webp"}); err != nil {
			logx.Errorf("badge image %s: %v", b.key, err)
			continue
		}
		_, _ = s.db().Exec(ctx, "insert ignore into archer_tg_docs(doc_key, document_id, access_hash, doc_size, created) values (?, ?, ?, ?, ?)",
			key, id, int64(storageUnknown)<<32|int64(id&0x7fffffff), len(data), time.Now().Unix())
		out = append(out, Badge{b.key, b.name, id})
	}
	return out
}

// webpBadgeDocument - a static picture as a sticker document
func webpBadgeDocument(d *tgDoc) *mtproto.Document {
	return mtproto.MakeTLDocument(&mtproto.Document{
		Id:            d.DocumentId,
		AccessHash:    d.AccessHash,
		FileReference: []byte{},
		Date:          int32(time.Now().Unix()),
		MimeType:      "image/webp",
		Size2:         d.DocSize,
		Size2_INT32:   int32(d.DocSize),
		Size2_INT64:   d.DocSize,
		DcId:          1,
		Attributes: []*mtproto.DocumentAttribute{
			mtproto.MakeTLDocumentAttributeImageSize(&mtproto.DocumentAttribute{W: 512, H: 512}).To_DocumentAttribute(),
			mtproto.MakeTLDocumentAttributeSticker(&mtproto.DocumentAttribute{
				Alt:        "⭐",
				Stickerset: mtproto.MakeTLInputStickerSetEmpty(nil).To_InputStickerSet(),
			}).To_DocumentAttribute(),
			mtproto.MakeTLDocumentAttributeFilename(&mtproto.DocumentAttribute{FileName: "badge.webp"}).To_DocumentAttribute(),
		},
	}).To_Document()
}
