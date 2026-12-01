package service

// Premium (custom) emoji for web pages: /botfather/emoji/<doc id> serves a custom emoji of an imported set -
// a TGS sticker unpacked to Lottie JSON (played by lottie-web), WEBM or WEBP as is - so BotFather's mini app
// draws the same animated icons as the apps.

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/minio/minio-go/v7"
)

var emojiWebCache sync.Map // doc id -> emojiWeb

type emojiWeb struct {
	mime string
	data []byte
}

func (s *Service) emojiWebHandler(w http.ResponseWriter, r *http.Request, idStr string) {
	idStr = strings.TrimSuffix(strings.TrimSuffix(idStr, ".json"), ".webm")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil || id == 0 || s.gc == nil || s.gc.minio == nil {
		http.NotFound(w, r)
		return
	}
	var e emojiWeb
	if v, ok := emojiWebCache.Load(id); ok {
		e = v.(emojiWeb)
	} else {
		var st struct {
			Mime string `db:"mime"`
		}
		// only stickers / emoji of imported sets are served
		if err = s.db().QueryRowPartial(r.Context(), &st, "select mime from archer_stickers where doc_id = ? limit 1", id); err != nil || st.Mime == "" {
			http.NotFound(w, r)
			return
		}
		obj, err := s.gc.minio.GetObject(r.Context(), s.gc.bucket, strconv.FormatInt(id, 10)+".dat", minio.GetObjectOptions{})
		if err != nil {
			http.NotFound(w, r)
			return
		}
		raw, err := io.ReadAll(io.LimitReader(obj, 4<<20))
		obj.Close()
		if err != nil || len(raw) == 0 {
			http.NotFound(w, r)
			return
		}
		e = emojiWeb{mime: st.Mime, data: raw}
		if st.Mime == "application/x-tgsticker" {
			if zr, err := gzip.NewReader(bytes.NewReader(raw)); err == nil {
				if js, err := io.ReadAll(io.LimitReader(zr, 16<<20)); err == nil {
					e = emojiWeb{mime: "application/json", data: js}
				}
			}
		}
		emojiWebCache.Store(id, e)
	}
	w.Header().Set("Content-Type", e.mime)
	w.Header().Set("Cache-Control", "public, max-age=604800, immutable")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	_, _ = w.Write(e.data)
}
