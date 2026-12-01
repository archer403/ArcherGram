package service

// The balance card (like Telegram's wallet card / StaticGram's TON and Stars cards): a black card with the
// balance and the owner's name, decorated with stickers, photos and GIFs, optionally over the backdrop of one of
// the owner's collectible gifts (Premium only).
//
//   GET  /card/<userId>.json     - public: what the app draws (items are documents served by this server)
//   GET  /card/edit?t=<token>    - the editor, opened inside the app (signed link from help.getAppConfig)
//   POST /card/api/save          - {bg_unique_id, items:[{doc_id,x,y,size,rotation}]}
//   POST /card/api/upload        - multipart "file": a photo (jpg/png/webp) or a GIF (converted to WebM)
//   GET  /card/api/state         - the editor's data: my card, my collectibles, sticker sets, my uploads

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/teamgram/proto/mtproto"
)

//go:embed card_editor.html
var cardEditorHTML []byte

const cardCookie = "ag_card"

// rates for the "≈ ₽" line (approximate, like Telegram shows an estimate)
const (
	rubPerStar = 1.65
	rubPerTon  = 95.0
)

type cardItem struct {
	DocId    int64   `json:"doc_id,string"`
	X        float64 `json:"x"`
	Y        float64 `json:"y"`
	Size     float64 `json:"size"`
	Rotation float64 `json:"rotation"`
}

type cardData struct {
	BgUniqueId int64      `json:"bg_unique_id,string"`
	Items      []cardItem `json:"items"`
}

func (s *Service) loadCard(ctx context.Context, uid int64) cardData {
	var r struct {
		Bg    int64  `db:"bg_unique_id"`
		Items string `db:"items"`
	}
	c := cardData{Items: []cardItem{}}
	if err := s.db().QueryRowPartial(ctx, &r, "select bg_unique_id, items from archer_wallet_card where user_id = ? limit 1", uid); err == nil {
		c.BgUniqueId = r.Bg
		_ = json.Unmarshal([]byte(r.Items), &c.Items)
	}
	return c
}

func (s *Service) isPremium(ctx context.Context, uid int64) bool {
	var r struct {
		P bool `db:"premium"`
	}
	_ = s.db().QueryRowPartial(ctx, &r, "select premium from users where id = ? limit 1", uid)
	return r.P || s.isOwner(ctx, uid)
}

// cardPublic - GET /card/<userId>.json
func (s *Service) cardPublic(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	idStr := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/card/"), ".json")
	uid, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil || uid == 0 {
		http.NotFound(w, r)
		return
	}
	c := s.loadCard(ctx, uid)
	out := map[string]interface{}{"items": c.Items, "rub_per_star": rubPerStar, "rub_per_ton": rubPerTon}
	if c.BgUniqueId != 0 {
		if u, err := s.loadUnique(ctx, "id = ?", c.BgUniqueId); err == nil && u != nil && u.OwnerId == uid {
			pattern := int64(0)
			if _, p := s.uniqueDocs(ctx, u); p != nil {
				pattern = p.GetId()
			}
			out["bg"] = map[string]interface{}{
				"title": u.Title + " #" + itoa(u.Num), "slug": u.Slug,
				"center_color": u.CenterColor, "edge_color": u.EdgeColor, "pattern_color": u.PatternColor, "text_color": u.TextColor,
				"pattern_doc_id": strconv.FormatInt(pattern, 10),
			}
		}
	}
	w.Header().Set("Cache-Control", "no-cache")
	writeJSON(w, out)
}

func (s *Service) cardUser(r *http.Request) (int64, bool) {
	c, err := r.Cookie(cardCookie)
	if err != nil {
		return 0, false
	}
	return adminVerify(c.Value)
}

// cardEdit - GET /card/edit?t=... : sets the session cookie and shows the editor
func (s *Service) cardEdit(w http.ResponseWriter, r *http.Request) {
	if t := r.URL.Query().Get("t"); t != "" {
		uid, ok := adminVerify(t)
		if !ok {
			http.Error(w, "link expired", http.StatusUnauthorized)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: cardCookie, Value: adminSign(uid, time.Now().Add(6*time.Hour).Unix()), Path: "/card/",
			HttpOnly: true, Secure: strings.HasPrefix(adminBaseURL, "https:"), SameSite: http.SameSiteLaxMode, MaxAge: 6 * 3600})
		http.Redirect(w, r, "/card/edit", http.StatusFound)
		return
	}
	if _, ok := s.cardUser(r); !ok {
		http.Error(w, "Откройте редактор карточки из ArcherGram", http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(cardEditorHTML)
}

type cardStickerRow struct {
	DocId int64  `db:"doc_id" json:"doc_id,string"`
	Mime  string `db:"mime" json:"mime"`
	Emoji string `db:"emoji" json:"emoji"`
}

// cardAPI - /card/api/*
func (s *Service) cardAPI(w http.ResponseWriter, r *http.Request) {
	uid, ok := s.cardUser(r)
	if !ok {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}
	ctx := r.Context()
	switch strings.TrimPrefix(r.URL.Path, "/card/api/") {
	case "state":
		type gift struct {
			Id    int64  `json:"id,string"`
			Title string `json:"title"`
			Back  int32  `json:"center_color"`
			Edge  int32  `json:"edge_color"`
		}
		var uniq []uniqueDO
		_ = s.db().QueryRowsPartial(ctx, &uniq, "select "+uniqueCols+" from archer_unique_gifts where owner_id = ? order by created desc", uid)
		gifts := []gift{}
		for _, u := range uniq {
			gifts = append(gifts, gift{u.Id, u.Title + " #" + itoa(u.Num), u.CenterColor, u.EdgeColor})
		}
		type set struct {
			Id       int64            `json:"id,string"`
			Title    string           `json:"title"`
			Kind     string           `json:"kind"`
			Stickers []cardStickerRow `json:"stickers"`
		}
		var sets []stickerSetDO
		_ = s.db().QueryRowsPartial(ctx, &sets, "select "+setCols+" from archer_sticker_sets where published = 1 and kind in ('regular', 'emoji') order by kind, created limit 60")
		outSets := []set{}
		for _, st := range sets {
			var list []cardStickerRow
			_ = s.db().QueryRowsPartial(ctx, &list, "select doc_id, mime, emoji from archer_stickers where set_id = ? order by pos limit 60", st.Id)
			if list == nil {
				list = []cardStickerRow{}
			}
			outSets = append(outSets, set{st.Id, st.Title, st.Kind, list})
		}
		var uploads []cardStickerRow
		_ = s.db().QueryRowsPartial(ctx, &uploads, "select doc_id, mime, '' emoji from archer_card_media where user_id = ? order by created desc limit 50", uid)
		if uploads == nil {
			uploads = []cardStickerRow{}
		}
		var name struct {
			N string `db:"n"`
		}
		_ = s.db().QueryRowPartial(ctx, &name, "select concat(first_name, ' ', last_name) n from users where id = ?", uid)
		writeJSON(w, map[string]interface{}{
			"user_id": strconv.FormatInt(uid, 10), "name": strings.TrimSpace(name.N), "premium": s.isPremium(ctx, uid),
			"card": s.loadCard(ctx, uid), "gifts": gifts, "sets": outSets, "uploads": uploads,
			"stars": s.balance(ctx, uid), "ton_nanos": s.tonBalance(ctx, uid),
		})
	case "save":
		var c cardData
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&c); err != nil || len(c.Items) > 12 {
			http.Error(w, `{"error":"не больше 12 предметов"}`, http.StatusBadRequest)
			return
		}
		if c.BgUniqueId != 0 {
			if !s.isPremium(ctx, uid) {
				http.Error(w, `{"error":"фон из подарка доступен с Premium"}`, http.StatusForbidden)
				return
			}
			if u, err := s.loadUnique(ctx, "id = ?", c.BgUniqueId); err != nil || u == nil || u.OwnerId != uid {
				http.Error(w, `{"error":"это не ваш подарок"}`, http.StatusBadRequest)
				return
			}
		}
		for i := range c.Items {
			it := &c.Items[i]
			it.X, it.Y = clamp(it.X, 0, 1), clamp(it.Y, 0, 1)
			it.Size, it.Rotation = clamp(it.Size, 0.08, 0.6), clamp(it.Rotation, -180, 180)
		}
		items, _ := json.Marshal(c.Items)
		if _, err := s.db().Exec(ctx, "replace into archer_wallet_card(user_id, bg_unique_id, items, updated) values (?, ?, ?, ?)", uid, c.BgUniqueId, string(items), time.Now().Unix()); err != nil {
			http.Error(w, `{"error":"не сохранилось"}`, http.StatusInternalServerError)
			return
		}
		writeJSON(w, map[string]string{"ok": "1"})
	case "upload":
		doc, err := s.cardUpload(ctx, uid, r)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			writeJSON(w, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, doc)
	default:
		http.NotFound(w, r)
	}
}

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// cardUpload - a photo is kept as is (image/jpeg|png|webp), a GIF is converted to a WebM video (like a video sticker)
func (s *Service) cardUpload(ctx context.Context, uid int64, r *http.Request) (*cardStickerRow, error) {
	if s.gc == nil || s.gc.minio == nil {
		return nil, fmt.Errorf("хранилище недоступно")
	}
	if err := r.ParseMultipartForm(16 << 20); err != nil {
		return nil, fmt.Errorf("файл до 15 МБ")
	}
	f, hdr, err := r.FormFile("file")
	if err != nil {
		return nil, fmt.Errorf("нет файла")
	}
	defer f.Close()
	data, _ := io.ReadAll(io.LimitReader(f, 16<<20))
	mime := http.DetectContentType(data)
	switch {
	case mime == "image/gif" || strings.HasSuffix(strings.ToLower(hdr.Filename), ".gif") || mime == "video/mp4":
		webm, err := toWebm(data)
		if err != nil {
			return nil, fmt.Errorf("не удалось обработать GIF")
		}
		data, mime = webm, "video/webm"
	case mime == "image/jpeg" || mime == "image/png" || mime == "image/webp":
	default:
		return nil, fmt.Errorf("поддерживаются фото (JPG, PNG, WebP) и GIF")
	}
	id := docIdFor(fmt.Sprintf("card:%d:%d", uid, time.Now().UnixNano()))
	if _, err = s.gc.minio.PutObject(ctx, s.gc.bucket, fmt.Sprintf("%d.dat", id), bytes.NewReader(data), int64(len(data)),
		minio.PutObjectOptions{ContentType: mime}); err != nil {
		return nil, fmt.Errorf("не сохранилось")
	}
	_, _ = s.db().Exec(ctx, "insert into archer_card_media(doc_id, user_id, mime, size, created) values (?, ?, ?, ?, ?)", id, uid, mime, len(data), time.Now().Unix())
	return &cardStickerRow{DocId: id, Mime: mime}, nil
}

func toWebm(gif []byte) ([]byte, error) {
	dir, err := os.MkdirTemp("", "card")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	in, out := filepath.Join(dir, "in.gif"), filepath.Join(dir, "out.webm")
	if err = os.WriteFile(in, gif, 0600); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ffmpeg", "-y", "-loglevel", "error", "-i", in, "-t", "3", "-an",
		"-vf", "scale='if(gt(iw,ih),512,-2)':'if(gt(iw,ih),-2,512)',fps=30", "-c:v", "libvpx-vp9", "-b:v", "400k", "-pix_fmt", "yuva420p", out)
	if err = cmd.Run(); err != nil {
		return nil, err
	}
	return os.ReadFile(out)
}

// cardMediaDoc - an uploaded photo / GIF as a document (for messages.getCustomEmojiDocuments)
func (s *Service) cardMediaDoc(ctx context.Context, id int64) *mtproto.Document {
	var m struct {
		Mime    string `db:"mime"`
		Size    int64  `db:"size"`
		Created int32  `db:"created"`
	}
	if err := s.db().QueryRowPartial(ctx, &m, "select mime, size, created from archer_card_media where doc_id = ? limit 1", id); err != nil {
		return nil
	}
	attrs := []*mtproto.DocumentAttribute{}
	if m.Mime == "video/webm" {
		attrs = append(attrs, mtproto.MakeTLDocumentAttributeVideo(&mtproto.DocumentAttribute{W: 512, H: 512, Duration: 3, Duration_FLOAT64: 3, Duration_INT32: 3}).To_DocumentAttribute(),
			mtproto.MakeTLDocumentAttributeSticker(&mtproto.DocumentAttribute{Alt: "🖼", Stickerset: mtproto.MakeTLInputStickerSetEmpty(nil).To_InputStickerSet()}).To_DocumentAttribute(),
			mtproto.MakeTLDocumentAttributeFilename(&mtproto.DocumentAttribute{FileName: "card.webm"}).To_DocumentAttribute())
	} else {
		attrs = append(attrs, mtproto.MakeTLDocumentAttributeImageSize(&mtproto.DocumentAttribute{W: 512, H: 512}).To_DocumentAttribute(),
			mtproto.MakeTLDocumentAttributeFilename(&mtproto.DocumentAttribute{FileName: "card.jpg"}).To_DocumentAttribute())
	}
	return mtproto.MakeTLDocument(&mtproto.Document{
		Id: id, AccessHash: int64(storageUnknown)<<32 | int64(id&0x7fffffff), FileReference: []byte{},
		Date: m.Created, MimeType: m.Mime, Size2: m.Size, Size2_INT32: int32(m.Size), Size2_INT64: m.Size, DcId: 1, Attributes: attrs,
	}).To_Document()
}

// cardMedia - GET /card/media/<docId>: the file of a catalogue sticker or a card upload (editor previews)
func (s *Service) cardMedia(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(strings.TrimPrefix(r.URL.Path, "/card/media/"), 10, 64)
	if err != nil || s.gc == nil || s.gc.minio == nil {
		http.NotFound(w, r)
		return
	}
	var m struct {
		Mime string `db:"mime"`
	}
	if err = s.db().QueryRowPartial(r.Context(), &m, "select mime from archer_stickers where doc_id = ? union all select mime from archer_card_media where doc_id = ? limit 1", id, id); err != nil {
		http.NotFound(w, r)
		return
	}
	obj, err := s.gc.minio.GetObject(r.Context(), s.gc.bucket, fmt.Sprintf("%d.dat", id), minio.GetObjectOptions{})
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer obj.Close()
	w.Header().Set("Content-Type", m.Mime)
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = io.Copy(w, obj)
}
