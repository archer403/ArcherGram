package service

// ArcherGram Mini Apps: the bot menu button ("Open"), web_app keyboard buttons and messages.request*WebView.
// The mini app gets tgWebAppData (initData) signed exactly like Telegram's: secret = HMAC-SHA256("WebAppData", bot token),
// hash = hex(HMAC-SHA256(secret, data_check_string)), so a bot can check it with its own token.
// BotFather's own mini app is served by this process at /botfather/ (market.archergram.com/botfather/ in production).

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/proto/mtproto/rpc/metadata"
	"github.com/teamgram/teamgram-server/app/bff/configuration/apphook"
	"github.com/zeromicro/go-zero/core/logx"
)

//go:embed botfather_app.html
var botFatherAppHTML []byte

var botFatherId int64

// botFatherAppURL - where BotFather's mini app lives
func botFatherAppURL() string {
	if strings.Contains(adminBaseURL, "admin.archergram.com") {
		return "https://market.archergram.com/botfather/"
	}
	return strings.TrimRight(adminBaseURL, "/") + "/botfather/"
}

func (s *Service) botToken(ctx context.Context, botId int64) string {
	var t struct {
		Token string `db:"token"`
	}
	_ = s.db().QueryRowPartial(ctx, &t, "select token from bots where bot_id = ? limit 1", botId)
	return t.Token
}

func (s *Service) botMenuURL(ctx context.Context, botId int64) string {
	if botId != 0 && botId == botFatherId {
		return botFatherAppURL()
	}
	var m struct {
		Url string `db:"url"`
	}
	_ = s.db().QueryRowPartial(ctx, &m, "select url from archer_bot_menu where bot_id = ? limit 1", botId)
	return m.Url
}

func (s *Service) registerMiniApps() {
	apphook.BotMenuButton = func(ctx context.Context, botId int64) *mtproto.BotMenuButton {
		u := s.botMenuURL(ctx, botId)
		if u == "" {
			return nil
		}
		return mtproto.MakeTLBotMenuButton(&mtproto.BotMenuButton{Text: "Open", Url: u}).To_BotMenuButton()
	}
}

func webAppSign(token string, fields map[string]string) string {
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	lines := make([]string, 0, len(keys))
	for _, k := range keys {
		lines = append(lines, k+"="+fields[k])
	}
	secret := hmac.New(sha256.New, []byte("WebAppData"))
	secret.Write([]byte(token))
	h := hmac.New(sha256.New, secret.Sum(nil))
	h.Write([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(h.Sum(nil))
}

// webAppURL - the mini app url with #tgWebAppData for this user
func (s *Service) webAppURL(ctx context.Context, userId, botId int64, base string, theme *mtproto.DataJSON, startParam string) (string, error) {
	if base == "" {
		base = s.botMenuURL(ctx, botId)
	}
	if !strings.HasPrefix(base, "https://") && !strings.HasPrefix(base, "http://") {
		return "", mtproto.ErrUrlInvalid
	}
	var u struct {
		First    string `db:"first_name"`
		Last     string `db:"last_name"`
		Username string `db:"username"`
		Premium  bool   `db:"premium"`
	}
	_ = s.db().QueryRowPartial(ctx, &u, "select first_name, last_name, username, premium from users where id = ? limit 1", userId)
	user := map[string]interface{}{"id": userId, "first_name": u.First, "language_code": "ru", "allows_write_to_pm": true}
	if u.Last != "" {
		user["last_name"] = u.Last
	}
	if u.Username != "" {
		user["username"] = u.Username
	}
	if u.Premium {
		user["is_premium"] = true
	}
	uj, _ := json.Marshal(user)
	fields := map[string]string{
		"query_id":  fmt.Sprintf("AAG%d", rand.Int63()),
		"user":      string(uj),
		"auth_date": strconv.FormatInt(time.Now().Unix(), 10),
	}
	if startParam != "" {
		fields["start_param"] = startParam
	}
	fields["hash"] = webAppSign(s.botToken(ctx, botId), fields)
	q := url.Values{}
	for k, v := range fields {
		q.Set(k, v)
	}
	themeJSON := "{}"
	if theme != nil && theme.GetData() != "" {
		themeJSON = normalizeTheme(theme.GetData())
	}
	frag := "tgWebAppData=" + url.QueryEscape(q.Encode()) + "&tgWebAppVersion=8.0&tgWebAppPlatform=android&tgWebAppThemeParams=" + url.QueryEscape(themeJSON)
	if startParam != "" {
		frag += "&tgWebAppStartParam=" + url.QueryEscape(startParam)
	}
	return base + "#" + frag, nil
}

// normalizeTheme - the Android app sends theme colors as ARGB ints; mini apps get "#rrggbb" (as Telegram's server does)
func normalizeTheme(raw string) string {
	var m map[string]interface{}
	if json.Unmarshal([]byte(raw), &m) != nil {
		return "{}"
	}
	out := map[string]string{}
	for k, v := range m {
		switch c := v.(type) {
		case float64:
			out[k] = fmt.Sprintf("#%06x", uint32(int64(c))&0xffffff)
		case string:
			out[k] = c
		}
	}
	b, _ := json.Marshal(out)
	return string(b)
}

func webViewResult(u string) *mtproto.WebViewResult {
	return mtproto.MakeTLWebViewResultUrl(&mtproto.WebViewResult{Url: u, QueryId_FLAGINT64: nil, Fullsize: true}).To_WebViewResult()
}

// MessagesRequestWebView - the menu button or a web_app keyboard button
func (s *Service) MessagesRequestWebView(ctx context.Context, in *mtproto.TLMessagesRequestWebView) (*mtproto.WebViewResult, error) {
	md := metadata.RpcMetadataFromIncoming(ctx)
	u, err := s.webAppURL(ctx, md.UserId, in.GetBot().GetUserId(), in.GetUrl().GetValue(), in.GetThemeParams(), in.GetStartParam().GetValue())
	if err != nil {
		return nil, err
	}
	return webViewResult(u), nil
}

// MessagesRequestMainWebView - the bot's main mini app
func (s *Service) MessagesRequestMainWebView(ctx context.Context, in *mtproto.TLMessagesRequestMainWebView) (*mtproto.WebViewResult, error) {
	md := metadata.RpcMetadataFromIncoming(ctx)
	u, err := s.webAppURL(ctx, md.UserId, in.GetBot().GetUserId(), "", in.GetThemeParams(), in.GetStartParam().GetValue())
	if err != nil {
		return nil, err
	}
	return webViewResult(u), nil
}

// MessagesRequestSimpleWebView413A3E73 - a keyboard web_app button / attachment menu
func (s *Service) MessagesRequestSimpleWebView413A3E73(ctx context.Context, in *mtproto.TLMessagesRequestSimpleWebView413A3E73) (*mtproto.WebViewResult, error) {
	md := metadata.RpcMetadataFromIncoming(ctx)
	u, err := s.webAppURL(ctx, md.UserId, in.GetBot().GetUserId(), in.GetUrl().GetValue(), in.GetThemeParams(), in.GetStartParam().GetValue())
	if err != nil {
		return nil, err
	}
	return webViewResult(u), nil
}

// MessagesRequestSimpleWebView1A46500A - the same for older layers
func (s *Service) MessagesRequestSimpleWebView1A46500A(ctx context.Context, in *mtproto.TLMessagesRequestSimpleWebView1A46500A) (*mtproto.SimpleWebViewResult, error) {
	md := metadata.RpcMetadataFromIncoming(ctx)
	u, err := s.webAppURL(ctx, md.UserId, in.GetBot().GetUserId(), in.GetUrl().GetValue(), in.GetThemeParams(), in.GetStartParam().GetValue())
	if err != nil {
		return nil, err
	}
	return mtproto.MakeTLSimpleWebViewResultUrl(&mtproto.SimpleWebViewResult{Url: u}).To_SimpleWebViewResult(), nil
}

// MessagesProlongWebView - keep-alive of an open mini app
func (s *Service) MessagesProlongWebView(ctx context.Context, in *mtproto.TLMessagesProlongWebView) (*mtproto.Bool, error) {
	return mtproto.BoolTrue, nil
}

// BotsGetBotMenuButton
func (s *Service) BotsGetBotMenuButton(ctx context.Context, in *mtproto.TLBotsGetBotMenuButton) (*mtproto.BotMenuButton, error) {
	if mb := apphook.BotMenuButton(ctx, in.GetUserId().GetUserId()); mb != nil {
		return mb, nil
	}
	return mtproto.MakeTLBotMenuButtonDefault(nil).To_BotMenuButton(), nil
}

// ---------------------------------------------------------------- BotFather mini app (HTTP)

// webAppUser - checks initData (signed with BotFather's token) and returns the user id
func (s *Service) webAppUser(ctx context.Context, r *http.Request) int64 {
	raw := r.Header.Get("X-Init-Data")
	q, err := url.ParseQuery(raw)
	if err != nil || q.Get("hash") == "" {
		return 0
	}
	fields := map[string]string{}
	for k := range q {
		if k != "hash" {
			fields[k] = q.Get(k)
		}
	}
	if !hmac.Equal([]byte(webAppSign(s.botToken(ctx, botFatherId), fields)), []byte(q.Get("hash"))) {
		return 0
	}
	if ts, _ := strconv.ParseInt(q.Get("auth_date"), 10, 64); time.Now().Unix()-ts > 24*3600 {
		return 0
	}
	var u struct {
		Id int64 `json:"id"`
	}
	_ = json.Unmarshal([]byte(q.Get("user")), &u)
	return u.Id
}

func jsonOut(w http.ResponseWriter, code int, v interface{}) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Service) botFatherApp(w http.ResponseWriter, r *http.Request) {
	path := strings.Trim(strings.TrimPrefix(r.URL.Path, "/botfather"), "/")
	if strings.HasPrefix(path, "emoji/") {
		s.emojiWebHandler(w, r, strings.TrimPrefix(path, "emoji/"))
		return
	}
	if path == "" || !strings.HasPrefix(path, "api/") {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(botFatherAppHTML)
		return
	}
	ctx := r.Context()
	uid := s.webAppUser(ctx, r)
	if uid == 0 || botFatherId == 0 {
		jsonOut(w, http.StatusUnauthorized, map[string]string{"error": "Откройте мини-приложение из чата с @BotFather."})
		return
	}
	bf := &botFather{s: s, id: botFatherId}
	parts := strings.Split(strings.TrimPrefix(path, "api/"), "/")
	var body map[string]string
	if r.Method == http.MethodPost {
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body)
	}
	if parts[0] == "bots" && r.Method == http.MethodGet {
		list := []map[string]interface{}{}
		for _, b := range bf.myBots(ctx, uid) {
			list = append(list, map[string]interface{}{"id": strconv.FormatInt(b.Id, 10), "name": b.Name, "username": b.Username})
		}
		jsonOut(w, 200, map[string]interface{}{"bots": list})
		return
	}
	if parts[0] == "create" && r.Method == http.MethodPost {
		name, username := strings.TrimSpace(body["name"]), strings.TrimPrefix(strings.TrimSpace(body["username"]), "@")
		if l := len([]rune(name)); l == 0 || l > 64 {
			jsonOut(w, 400, map[string]string{"error": "Имя должно быть от 1 до 64 символов."})
			return
		}
		if !reBotUsername.MatchString(username) {
			jsonOut(w, 400, map[string]string{"error": "Имя пользователя должно заканчиваться на «bot» и содержать 5–32 символа: латиница, цифры и _."})
			return
		}
		var n struct {
			N int64 `db:"n"`
		}
		_ = s.db().QueryRowPartial(ctx, &n, "select count(*) n from username where username = ?", username)
		if n.N > 0 {
			jsonOut(w, 400, map[string]string{"error": "Это имя пользователя уже занято."})
			return
		}
		if len(bf.myBots(ctx, uid)) >= 20 {
			jsonOut(w, 400, map[string]string{"error": "Нельзя создать больше 20 ботов."})
			return
		}
		id, _, err := s.createBotUser(ctx, uid, name, username, "", false)
		if err != nil {
			logx.Errorf("botfather app: create: %v", err)
			jsonOut(w, 500, map[string]string{"error": "Не удалось создать бота."})
			return
		}
		jsonOut(w, 200, map[string]string{"id": strconv.FormatInt(id, 10)})
		return
	}
	if parts[0] != "bot" || len(parts) < 2 {
		jsonOut(w, 404, map[string]string{"error": "not found"})
		return
	}
	id, _ := strconv.ParseInt(parts[1], 10, 64)
	b := bf.findMyBotById(ctx, uid, id)
	if b == nil {
		jsonOut(w, 404, map[string]string{"error": "Бот не найден."})
		return
	}
	action := ""
	if len(parts) > 2 {
		action = parts[2]
	}
	switch {
	case action == "" && r.Method == http.MethodGet:
		desc, about, cmds, groups, history, menuUrl := bf.botInfo(ctx, id)
		jsonOut(w, 200, map[string]interface{}{
			"id": strconv.FormatInt(b.Id, 10), "name": b.Name, "username": b.Username, "token": b.Token, "api": bapiBaseURL(),
			"description": desc, "about": about, "commands": strings.Join(cmds, "\n"),
			"groups": groups, "privacy": !history, "menuUrl": menuUrl,
		})
	case action == "info" && r.Method == http.MethodPost:
		name := strings.TrimSpace(body["name"])
		if l := len([]rune(name)); l == 0 || l > 64 {
			jsonOut(w, 400, map[string]string{"error": "Имя должно быть от 1 до 64 символов."})
			return
		}
		if len([]rune(body["about"])) > 120 || len([]rune(body["description"])) > 512 {
			jsonOut(w, 400, map[string]string{"error": "«О боте» — до 120 символов, описание — до 512."})
			return
		}
		_, _ = s.db().Exec(ctx, "update users set first_name = ?, about = ? where id = ?", name, body["about"], id)
		_, _ = s.db().Exec(ctx, "update bots set description = ?, bot_info_version = bot_info_version + 1 where bot_id = ?", body["description"], id)
		s.flushUser(ctx, id)
		jsonOut(w, 200, map[string]bool{"ok": true})
	case action == "revoke" && r.Method == http.MethodPost:
		token := fmt.Sprintf("%d:%s", b.Id, randomToken())
		_, _ = s.db().Exec(ctx, "update bots set token = ? where bot_id = ?", token, b.Id)
		jsonOut(w, 200, map[string]string{"token": token})
	case action == "commands" && r.Method == http.MethodPost:
		_, _ = s.db().Exec(ctx, "delete from bot_commands where bot_id = ?", id)
		n := 0
		for _, line := range strings.Split(body["commands"], "\n") {
			p := strings.SplitN(line, "-", 2)
			if len(p) != 2 {
				continue
			}
			c := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(p[0]), "/"))
			d := strings.TrimSpace(p[1])
			if c == "" || d == "" || len(c) > 32 {
				continue
			}
			_, _ = s.db().Exec(ctx, "insert into bot_commands(bot_id, command, description) values (?, ?, ?)", id, c, d)
			n++
		}
		_, _ = s.db().Exec(ctx, "update bots set bot_info_version = bot_info_version + 1 where bot_id = ?", id)
		s.flushUser(ctx, id)
		jsonOut(w, 200, map[string]int{"count": n})
	case action == "settings" && r.Method == http.MethodPost:
		groups, privacy := body["groups"] == "1", body["privacy"] == "1"
		_, _ = s.db().Exec(ctx, "update bots set bot_nochats = ?, bot_chat_history = ?, bot_info_version = bot_info_version + 1 where bot_id = ?", !groups, !privacy, id)
		menuUrl := strings.TrimSpace(body["menuUrl"])
		if menuUrl == "" {
			_, _ = s.db().Exec(ctx, "delete from archer_bot_menu where bot_id = ?", id)
		} else if strings.HasPrefix(menuUrl, "https://") && len(menuUrl) <= 512 {
			_, _ = s.db().Exec(ctx, "replace into archer_bot_menu(bot_id, text, url) values (?, 'Open', ?)", id, menuUrl)
		} else {
			jsonOut(w, 400, map[string]string{"error": "Ссылка мини-приложения должна начинаться с https://"})
			return
		}
		s.flushUser(ctx, id)
		jsonOut(w, 200, map[string]bool{"ok": true})
	case action == "transfer" && r.Method == http.MethodPost:
		name := strings.TrimPrefix(strings.TrimSpace(body["username"]), "@")
		var to struct {
			Id int64 `db:"peer_id"`
		}
		if err := s.db().QueryRowPartial(ctx, &to, "select n.peer_id from username n join users u on u.id = n.peer_id where n.username = ? and n.peer_type = ? and n.deleted = 0 and u.is_bot = 0 limit 1", name, mtproto.PEER_USER); err != nil || to.Id == 0 || to.Id == uid {
			jsonOut(w, 400, map[string]string{"error": "Пользователь не найден."})
			return
		}
		_, _ = s.db().Exec(ctx, "update bots set creator_user_id = ? where bot_id = ?", to.Id, id)
		jsonOut(w, 200, map[string]bool{"ok": true})
	case action == "delete" && r.Method == http.MethodPost:
		bf.deleteBot(ctx, id)
		jsonOut(w, 200, map[string]bool{"ok": true})
	default:
		jsonOut(w, 404, map[string]string{"error": "not found"})
	}
}

func (bf *botFather) findMyBotById(ctx context.Context, uid, id int64) *myBot {
	for _, b := range bf.myBots(ctx, uid) {
		if b.Id == id {
			bb := b
			return &bb
		}
	}
	return nil
}
