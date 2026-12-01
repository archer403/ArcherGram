package service

// The profile cover (a picture behind the profile header), set from the app by the owners:
//   GET    /decor/cover?t=<token>   {cover: url | ""}
//   POST   /decor/cover?t=<token>   body = JPEG / PNG (the app sends a JPEG, at most 1440 px on the long side)
//   DELETE /decor/cover?t=<token>
// The token is the one of help.getAppConfig "archergram_decor_url". Pictures live in archer_decor_file.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"time"
)

const coverMaxBytes = 6 << 20

func (s *Service) coverAPI(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	uid, ok := adminVerify(r.URL.Query().Get("t"))
	if !ok {
		decorErr(w, 401, "Ссылка устарела, откройте экран ещё раз")
		return
	}
	if !s.isOwner(ctx, uid) {
		decorErr(w, 403, "Обложка профиля пока доступна только владельцам")
		return
	}
	_, _ = s.db().Exec(ctx, "create table if not exists archer_profile_cover(user_id bigint not null primary key, file_id bigint not null, updated int not null default 0)")
	switch r.Method {
	case http.MethodGet:
		var c struct {
			F int64 `db:"file_id"`
		}
		url := ""
		if s.db().QueryRowPartial(ctx, &c, "select file_id from archer_profile_cover where user_id = ? limit 1", uid) == nil {
			url = decorFileURL(c.F, s.fileMime(ctx, c.F))
		}
		jsonOut(w, 200, map[string]interface{}{"cover": url})
	case http.MethodDelete:
		_, _ = s.db().Exec(ctx, "delete from archer_profile_cover where user_id = ?", uid)
		jsonOut(w, 200, map[string]interface{}{"ok": true})
	case http.MethodPost:
		data, err := io.ReadAll(io.LimitReader(r.Body, coverMaxBytes+1))
		if err != nil || len(data) == 0 {
			decorErr(w, 400, "Файл не получен")
			return
		}
		if len(data) > coverMaxBytes {
			decorErr(w, 400, "Файл больше 6 МБ")
			return
		}
		cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
		if err != nil || (format != "jpeg" && format != "png") {
			decorErr(w, 400, "Нужна картинка JPG или PNG")
			return
		}
		if cfg.Width < 600 || cfg.Height < 400 || cfg.Width > 4096 || cfg.Height > 4096 {
			decorErr(w, 400, "Размер картинки: от 600×400 до 4096×4096")
			return
		}
		if _, _, err := image.Decode(bytes.NewReader(data)); err != nil {
			decorErr(w, 400, "Картинка повреждена")
			return
		}
		mime := "image/jpeg"
		if format == "png" {
			mime = "image/png"
		}
		sum := sha256.Sum256(data)
		res, err := s.db().Exec(ctx, "insert into archer_decor_file(mime, data, sha256, size, w, h, frames, created) values (?, ?, ?, ?, ?, ?, 1, ?)",
			mime, data, hex.EncodeToString(sum[:]), len(data), cfg.Width, cfg.Height, time.Now().Unix())
		if err != nil {
			decorErr(w, 500, "Не удалось сохранить")
			return
		}
		id, _ := res.LastInsertId()
		if _, err := s.db().Exec(ctx, "replace into archer_profile_cover(user_id, file_id, updated) values (?, ?, ?)", uid, id, time.Now().Unix()); err != nil {
			decorErr(w, 500, "Не удалось сохранить")
			return
		}
		jsonOut(w, 200, map[string]interface{}{"cover": decorFileURL(id, mime)})
	default:
		decorErr(w, 405, "method")
	}
}
