package service

// "Log in with ArcherGram" for market.archergram.com, like Telegram's login confirmation:
// the site asks for a phone number or @username, the ArcherGram Market bot sends the account a request with the
// device, browser and IP and two buttons - "Авторизоваться" / "Отклонить"; the page polls and is signed in on approval.
// The request is bound to the browser by a random secret the page keeps; it lives 5 minutes.

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zeromicro/go-zero/core/logx"
)

const marketBotUsername = "ArcherMarketBot"

type marketAuthReq struct {
	id       string
	secret   string
	userId   int64
	ip       string
	device   string
	created  time.Time
	state    string // wait, ok, no
	msgId    int32
	consumed bool
}

var (
	marketAuthMu  sync.Mutex
	marketAuths   = map[string]*marketAuthReq{}
	marketBotId   int64
	marketAuthHit = map[string][]time.Time{} // ip -> recent requests
)

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// the market bot: sends login requests and alerts
func (s *Service) startMarketBot() {
	go func() {
		time.Sleep(25 * time.Second)
		ctx := context.Background()
		for {
			var u struct {
				Id int64 `db:"peer_id"`
			}
			if err := s.db().QueryRowPartial(ctx, &u, "select peer_id from username where username = ? and deleted = 0 limit 1", marketBotUsername); err == nil && u.Id != 0 {
				marketBotId = u.Id
				break
			}
			id, _, err := s.createBotUser(ctx, 0, "ArcherGram Market", marketBotUsername,
				"Подтверждение входа на market.archergram.com и уведомления маркета: продажи, ставки и аукционы.", true)
			if err == nil {
				_, _ = s.db().Exec(ctx, "update users set about = ? where id = ?", "Вход на ArcherGram Market и уведомления о продажах и аукционах.", id)
				marketBotId = id
				break
			}
			logx.Errorf("market bot: %v", err)
			time.Sleep(time.Minute)
		}
		registerBotCallbacks(marketBotId, s.marketBotCallback)
	}()
}

// deviceOf - "Windows · Яндекс Браузер" from the User-Agent
func deviceOf(ua string) string {
	l := strings.ToLower(ua)
	osName := "Неизвестное устройство"
	switch {
	case strings.Contains(l, "android"):
		osName = "Android"
	case strings.Contains(l, "iphone"), strings.Contains(l, "ipad"):
		osName = "iOS"
	case strings.Contains(l, "windows"):
		osName = "Windows"
	case strings.Contains(l, "mac os"):
		osName = "macOS"
	case strings.Contains(l, "linux"):
		osName = "Linux"
	}
	br := ""
	switch {
	case strings.Contains(l, "yabrowser"):
		br = "Яндекс Браузер"
	case strings.Contains(l, "edg/"):
		br = "Edge"
	case strings.Contains(l, "opr/"), strings.Contains(l, "opera"):
		br = "Opera"
	case strings.Contains(l, "firefox"):
		br = "Firefox"
	case strings.Contains(l, "chrome"):
		br = "Chrome"
	case strings.Contains(l, "safari"):
		br = "Safari"
	}
	if br == "" {
		return osName
	}
	return osName + " · " + br
}

// POST /api/login/request {login: phone or @username} -> {id, secret}
func (s *Service) marketAuthRequest(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	var in struct {
		Login string `json:"login"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in); err != nil || strings.TrimSpace(in.Login) == "" {
		marketErr(w, 400, "bad_request", "Введите номер или имя пользователя ArcherGram")
		return
	}
	if marketBotId == 0 {
		marketErr(w, 503, "not_ready", "Сервис входа запускается, попробуйте через минуту")
		return
	}
	ip := clientIP(r)
	now := time.Now()
	marketAuthMu.Lock()
	hits := marketAuthHit[ip][:0]
	for _, t := range marketAuthHit[ip] {
		if now.Sub(t) < 10*time.Minute {
			hits = append(hits, t)
		}
	}
	if len(hits) >= 8 {
		marketAuthHit[ip] = hits
		marketAuthMu.Unlock()
		marketErr(w, 429, "flood", "Слишком много попыток. Повторите через несколько минут")
		return
	}
	marketAuthHit[ip] = append(hits, now)
	for k, v := range marketAuths {
		if now.Sub(v.created) > 10*time.Minute {
			delete(marketAuths, k)
		}
	}
	marketAuthMu.Unlock()

	login := strings.TrimSpace(in.Login)
	var u struct {
		Id int64 `db:"id"`
	}
	if strings.HasPrefix(login, "@") || reUsername.MatchString(login) {
		_ = s.db().QueryRowPartial(ctx, &u, "select u.id from username n join users u on u.id = n.peer_id where n.username = ? and n.deleted = 0 and n.peer_type = 2 and u.deleted = 0 and u.is_bot = 0 limit 1", strings.TrimPrefix(login, "@"))
	} else {
		_ = s.db().QueryRowPartial(ctx, &u, "select id from users where phone = ? and deleted = 0 and is_bot = 0 limit 1", digitsOnly(login))
	}
	req := &marketAuthReq{id: randHex(12), secret: randHex(16), userId: u.Id, ip: ip, device: deviceOf(r.UserAgent()), created: now, state: "wait"}
	marketAuthMu.Lock()
	marketAuths[req.id] = req
	marketAuthMu.Unlock()
	if u.Id != 0 {
		text := fmt.Sprintf("Авторизация: market.archergram.com\n\nСайт получит доступ к вашему имени, имени пользователя и фото профиля.\n\nУстройство: %s\nIP-адрес: %s\n\nВход запрошен с устройства, указанного выше. Если это были не вы — нажмите «Отклонить».",
			req.device, req.ip)
		s.botSend(ctx, marketBotId, u.Id, text, nil, inlineMarkup([][]kbBtn{
			{cb("Авторизоваться", "ok:"+req.id).with("success", iconOk)},
			{cb("Отклонить", "no:"+req.id).with("danger", iconCross)},
		}))
	}
	// the same answer whether the account exists or not
	marketJSON(w, 200, map[string]interface{}{"id": req.id, "secret": req.secret})
}

// POST /api/login/status {id, secret} -> {state}; on "ok" the session cookie is set (once)
func (s *Service) marketAuthStatus(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Id     string `json:"id"`
		Secret string `json:"secret"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in)
	marketAuthMu.Lock()
	req := marketAuths[in.Id]
	if req == nil || subtle.ConstantTimeCompare([]byte(req.secret), []byte(in.Secret)) != 1 {
		marketAuthMu.Unlock()
		marketErr(w, 404, "expired", "Запрос устарел. Попробуйте ещё раз")
		return
	}
	if time.Since(req.created) > 5*time.Minute && req.state == "wait" {
		req.state = "expired"
	}
	state, uid := req.state, req.userId
	if state == "ok" {
		if req.consumed {
			state = "used"
		}
		req.consumed = true
	}
	marketAuthMu.Unlock()
	if state == "ok" {
		http.SetCookie(w, &http.Cookie{Name: marketCookie, Value: adminSign(uid, time.Now().Add(marketSessionH*time.Hour).Unix()), Path: "/",
			MaxAge: marketSessionH * 3600, HttpOnly: true, Secure: strings.HasPrefix(adminBaseURL, "https:"), SameSite: http.SameSiteLaxMode})
	}
	marketJSON(w, 200, map[string]string{"state": state})
}

// the buttons under the request in the app
func (s *Service) marketBotCallback(ctx context.Context, uid int64, msgId int32, data string) (string, bool) {
	parts := strings.SplitN(data, ":", 2)
	if len(parts) != 2 {
		return "", false
	}
	marketAuthMu.Lock()
	req := marketAuths[parts[1]]
	if req == nil || req.userId != uid || time.Since(req.created) > 5*time.Minute {
		marketAuthMu.Unlock()
		s.botEdit(ctx, marketBotId, uid, msgId, "Запрос на вход устарел.", nil, nil)
		return "Запрос устарел", true
	}
	if req.state != "wait" {
		marketAuthMu.Unlock()
		return "Уже обработано", false
	}
	text := ""
	if parts[0] == "ok" {
		req.state = "ok"
		text = fmt.Sprintf("✅ Вы вошли на market.archergram.com\n\nУстройство: %s\nIP-адрес: %s\n%s",
			req.device, req.ip, time.Now().In(time.FixedZone("MSK", 3*3600)).Format("02.01.2006 15:04")+" (МСК)")
	} else {
		req.state = "no"
		text = fmt.Sprintf("❌ Вход на market.archergram.com отклонён.\n\nУстройство: %s\nIP-адрес: %s", req.device, req.ip)
	}
	marketAuthMu.Unlock()
	s.botEdit(ctx, marketBotId, uid, msgId, text, nil, nil)
	if parts[0] == "ok" {
		return "Вход подтверждён", false
	}
	return "Вход отклонён", false
}

var _ = strconv.Itoa
