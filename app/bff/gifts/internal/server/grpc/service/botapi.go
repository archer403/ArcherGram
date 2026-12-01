package service

// ArcherGram Bot API - the HTTP API a bot's own program uses with the token from BotFather, compatible with
// Telegram's Bot API (https://core.telegram.org/bots/api):
//
//	https://market.archergram.com/bot<token>/<method>        (methods)
//	https://market.archergram.com/file/bot<token>/<file_path> (file downloads)
//
// so the usual libraries (aiogram, python-telegram-bot, Telegraf, grammY, ...) work by switching their API URL.
// Updates come from the bot's message box (what users send it) and from inline button presses
// (messages.getBotCallbackAnswer waits for the bot's answerCallbackQuery); delivered by getUpdates
// (long polling) or by a webhook.

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/proto/mtproto/rpc/metadata"
	"github.com/zeromicro/go-zero/core/logx"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// bapiBaseURL - the public address of the Bot API
func bapiBaseURL() string {
	if strings.Contains(adminBaseURL, "admin.archergram.com") {
		return "https://market.archergram.com"
	}
	return strings.TrimRight(adminBaseURL, "/")
}

type bapiError struct {
	code int
	desc string
}

func (e *bapiError) Error() string { return e.desc }

func bad(format string, a ...interface{}) *bapiError {
	return &bapiError{400, "Bad Request: " + fmt.Sprintf(format, a...)}
}

// ---------------------------------------------------------------- request parameters

type bapiUpload struct {
	name string
	data []byte
}

type bapiReq struct {
	p     map[string]interface{}
	files map[string]bapiUpload
}

const bapiMaxUpload = 50 << 20

func parseBapiReq(r *http.Request) (*bapiReq, error) {
	q := &bapiReq{p: map[string]interface{}{}, files: map[string]bapiUpload{}}
	for k, v := range r.URL.Query() {
		if len(v) > 0 {
			q.p[k] = v[0]
		}
	}
	if r.Method != http.MethodPost {
		return q, nil
	}
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	switch {
	case strings.HasPrefix(ct, "application/json"):
		dec := json.NewDecoder(io.LimitReader(r.Body, 4<<20))
		dec.UseNumber()
		var m map[string]interface{}
		if err := dec.Decode(&m); err != nil && err != io.EOF {
			return nil, err
		}
		for k, v := range m {
			q.p[k] = v
		}
	case strings.HasPrefix(ct, "multipart/form-data"):
		r.Body = http.MaxBytesReader(nil, r.Body, bapiMaxUpload+1<<20)
		if err := r.ParseMultipartForm(8 << 20); err != nil {
			return nil, err
		}
		for k, v := range r.MultipartForm.Value {
			if len(v) > 0 {
				q.p[k] = v[0]
			}
		}
		for k, fs := range r.MultipartForm.File {
			if len(fs) == 0 {
				continue
			}
			f, err := fs[0].Open()
			if err != nil {
				continue
			}
			data, _ := io.ReadAll(io.LimitReader(f, bapiMaxUpload))
			f.Close()
			q.files[k] = bapiUpload{name: fs[0].Filename, data: data}
		}
	default:
		r.Body = http.MaxBytesReader(nil, r.Body, 4<<20)
		if err := r.ParseForm(); err == nil {
			for k, v := range r.PostForm {
				if len(v) > 0 {
					q.p[k] = v[0]
				}
			}
		}
	}
	return q, nil
}

func (q *bapiReq) has(k string) bool {
	v, ok := q.p[k]
	return ok && v != nil
}

func (q *bapiReq) str(k string) string {
	switch v := q.p[k].(type) {
	case nil:
		return ""
	case string:
		return v
	case json.Number:
		return v.String()
	case bool:
		return strconv.FormatBool(v)
	default:
		raw, _ := json.Marshal(v)
		return string(raw)
	}
}

func (q *bapiReq) int(k string) int64 {
	n, _ := strconv.ParseInt(strings.TrimSpace(q.str(k)), 10, 64)
	return n
}

func (q *bapiReq) bool(k string) bool {
	switch strings.ToLower(strings.TrimSpace(q.str(k))) {
	case "true", "1", "yes", "on":
		return true
	}
	return false
}

func (q *bapiReq) obj(k string, out interface{}) error {
	if !q.has(k) {
		return fmt.Errorf("missing")
	}
	return decodeBapiValue(q.p[k], out)
}

// ---------------------------------------------------------------- HTTP

func bapiWrite(w http.ResponseWriter, result interface{}, e *bapiError) {
	w.Header().Set("Content-Type", "application/json")
	if e != nil {
		w.WriteHeader(e.code)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": false, "error_code": e.code, "description": e.desc})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "result": result})
}

// isBotAPIPath - /bot<digits>... (not /botfather/) or /file/bot...
func isBotAPIPath(p string) bool {
	if strings.HasPrefix(p, "/file/bot") {
		return true
	}
	return strings.HasPrefix(p, "/bot") && len(p) > 4 && p[4] >= '0' && p[4] <= '9'
}

func (s *Service) botAPIHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/file/bot") {
		s.bapiFileDownload(w, r)
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/bot")
	slash := strings.IndexByte(rest, '/')
	if slash < 0 {
		bapiWrite(w, nil, &bapiError{404, "Not Found"})
		return
	}
	token, method := rest[:slash], strings.Trim(rest[slash+1:], "/")
	ctx := r.Context()
	botId, ok := s.bapiAuth(ctx, token)
	if !ok {
		bapiWrite(w, nil, &bapiError{401, "Unauthorized"})
		return
	}
	req, err := parseBapiReq(r)
	if err != nil {
		bapiWrite(w, nil, bad("can't parse request: %v", err))
		return
	}
	res, e := s.bapiCall(ctx, botId, method, req)
	bapiWrite(w, res, e)
}

// bapiAuth - "<bot id>:<secret>"; the system bots (BotFather, ID Bot, support: no creator) are not served
func (s *Service) bapiAuth(ctx context.Context, token string) (int64, bool) {
	i := strings.IndexByte(token, ':')
	if i <= 0 {
		return 0, false
	}
	id, err := strconv.ParseInt(token[:i], 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	var b struct {
		Token   string `db:"token"`
		Creator int64  `db:"creator_user_id"`
	}
	if err = s.db().QueryRowPartial(ctx, &b, "select token, creator_user_id from bots where bot_id = ? limit 1", id); err != nil || b.Token == "" {
		return 0, false
	}
	if b.Creator == 0 || subtle.ConstantTimeCompare([]byte(b.Token), []byte(token)) != 1 {
		return 0, false
	}
	return id, true
}

// ---------------------------------------------------------------- per-bot update queue

type bapiQueued struct {
	id      int64
	row     int64 // messages.id of a message update, 0 for others
	kind    string
	payload map[string]interface{}
}

type bapiHook struct {
	Url     string
	Secret  string
	Allowed []string
}

type bapiState struct {
	mu        sync.Mutex
	botId     int64
	next      int64 // next update_id
	cursor    int64 // last messages.id taken into the queue
	saved     string
	q         []bapiQueued
	wake      chan struct{}
	lastPoll  time.Time
	allowed   []string
	hook      bapiHook
	hookRun   bool
	hookErr   string
	hookErrAt int64
	username  string
	privacy   bool
	infoAt    time.Time
}

var bapiStates = struct {
	sync.Mutex
	m map[int64]*bapiState
}{m: map[int64]*bapiState{}}

func (s *Service) bapiState(ctx context.Context, botId int64) *bapiState {
	bapiStates.Lock()
	st := bapiStates.m[botId]
	if st == nil {
		st = &bapiState{botId: botId, wake: make(chan struct{})}
		bapiStates.m[botId] = st
	}
	bapiStates.Unlock()
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.next == 0 {
		var kv struct {
			V string `db:"v"`
		}
		_ = s.db().QueryRowPartial(ctx, &kv, "select v from archer_kv where k = ? limit 1", fmt.Sprintf("bapi:%d", botId))
		if p := strings.Split(kv.V, ":"); len(p) == 2 {
			st.next, _ = strconv.ParseInt(p[0], 10, 64)
			st.cursor, _ = strconv.ParseInt(p[1], 10, 64)
			st.saved = kv.V
		}
		if st.next == 0 {
			// first connection: updates from the last 24 hours, like Telegram keeps them
			var last struct {
				Id int64 `db:"id"`
			}
			_ = s.db().QueryRowPartial(ctx, &last, "select coalesce(max(id), 0) id from messages where user_id = ? and date2 < ?", botId, time.Now().Add(-24*time.Hour).Unix())
			st.next, st.cursor = 1, last.Id
		}
	}
	return st
}

func (st *bapiState) active() bool {
	return st.hook.Url != "" || time.Since(st.lastPoll) < 2*time.Minute
}

// signal - wakes everybody waiting for updates
func (st *bapiState) signal() {
	close(st.wake)
	st.wake = make(chan struct{})
}

// persist - next update_id and the confirmed messages cursor (the row before the first unconfirmed message)
func (s *Service) bapiPersist(st *bapiState) {
	conf := st.cursor
	for _, q := range st.q {
		if q.row > 0 && q.row-1 < conf {
			conf = q.row - 1
		}
	}
	v := fmt.Sprintf("%d:%d", st.next, conf)
	if v == st.saved {
		return
	}
	st.saved = v
	_, _ = s.db().Exec(context.Background(), "replace into archer_kv(k, v) values (?, ?)", fmt.Sprintf("bapi:%d", st.botId), v)
}

func (st *bapiState) push(kind string, row int64, payload map[string]interface{}) int64 {
	id := st.next
	st.next++
	payload["update_id"] = id
	st.q = append(st.q, bapiQueued{id: id, row: row, kind: kind, payload: payload})
	if len(st.q) > 1000 { // Telegram keeps a bounded backlog too
		st.q = st.q[len(st.q)-1000:]
	}
	st.signal()
	return id
}

func (st *bapiState) confirm(offset int64) {
	i := 0
	for i < len(st.q) && st.q[i].id < offset {
		i++
	}
	if i > 0 {
		st.q = append([]bapiQueued{}, st.q[i:]...)
	}
}

func allowedUpdate(allowed []string, kind string) bool {
	if len(allowed) == 0 {
		return true
	}
	for _, a := range allowed {
		if a == kind {
			return true
		}
	}
	return false
}

// pending - the queued updates the bot wants (others are dropped, as Telegram does)
func (st *bapiState) pending(allowed []string, limit int) []map[string]interface{} {
	kept := st.q[:0]
	out := []map[string]interface{}{}
	for _, q := range st.q {
		if !allowedUpdate(allowed, q.kind) {
			continue
		}
		kept = append(kept, q)
		if len(out) < limit {
			out = append(out, q.payload)
		}
	}
	st.q = kept
	return out
}

func (s *Service) bapiBotInfo(ctx context.Context, st *bapiState) {
	if time.Since(st.infoAt) < 30*time.Second {
		return
	}
	var b struct {
		Username string `db:"username"`
		History  bool   `db:"bot_chat_history"`
	}
	_ = s.db().QueryRowPartial(ctx, &b, "select u.username, b.bot_chat_history from bots b join users u on u.id = b.bot_id where b.bot_id = ? limit 1", st.botId)
	st.username, st.privacy, st.infoAt = b.Username, !b.History, time.Now()
}

// ingest - new messages from the bot's box into the queue (st.mu held)
func (s *Service) bapiIngest(ctx context.Context, st *bapiState) {
	s.bapiBotInfo(ctx, st)
	for round := 0; round < 5; round++ {
		var rows []*bapiRow
		_ = s.db().QueryRowsPartial(ctx, &rows, "select "+bapiRowCols+" from messages where user_id = ? and id > ? and sender_user_id <> ? order by id limit 100",
			st.botId, st.cursor, st.botId)
		for _, r := range rows {
			st.cursor = r.Id
			if r.Deleted || (r.PeerType != mtproto.PEER_USER && r.PeerType != mtproto.PEER_CHAT) {
				continue
			}
			m := &mtproto.Message{}
			if json.Unmarshal([]byte(r.Data), m) != nil || m.GetPredicateName() == mtproto.Predicate_messageService || m.GetPredicateName() == mtproto.Predicate_messageEmpty {
				continue
			}
			if r.PeerType == mtproto.PEER_CHAT && st.privacy && !s.bapiGroupVisible(ctx, st, m) {
				continue
			}
			msg := s.bapiMessage(ctx, st.botId, r, m, 0)
			st.push("message", r.Id, map[string]interface{}{"message": msg})
		}
		if len(rows) < 100 {
			break
		}
	}
	s.bapiPersist(st)
}

// bapiGroupVisible - privacy mode: commands, mentions of the bot and replies to it
func (s *Service) bapiGroupVisible(ctx context.Context, st *bapiState, m *mtproto.Message) bool {
	t := m.GetMessage()
	if strings.HasPrefix(t, "/") {
		return true
	}
	if st.username != "" && strings.Contains(strings.ToLower(t), "@"+strings.ToLower(st.username)) {
		return true
	}
	if id := replyToId(m); id > 0 {
		var r struct {
			Sender int64 `db:"sender_user_id"`
		}
		_ = s.db().QueryRowPartial(ctx, &r, "select sender_user_id from messages where user_id = ? and user_message_box_id = ? limit 1", st.botId, id)
		return r.Sender == st.botId
	}
	return false
}

func replyToId(m *mtproto.Message) int32 {
	h := m.GetReplyTo()
	if h == nil {
		return 0
	}
	if v := h.GetReplyToMsgId_FLAGINT32(); v != nil && v.Value != 0 {
		return v.Value
	}
	if h.GetReplyToMsgId_INT32() != 0 {
		return h.GetReplyToMsgId_INT32()
	}
	return h.GetReplyToMsgId()
}

// getUpdates (long polling up to 50 seconds)
func (s *Service) bapiGetUpdates(ctx context.Context, botId int64, q *bapiReq) (interface{}, *bapiError) {
	st := s.bapiState(ctx, botId)
	st.mu.Lock()
	if st.hook.Url != "" {
		st.mu.Unlock()
		return nil, &bapiError{409, "Conflict: can't use getUpdates method while webhook is active; use deleteWebhook to delete the webhook first"}
	}
	if q.has("allowed_updates") {
		var a []string
		if q.obj("allowed_updates", &a) == nil {
			st.allowed = a
		}
	}
	if q.has("offset") {
		st.confirm(q.int("offset"))
	}
	st.mu.Unlock()
	limit := int(q.int("limit"))
	if limit <= 0 || limit > 100 {
		limit = 100
	}
	timeout := time.Duration(q.int("timeout")) * time.Second
	if timeout > 50*time.Second {
		timeout = 50 * time.Second
	}
	deadline := time.Now().Add(timeout)
	for {
		st.mu.Lock()
		st.lastPoll = time.Now()
		s.bapiIngest(ctx, st)
		out := st.pending(st.allowed, limit)
		wake := st.wake
		s.bapiPersist(st)
		st.mu.Unlock()
		if len(out) > 0 || !time.Now().Before(deadline) {
			return out, nil
		}
		select {
		case <-ctx.Done():
			return []map[string]interface{}{}, nil
		case <-wake:
		case <-time.After(700 * time.Millisecond):
		}
	}
}

// ---------------------------------------------------------------- callback queries

type bapiAnswer struct {
	text  string
	url   string
	alert bool
	cache int32
}

var bapiCallbacks = struct {
	sync.Mutex
	m map[string]chan bapiAnswer
}{m: map[string]chan bapiAnswer{}}

// bapiCallbackQuery - a button press on a message of a bot run through the Bot API: queued as callback_query,
// answered by answerCallbackQuery (waits up to 10 seconds, like Telegram's client timeout)
func (s *Service) bapiCallbackQuery(ctx context.Context, uid int64, in *mtproto.TLMessagesGetBotCallbackAnswer) *mtproto.Messages_BotCallbackAnswer {
	var u struct {
		Sender    int64 `db:"sender_user_id"`
		DialogMsg int64 `db:"dialog_message_id"`
		PeerType  int32 `db:"peer_type"`
		PeerId    int64 `db:"peer_id"`
	}
	if err := s.db().QueryRowPartial(ctx, &u, "select sender_user_id, dialog_message_id, peer_type, peer_id from messages where user_id = ? and user_message_box_id = ? limit 1",
		uid, in.GetMsgId()); err != nil || u.Sender == 0 {
		return nil
	}
	botId := u.Sender
	bapiStates.Lock()
	st := bapiStates.m[botId]
	bapiStates.Unlock()
	if st == nil {
		return nil
	}
	st.mu.Lock()
	act := st.active()
	st.mu.Unlock()
	if !act {
		return nil
	}
	var rows []*bapiRow
	_ = s.db().QueryRowsPartial(ctx, &rows, "select "+bapiRowCols+" from messages where user_id = ? and dialog_message_id = ? and sender_user_id = ? limit 1", botId, u.DialogMsg, botId)
	if len(rows) == 0 {
		return nil
	}
	m := &mtproto.Message{}
	_ = json.Unmarshal([]byte(rows[0].Data), m)
	qid := strconv.FormatUint(rand.Uint64()>>1, 10)
	ch := make(chan bapiAnswer, 1)
	bapiCallbacks.Lock()
	bapiCallbacks.m[qid] = ch
	bapiCallbacks.Unlock()
	defer func() {
		bapiCallbacks.Lock()
		delete(bapiCallbacks.m, qid)
		bapiCallbacks.Unlock()
	}()
	cq := map[string]interface{}{
		"id":            qid,
		"from":          s.bapiUser(ctx, uid),
		"message":       s.bapiMessage(ctx, botId, rows[0], m, 0),
		"chat_instance": strconv.FormatUint(uint64(rows[0].PeerId*2654435761+int64(rows[0].PeerType)), 10),
	}
	if in.GetData() != nil {
		cq["data"] = string(in.GetData())
	}
	st.mu.Lock()
	st.push("callback_query", 0, map[string]interface{}{"callback_query": cq})
	st.mu.Unlock()
	select {
	case a := <-ch:
		ans := &mtproto.Messages_BotCallbackAnswer{Alert: a.alert, CacheTime: a.cache}
		if a.text != "" {
			ans.Message = wrapperspb.String(a.text)
		}
		if a.url != "" {
			ans.Url = wrapperspb.String(a.url)
			ans.HasUrl = true
		}
		return mtproto.MakeTLMessagesBotCallbackAnswer(ans).To_Messages_BotCallbackAnswer()
	case <-time.After(10 * time.Second):
		return mtproto.MakeTLMessagesBotCallbackAnswer(&mtproto.Messages_BotCallbackAnswer{}).To_Messages_BotCallbackAnswer()
	case <-ctx.Done():
		return nil
	}
}

func bapiAnswerCallback(q *bapiReq) (interface{}, *bapiError) {
	bapiCallbacks.Lock()
	ch := bapiCallbacks.m[q.str("callback_query_id")]
	bapiCallbacks.Unlock()
	if ch == nil {
		return nil, bad("query is too old and response timeout expired or query ID is invalid")
	}
	select {
	case ch <- bapiAnswer{text: q.str("text"), url: q.str("url"), alert: q.bool("show_alert"), cache: int32(q.int("cache_time"))}:
	default:
		return nil, bad("query is already answered")
	}
	return true, nil
}

// callbackFromMetadata - used by MessagesGetBotCallbackAnswer for bots without a built-in handler
func (s *Service) bapiCallbackFromRPC(ctx context.Context, in *mtproto.TLMessagesGetBotCallbackAnswer) *mtproto.Messages_BotCallbackAnswer {
	md := metadata.RpcMetadataFromIncoming(ctx)
	if md == nil {
		return nil
	}
	return s.bapiCallbackQuery(ctx, md.UserId, in)
}

// ---------------------------------------------------------------- webhooks

func (s *Service) startBotAPI() {
	go func() {
		time.Sleep(20 * time.Second)
		ctx := context.Background()
		_, _ = s.db().Exec(ctx, `create table if not exists archer_bot_webhook(bot_id bigint primary key, url varchar(1024) not null,
			secret varchar(256) not null default '', allowed varchar(1024) not null default '')`)
		_, _ = s.db().Exec(ctx, `create table if not exists archer_bot_file(k varchar(96) primary key, data mediumtext not null)`)
		var hooks []struct {
			BotId   int64  `db:"bot_id"`
			Url     string `db:"url"`
			Secret  string `db:"secret"`
			Allowed string `db:"allowed"`
		}
		_ = s.db().QueryRowsPartial(ctx, &hooks, "select bot_id, url, secret, allowed from archer_bot_webhook")
		for _, h := range hooks {
			st := s.bapiState(ctx, h.BotId)
			var a []string
			_ = json.Unmarshal([]byte(h.Allowed), &a)
			st.mu.Lock()
			st.hook = bapiHook{Url: h.Url, Secret: h.Secret, Allowed: a}
			s.bapiStartHook(st)
			st.mu.Unlock()
		}
	}()
}

// strict (production): public https hosts only - the server never posts into its own network
func bapiStrict() bool { return strings.Contains(adminBaseURL, "admin.archergram.com") }

func bapiBlockedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsInterfaceLocalMulticast() {
		return true
	}
	if v4 := ip.To4(); v4 != nil && (v4[0] == 100 && v4[1] >= 64 && v4[1] < 128 || v4[0] == 0 || v4[0] >= 240) {
		return true
	}
	return false
}

func bapiHTTPClient(timeout time.Duration) *http.Client {
	strict := bapiStrict()
	d := &net.Dialer{Timeout: 10 * time.Second, Control: func(network, address string, c syscall.RawConn) error {
		host, _, _ := net.SplitHostPort(address)
		if strict && bapiBlockedIP(net.ParseIP(host)) {
			return fmt.Errorf("address is not allowed")
		}
		return nil
	}}
	return &http.Client{
		Timeout:       timeout,
		Transport:     &http.Transport{DialContext: d.DialContext, TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: timeout, MaxIdleConnsPerHost: 4},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

var bapiHookClient = bapiHTTPClient(60 * time.Second)

func checkHookURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("invalid webhook URL specified")
	}
	if bapiStrict() {
		if u.Scheme != "https" {
			return fmt.Errorf("bad webhook: An HTTPS URL must be provided for webhook")
		}
		switch u.Port() {
		case "", "443", "80", "88", "8443":
		default:
			return fmt.Errorf("bad webhook: Webhook can be set up only on ports 80, 88, 443 or 8443")
		}
	} else if u.Scheme != "https" && u.Scheme != "http" {
		return fmt.Errorf("invalid webhook URL specified")
	}
	return nil
}

func (s *Service) bapiSetWebhook(ctx context.Context, botId int64, q *bapiReq) (interface{}, *bapiError) {
	st := s.bapiState(ctx, botId)
	u := strings.TrimSpace(q.str("url"))
	if u == "" {
		return s.bapiDeleteWebhook(ctx, botId, q)
	}
	if err := checkHookURL(u); err != nil {
		return nil, bad("%v", err)
	}
	if q.has("certificate") || len(q.files) > 0 {
		// self-signed certificates are not supported: a public certificate is required
	}
	sec := q.str("secret_token")
	if len(sec) > 256 {
		return nil, bad("secret token is too long")
	}
	var a []string
	if q.has("allowed_updates") {
		_ = q.obj("allowed_updates", &a)
	}
	allowed, _ := json.Marshal(a)
	if _, err := s.db().Exec(ctx, "replace into archer_bot_webhook(bot_id, url, secret, allowed) values (?, ?, ?, ?)", botId, u, sec, string(allowed)); err != nil {
		return nil, &bapiError{500, "Internal Server Error"}
	}
	st.mu.Lock()
	if q.bool("drop_pending_updates") {
		s.bapiIngest(ctx, st)
		st.q = nil
		s.bapiPersist(st)
	}
	st.hook = bapiHook{Url: u, Secret: sec, Allowed: a}
	st.hookErr, st.hookErrAt = "", 0
	s.bapiStartHook(st)
	st.signal()
	st.mu.Unlock()
	return true, nil
}

func (s *Service) bapiDeleteWebhook(ctx context.Context, botId int64, q *bapiReq) (interface{}, *bapiError) {
	st := s.bapiState(ctx, botId)
	_, _ = s.db().Exec(ctx, "delete from archer_bot_webhook where bot_id = ?", botId)
	st.mu.Lock()
	st.hook = bapiHook{}
	if q.bool("drop_pending_updates") {
		s.bapiIngest(ctx, st)
		st.q = nil
		s.bapiPersist(st)
	}
	st.signal()
	st.mu.Unlock()
	return true, nil
}

func (s *Service) bapiWebhookInfo(ctx context.Context, botId int64) (interface{}, *bapiError) {
	st := s.bapiState(ctx, botId)
	st.mu.Lock()
	defer st.mu.Unlock()
	info := map[string]interface{}{"url": st.hook.Url, "has_custom_certificate": false, "pending_update_count": len(st.q)}
	if st.hook.Url != "" {
		info["max_connections"] = 40
		if len(st.hook.Allowed) > 0 {
			info["allowed_updates"] = st.hook.Allowed
		}
		if u, err := url.Parse(st.hook.Url); err == nil {
			if ips, err := net.LookupIP(u.Hostname()); err == nil && len(ips) > 0 {
				info["ip_address"] = ips[0].String()
			}
		}
	}
	if st.hookErrAt > 0 {
		info["last_error_date"] = st.hookErrAt
		info["last_error_message"] = st.hookErr
	}
	return info, nil
}

// bapiStartHook - one delivery goroutine per bot with a webhook (st.mu held)
func (s *Service) bapiStartHook(st *bapiState) {
	if st.hookRun || st.hook.Url == "" {
		return
	}
	st.hookRun = true
	go s.bapiHookLoop(st)
}

func (s *Service) bapiHookLoop(st *bapiState) {
	backoff := time.Second
	ctx := context.Background()
	for {
		st.mu.Lock()
		hook := st.hook
		if hook.Url == "" {
			st.hookRun = false
			st.mu.Unlock()
			return
		}
		s.bapiIngest(ctx, st)
		items := st.pending(hook.Allowed, 1)
		wake := st.wake
		st.mu.Unlock()
		if len(items) == 0 {
			select {
			case <-wake:
			case <-time.After(time.Second):
			}
			continue
		}
		upd := items[0]
		reply, err := s.bapiPost(ctx, hook, upd)
		st.mu.Lock()
		if err != nil {
			st.hookErr, st.hookErrAt = err.Error(), time.Now().Unix()
			st.mu.Unlock()
			time.Sleep(backoff)
			if backoff < time.Minute {
				backoff *= 2
			}
			continue
		}
		backoff = time.Second
		if id, ok := upd["update_id"].(int64); ok {
			st.confirm(id + 1)
		}
		s.bapiPersist(st)
		st.mu.Unlock()
		// a webhook may answer with a method call in the response body
		if m, _ := reply["method"].(string); m != "" {
			q := &bapiReq{p: reply, files: map[string]bapiUpload{}}
			if _, e := s.bapiCall(ctx, st.botId, m, q); e != nil {
				logx.Infof("bot api %d: webhook reply %s: %s", st.botId, m, e.desc)
			}
		}
	}
}

func (s *Service) bapiPost(ctx context.Context, hook bapiHook, upd map[string]interface{}) (map[string]interface{}, error) {
	body, _ := json.Marshal(upd)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, hook.Url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if hook.Secret != "" {
		req.Header.Set("X-Telegram-Bot-Api-Secret-Token", hook.Secret)
	}
	resp, err := bapiHookClient.Do(req)
	if err != nil {
		if strings.Contains(err.Error(), "not allowed") {
			return nil, fmt.Errorf("Webhook address is not allowed")
		}
		return nil, fmt.Errorf("Connection failed")
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("Wrong response from the webhook: %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	}
	var reply map[string]interface{}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	_ = dec.Decode(&reply)
	return reply, nil
}
