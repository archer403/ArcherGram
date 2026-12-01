package service

// Sticker and custom-emoji catalogue for ArcherGram, filled automatically through the official Telegram Bot API
// (the ArcherGram bot's token, env ARCHER_BOT_TOKEN):
//   - discovery: custom-emoji ids that ArcherGram apps ask for (built-in emoji of the Telegram client: statuses,
//     reactions, ...) are resolved with getCustomEmojiStickers -> their set names; sets opened by link
//     (t.me/addstickers/..., t.me/addemoji/...) are queued too; a few seed names start the catalogue;
//   - import: getStickerSet + getFile, files go to our MinIO (documents/<id>.dat); a custom emoji keeps its
//     original id as the document id, so ids referenced by the client resolve on our server;
//   - re-sync every 12 hours (new stickers added, removed ones dropped), duplicates skipped by file_unique_id;
//   - every attempt is written to archer_sticker_log (shown in the admin panel).

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/zeromicro/go-zero/core/logx"
)

// seed sets: Telegram's public packs of animated emoji (more come by discovery)
var stickerSeeds = []string{"AnimatedEmojies", "EmojiAnimations"}

// sets the client uses for animated emoji / effects, not shown as sticker packs
var specialSets = map[string]bool{"animatedemojies": true, "emojianimations": true, "tg_placeholders_android": true}

type botAPI struct {
	token string
	cl    *http.Client
	mu    sync.Mutex
	last  time.Time
}

func newBotAPI() *botAPI {
	t := strings.TrimSpace(os.Getenv("ARCHER_BOT_TOKEN"))
	if t == "" {
		return nil
	}
	return &botAPI{token: t, cl: &http.Client{Timeout: 60 * time.Second}}
}

func (b *botAPI) wait() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if d := 120*time.Millisecond - time.Since(b.last); d > 0 {
		time.Sleep(d)
	}
	b.last = time.Now()
}

func (b *botAPI) call(ctx context.Context, method string, params interface{}, out interface{}) error {
	b.wait()
	body, _ := json.Marshal(params)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.telegram.org/bot"+b.token+"/"+method, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := b.cl.Do(req)
	if err != nil {
		return fmt.Errorf("%s: network error", method) // never include the URL: it contains the token
	}
	defer resp.Body.Close()
	var r struct {
		Ok          bool            `json:"ok"`
		Result      json.RawMessage `json:"result"`
		Description string          `json:"description"`
	}
	if err = json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return fmt.Errorf("%s: bad answer", method)
	}
	if !r.Ok {
		return fmt.Errorf("%s: %s", method, r.Description)
	}
	return json.Unmarshal(r.Result, out)
}

func (b *botAPI) download(ctx context.Context, fileId string) ([]byte, error) {
	var f struct {
		FilePath string `json:"file_path"`
	}
	if err := b.call(ctx, "getFile", map[string]string{"file_id": fileId}, &f); err != nil {
		return nil, err
	}
	b.wait()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.telegram.org/file/bot"+b.token+"/"+f.FilePath, nil)
	resp, err := b.cl.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download: network error")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("download: http %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 25<<20))
}

type botSticker struct {
	FileId        string `json:"file_id"`
	FileUniqueId  string `json:"file_unique_id"`
	Type          string `json:"type"`
	Width         int32  `json:"width"`
	Height        int32  `json:"height"`
	IsAnimated    bool   `json:"is_animated"`
	IsVideo       bool   `json:"is_video"`
	Emoji         string `json:"emoji"`
	SetName       string `json:"set_name"`
	CustomEmojiId string `json:"custom_emoji_id"`
	FileSize      int64  `json:"file_size"`
	// a monochrome custom emoji repainted in the text / accent color (Telegram's text_color emoji)
	NeedsRepainting bool `json:"needs_repainting"`
}

type botStickerSet struct {
	Name        string       `json:"name"`
	Title       string       `json:"title"`
	StickerType string       `json:"sticker_type"`
	Stickers    []botSticker `json:"stickers"`
}

func (s *Service) stickerLog(ctx context.Context, ref, status, msg string) {
	if len(msg) > 500 {
		msg = msg[:500]
	}
	_, _ = s.db().Exec(ctx, "insert into archer_sticker_log(ref, status, message, date) values (?, ?, ?, ?)", ref, status, msg, time.Now().Unix())
}

// queueSticker - something to import later: kind "set" (short name) or "emoji" (custom emoji id)
func (s *Service) queueSticker(ctx context.Context, kind, value string) {
	if value == "" || len(value) > 64 {
		return
	}
	_, _ = s.db().Exec(ctx, "insert ignore into archer_sticker_queue(kind, value, status, tries, created) values (?, ?, 'new', 0, ?)", kind, value, time.Now().Unix())
}

func stickerMime(st botSticker) (mime, fname string) {
	switch {
	case st.IsAnimated:
		return "application/x-tgsticker", "sticker.tgs"
	case st.IsVideo:
		return "video/webm", "sticker.webm"
	default:
		return "image/webp", "sticker.webp"
	}
}

// importSet - imports or re-syncs one set by its short name
func (s *Service) importSet(ctx context.Context, b *botAPI, name string) error {
	var set botStickerSet
	if err := b.call(ctx, "getStickerSet", map[string]string{"name": name}, &set); err != nil {
		s.stickerLog(ctx, "set:"+name, "fail", err.Error())
		return err
	}
	kind := "regular"
	if specialSets[strings.ToLower(set.Name)] {
		kind = "special"
	}
	switch {
	case kind == "special":
	case set.StickerType == "custom_emoji":
		kind = "emoji"
	case set.StickerType == "mask":
		kind = "mask"
	}
	animated, videos := false, false
	for _, st := range set.Stickers {
		animated = animated || st.IsAnimated
		videos = videos || st.IsVideo
	}
	setId := docIdFor("set:" + strings.ToLower(set.Name))
	_, err := s.db().Exec(ctx, `insert into archer_sticker_sets(id, access_hash, short_name, title, kind, animated, videos, count, published, source, created, synced)
 values (?, ?, ?, ?, ?, ?, ?, ?, 1, 'telegram-bot-api', ?, ?)
 on duplicate key update title = values(title), kind = values(kind), animated = values(animated), videos = values(videos), count = values(count), synced = values(synced)`,
		setId, docIdFor("seth:"+strings.ToLower(set.Name)), set.Name, set.Title, kind, animated, videos, len(set.Stickers), time.Now().Unix(), time.Now().Unix())
	if err != nil {
		s.stickerLog(ctx, "set:"+name, "fail", err.Error())
		return err
	}
	added, failed := 0, 0
	keep := make([]string, 0, len(set.Stickers))
	for i, st := range set.Stickers {
		var docId int64
		if st.CustomEmojiId != "" {
			docId, _ = strconv.ParseInt(st.CustomEmojiId, 10, 64)
		}
		if docId == 0 {
			docId = docIdFor("st:" + st.FileUniqueId)
		}
		keep = append(keep, strconv.FormatInt(docId, 10))
		var have struct {
			C int32 `db:"c"`
		}
		_ = s.db().QueryRowPartial(ctx, &have, "select count(*) c from archer_stickers where doc_id = ?", docId)
		if have.C > 0 {
			_, _ = s.db().Exec(ctx, "update archer_stickers set set_id = ?, pos = ?, emoji = ?, text_color = ? where doc_id = ?", setId, i, st.Emoji, st.NeedsRepainting, docId)
			continue
		}
		data, err := b.download(ctx, st.FileId)
		if err != nil || len(data) == 0 {
			failed++
			continue
		}
		mime, _ := stickerMime(st)
		if _, err = s.gc.minio.PutObject(ctx, s.gc.bucket, fmt.Sprintf("%d.dat", docId), bytes.NewReader(data), int64(len(data)),
			minio.PutObjectOptions{ContentType: mime}); err != nil {
			failed++
			continue
		}
		cid, _ := strconv.ParseInt(st.CustomEmojiId, 10, 64)
		if _, err = s.db().Exec(ctx, `insert ignore into archer_stickers(doc_id, set_id, pos, emoji, src_file_unique_id, src_custom_emoji_id, mime, w, h, size, created, text_color)
 values (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, docId, setId, i, st.Emoji, st.FileUniqueId, cid, mime, st.Width, st.Height, len(data), time.Now().Unix(), st.NeedsRepainting); err == nil {
			added++
		}
	}
	if len(keep) > 0 {
		_, _ = s.db().Exec(ctx, "delete from archer_stickers where set_id = ? and doc_id not in ("+strings.Join(keep, ",")+")", setId)
	}
	s.stickerLog(ctx, "set:"+name, "ok", fmt.Sprintf("%s: %d шт., новых %d, ошибок %d", set.Title, len(set.Stickers), added, failed))
	return nil
}

// resolveEmojiIds - custom emoji ids -> their sets (queued for import)
func (s *Service) resolveEmojiIds(ctx context.Context, b *botAPI, ids []string) {
	var list []botSticker
	if err := b.call(ctx, "getCustomEmojiStickers", map[string]interface{}{"custom_emoji_ids": ids}, &list); err != nil {
		s.stickerLog(ctx, "emoji:"+strings.Join(ids, ","), "fail", err.Error())
		return
	}
	found := map[string]bool{}
	for _, st := range list {
		if st.SetName != "" {
			found[st.SetName] = true
		}
	}
	for n := range found {
		s.queueSticker(ctx, "set", n)
	}
	s.stickerLog(ctx, fmt.Sprintf("emoji:%d ids", len(ids)), "ok", fmt.Sprintf("найдено наборов: %d", len(found)))
}

// stickerLoop - the scheduler: queue every minute, full re-sync every 12 hours
func (s *Service) stickerLoop() {
	b := newBotAPI()
	if b == nil || s.gc == nil || s.gc.minio == nil {
		logx.Infof("stickers: ARCHER_BOT_TOKEN not set, catalogue sync is off")
		return
	}
	time.Sleep(30 * time.Second)
	ctx := context.Background()
	for _, n := range stickerSeeds {
		s.queueSticker(ctx, "set", n)
	}
	lastFull := time.Time{}
	for {
		// custom emoji ids -> sets, 100 per request
		var em []struct {
			Value string `db:"value"`
		}
		_ = s.db().QueryRowsPartial(ctx, &em, "select value from archer_sticker_queue where kind = 'emoji' and status = 'new' limit 100")
		if len(em) > 0 {
			ids := make([]string, 0, len(em))
			for _, v := range em {
				ids = append(ids, v.Value)
			}
			s.resolveEmojiIds(ctx, b, ids)
			_, _ = s.db().Exec(ctx, "update archer_sticker_queue set status = 'done' where kind = 'emoji' and value in ('"+strings.Join(ids, "','")+"')")
		}
		var sets []struct {
			Value string `db:"value"`
			Tries int32  `db:"tries"`
		}
		_ = s.db().QueryRowsPartial(ctx, &sets, "select value, tries from archer_sticker_queue where kind = 'set' and status = 'new' limit 5")
		for _, v := range sets {
			err := s.importSet(ctx, b, v.Value)
			st := "done"
			if err != nil && v.Tries < 3 {
				st = "new"
			} else if err != nil {
				st = "failed"
			}
			_, _ = s.db().Exec(ctx, "update archer_sticker_queue set status = ?, tries = tries + 1 where kind = 'set' and value = ?", st, v.Value)
		}
		if time.Since(lastFull) > 12*time.Hour {
			lastFull = time.Now()
			var all []struct {
				Name string `db:"short_name"`
			}
			_ = s.db().QueryRowsPartial(ctx, &all, "select short_name from archer_sticker_sets where source = 'telegram-bot-api'")
			for _, v := range all {
				_ = s.importSet(ctx, b, v.Name)
			}
		}
		time.Sleep(time.Minute)
	}
}

// setNameFromLink - "t.me/addstickers/Name", "addemoji/Name" or the bare name
func setNameFromLink(v string) string {
	v = strings.TrimSpace(v)
	if u, err := url.Parse(v); err == nil && u.Host != "" {
		v = u.Path
	}
	v = strings.Trim(v, "/")
	if i := strings.LastIndex(v, "/"); i >= 0 {
		v = v[i+1:]
	}
	return v
}
