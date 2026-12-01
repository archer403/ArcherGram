package service

// ArcherGram Business: work hours, location, intro, greeting / away messages, quick replies, chat links, chat bots.
// Settings are stored as JSON in archer_biz (user_id, k); quick replies in archer_biz_qr / archer_biz_qrm;
// chat links in archer_biz_link. Greeting and away messages are sent after an incoming private message
// (hook apphook.BusinessOnMessage, called from messages.sendMessage / sendMedia).

import (
	"context"
	"encoding/json"
	"math/rand"
	"strings"
	"sync"
	"time"
	_ "time/tzdata"

	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/proto/mtproto/rpc/metadata"
	"github.com/teamgram/teamgram-server/app/bff/configuration/apphook"
	msgpb "github.com/teamgram/teamgram-server/app/messenger/msg/msg/msg"
	"github.com/zeromicro/go-zero/core/logx"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

type bizHours struct {
	Tz     string     `json:"tz"`
	Weekly [][2]int32 `json:"w"`
}
type bizLoc struct {
	Lat     float64 `json:"lat"`
	Long    float64 `json:"long"`
	Acc     int32   `json:"acc"`
	HasGeo  bool    `json:"geo"`
	Address string  `json:"addr"`
}
type bizIntro struct {
	Title string `json:"t"`
	Desc  string `json:"d"`
}
type bizRecip struct {
	Existing, New, Contacts, NonContacts, Exclude bool
	Users                                         []int64
	ExUsers                                       []int64
}
type bizGreet struct {
	Shortcut int32    `json:"sc"`
	Rec      bizRecip `json:"rec"`
	Days     int32    `json:"days"`
}
type bizAway struct {
	Offline  bool     `json:"off"`
	Shortcut int32    `json:"sc"`
	Sched    string   `json:"sched"` // always | outside | custom
	Start    int32    `json:"start"`
	End      int32    `json:"end"`
	Rec      bizRecip `json:"rec"`
}
type bizBot struct {
	BotId    int64              `json:"bot"`
	Rec      bizRecip           `json:"rec"`
	Rights   mtproto.BusinessBotRights `json:"rights"`
	CanReply bool               `json:"reply"`
	Paused   bool               `json:"paused"`
	Date     int32              `json:"date"`
}

var bizOnce sync.Once

func (s *Service) bizInit() {
	bizOnce.Do(func() {
		ctx := context.Background()
		for _, q := range []string{
			`create table if not exists archer_biz(user_id bigint not null, k varchar(16) not null, v mediumtext not null, primary key(user_id,k)) default charset=utf8mb4`,
			`create table if not exists archer_biz_qr(user_id bigint not null, shortcut_id int not null, shortcut varchar(64) not null, sort_order int not null default 0, primary key(user_id,shortcut_id)) default charset=utf8mb4`,
			`create table if not exists archer_biz_qrm(id bigint not null auto_increment primary key, user_id bigint not null, shortcut_id int not null, text mediumtext not null, entities mediumtext not null, date int not null, key(user_id,shortcut_id)) default charset=utf8mb4`,
			`create table if not exists archer_biz_link(slug varchar(32) not null primary key, user_id bigint not null, message mediumtext not null, entities mediumtext not null, title varchar(255) not null default '', views int not null default 0, key(user_id)) default charset=utf8mb4`,
			`create table if not exists archer_biz_seen(owner bigint not null, peer bigint not null, last_in int not null default 0, last_greet int not null default 0, last_away int not null default 0, primary key(owner,peer)) default charset=utf8mb4`,
		} {
			if _, err := s.db().Exec(ctx, q); err != nil {
				logx.Errorf("archergram business: %v", err)
			}
		}
		apphook.BusinessFull = s.bizFull
		apphook.BusinessOnMessage = s.bizOnMessage
		apphook.QuickReplySend = s.bizQuickReplySend
	})
}

// ---------------------------------------------------------------- kv

func (s *Service) bizGet(ctx context.Context, uid int64, k string, out interface{}) bool {
	var r struct {
		V string `db:"v"`
	}
	if err := s.db().QueryRowPartial(ctx, &r, "select v from archer_biz where user_id = ? and k = ?", uid, k); err != nil || r.V == "" {
		return false
	}
	return json.Unmarshal([]byte(r.V), out) == nil
}

func (s *Service) bizSet(ctx context.Context, uid int64, k string, v interface{}) {
	if v == nil {
		_, _ = s.db().Exec(ctx, "delete from archer_biz where user_id = ? and k = ?", uid, k)
		return
	}
	b, _ := json.Marshal(v)
	_, _ = s.db().Exec(ctx, "insert into archer_biz(user_id,k,v) values(?,?,?) on duplicate key update v = values(v)", uid, k, string(b))
}

func bizUid(ctx context.Context) int64 { return metadata.RpcMetadataFromIncoming(ctx).UserId }

func inRecip(uid int64, r *mtproto.InputBusinessRecipients) bizRecip {
	out := bizRecip{}
	if r == nil {
		return out
	}
	out.Existing, out.New, out.Contacts, out.NonContacts, out.Exclude = r.ExistingChats, r.NewChats, r.Contacts, r.NonContacts, r.ExcludeSelected
	for _, u := range r.Users {
		if p := mtproto.FromInputUser(uid, u); p != nil && p.PeerId != 0 {
			out.Users = append(out.Users, p.PeerId)
		}
	}
	return out
}

func (r bizRecip) tl() *mtproto.BusinessRecipients {
	u := r.Users
	if u == nil {
		u = []int64{}
	}
	return mtproto.MakeTLBusinessRecipients(&mtproto.BusinessRecipients{ExistingChats: r.Existing, NewChats: r.New, Contacts: r.Contacts,
		NonContacts: r.NonContacts, ExcludeSelected: r.Exclude, Users: u}).To_BusinessRecipients()
}

// ---------------------------------------------------------------- account.updateBusiness*

func (s *Service) AccountUpdateBusinessWorkHours(ctx context.Context, in *mtproto.TLAccountUpdateBusinessWorkHours) (*mtproto.Bool, error) {
	s.bizInit()
	uid := bizUid(ctx)
	wh := in.GetBusinessWorkHours()
	if wh == nil || wh.GetPredicateName() == "" || len(wh.GetWeeklyOpen()) == 0 && wh.GetTimezoneId() == "" {
		s.bizSet(ctx, uid, "hours", nil)
		return mtproto.BoolTrue, nil
	}
	h := bizHours{Tz: wh.GetTimezoneId()}
	for _, w := range wh.GetWeeklyOpen() {
		h.Weekly = append(h.Weekly, [2]int32{w.GetStartMinute(), w.GetEndMinute()})
	}
	s.bizSet(ctx, uid, "hours", h)
	return mtproto.BoolTrue, nil
}

func (s *Service) AccountUpdateBusinessLocation(ctx context.Context, in *mtproto.TLAccountUpdateBusinessLocation) (*mtproto.Bool, error) {
	s.bizInit()
	uid := bizUid(ctx)
	l := bizLoc{Address: in.GetAddress().GetValue()}
	if g := in.GetGeoPoint(); g != nil && g.GetPredicateName() == mtproto.Predicate_inputGeoPoint {
		l.HasGeo, l.Lat, l.Long, l.Acc = true, g.GetLat(), g.GetLong(), g.GetAccuracyRadius().GetValue()
	}
	if !l.HasGeo && l.Address == "" {
		s.bizSet(ctx, uid, "loc", nil)
	} else {
		s.bizSet(ctx, uid, "loc", l)
	}
	return mtproto.BoolTrue, nil
}

func (s *Service) AccountUpdateBusinessIntro(ctx context.Context, in *mtproto.TLAccountUpdateBusinessIntro) (*mtproto.Bool, error) {
	s.bizInit()
	uid := bizUid(ctx)
	i := in.GetIntro()
	if i == nil || i.GetPredicateName() == "" || (i.GetTitle() == "" && i.GetDescription() == "") {
		s.bizSet(ctx, uid, "intro", nil)
	} else {
		s.bizSet(ctx, uid, "intro", bizIntro{Title: i.GetTitle(), Desc: i.GetDescription()})
	}
	return mtproto.BoolTrue, nil
}

func (s *Service) AccountUpdateBusinessGreetingMessage(ctx context.Context, in *mtproto.TLAccountUpdateBusinessGreetingMessage) (*mtproto.Bool, error) {
	s.bizInit()
	uid := bizUid(ctx)
	m := in.GetMessage()
	if m == nil || m.GetPredicateName() == "" {
		s.bizSet(ctx, uid, "greet", nil)
		return mtproto.BoolTrue, nil
	}
	s.bizSet(ctx, uid, "greet", bizGreet{Shortcut: m.GetShortcutId(), Rec: inRecip(uid, m.GetRecipients()), Days: m.GetNoActivityDays()})
	return mtproto.BoolTrue, nil
}

func (s *Service) AccountUpdateBusinessAwayMessage(ctx context.Context, in *mtproto.TLAccountUpdateBusinessAwayMessage) (*mtproto.Bool, error) {
	s.bizInit()
	uid := bizUid(ctx)
	m := in.GetMessage()
	if m == nil || m.GetPredicateName() == "" {
		s.bizSet(ctx, uid, "away", nil)
		return mtproto.BoolTrue, nil
	}
	a := bizAway{Offline: m.GetOfflineOnly(), Shortcut: m.GetShortcutId(), Rec: inRecip(uid, m.GetRecipients()), Sched: "always"}
	if sc := m.GetSchedule(); sc != nil {
		switch sc.GetPredicateName() {
		case mtproto.Predicate_businessAwayMessageScheduleOutsideWorkHours:
			a.Sched = "outside"
		case mtproto.Predicate_businessAwayMessageScheduleCustom:
			a.Sched, a.Start, a.End = "custom", sc.GetStartDate(), sc.GetEndDate()
		}
	}
	s.bizSet(ctx, uid, "away", a)
	return mtproto.BoolTrue, nil
}

// ---------------------------------------------------------------- userFull

func (h bizHours) loc() *time.Location {
	if l, err := time.LoadLocation(h.Tz); err == nil {
		return l
	}
	return time.UTC
}

// openNow - whether now is inside the weekly schedule (minutes from Monday 00:00 in the timezone)
func (h bizHours) openNow() bool {
	now := time.Now().In(h.loc())
	wd := (int(now.Weekday()) + 6) % 7
	m := int32(wd*1440 + now.Hour()*60 + now.Minute())
	for _, w := range h.Weekly {
		if m >= w[0] && m < w[1] {
			return true
		}
		// week wrap (e.g. Sunday evening to Monday morning)
		if w[1] > 7*1440 && m+7*1440 >= w[0] && m+7*1440 < w[1] {
			return true
		}
	}
	return false
}

func (s *Service) bizFull(ctx context.Context, viewer, uid int64) *apphook.BizFull {
	s.bizInit()
	out := &apphook.BizFull{}
	var h bizHours
	if s.bizGet(ctx, uid, "hours", &h) {
		wk := make([]*mtproto.BusinessWeeklyOpen, 0, len(h.Weekly))
		for _, w := range h.Weekly {
			wk = append(wk, mtproto.MakeTLBusinessWeeklyOpen(&mtproto.BusinessWeeklyOpen{StartMinute: w[0], EndMinute: w[1]}).To_BusinessWeeklyOpen())
		}
		out.WorkHours = mtproto.MakeTLBusinessWorkHours(&mtproto.BusinessWorkHours{OpenNow: h.openNow(), TimezoneId: h.Tz, WeeklyOpen: wk}).To_BusinessWorkHours()
	}
	var l bizLoc
	if s.bizGet(ctx, uid, "loc", &l) {
		bl := &mtproto.BusinessLocation{Address: l.Address}
		if l.HasGeo {
			g := &mtproto.GeoPoint{Lat: l.Lat, Long: l.Long}
			if l.Acc > 0 {
				g.AccuracyRadius = wrapperspb.Int32(l.Acc)
			}
			bl.GeoPoint = mtproto.MakeTLGeoPoint(g).To_GeoPoint()
		}
		out.Location = mtproto.MakeTLBusinessLocation(bl).To_BusinessLocation()
	}
	var i bizIntro
	if s.bizGet(ctx, uid, "intro", &i) {
		out.Intro = mtproto.MakeTLBusinessIntro(&mtproto.BusinessIntro{Title: i.Title, Description: i.Desc}).To_BusinessIntro()
	}
	if viewer == uid {
		var g bizGreet
		if s.bizGet(ctx, uid, "greet", &g) {
			out.Greeting = mtproto.MakeTLBusinessGreetingMessage(&mtproto.BusinessGreetingMessage{ShortcutId: g.Shortcut, Recipients: g.Rec.tl(), NoActivityDays: g.Days}).To_BusinessGreetingMessage()
		}
		var a bizAway
		if s.bizGet(ctx, uid, "away", &a) {
			sc := &mtproto.BusinessAwayMessageSchedule{StartDate: a.Start, EndDate: a.End}
			var sch *mtproto.BusinessAwayMessageSchedule
			switch a.Sched {
			case "outside":
				sch = mtproto.MakeTLBusinessAwayMessageScheduleOutsideWorkHours(sc).To_BusinessAwayMessageSchedule()
			case "custom":
				sch = mtproto.MakeTLBusinessAwayMessageScheduleCustom(sc).To_BusinessAwayMessageSchedule()
			default:
				sch = mtproto.MakeTLBusinessAwayMessageScheduleAlways(sc).To_BusinessAwayMessageSchedule()
			}
			out.Away = mtproto.MakeTLBusinessAwayMessage(&mtproto.BusinessAwayMessage{OfflineOnly: a.Offline, ShortcutId: a.Shortcut, Schedule: sch, Recipients: a.Rec.tl()}).To_BusinessAwayMessage()
		}
	}
	return out
}

// ---------------------------------------------------------------- quick replies

type qrRow struct {
	Id    int32  `db:"shortcut_id"`
	Name  string `db:"shortcut"`
	Order int32  `db:"sort_order"`
}
type qrmRow struct {
	Id       int64  `db:"id"`
	Shortcut int32  `db:"shortcut_id"`
	Text     string `db:"text"`
	Entities string `db:"entities"`
	Date     int32  `db:"date"`
}

func (s *Service) qrList(ctx context.Context, uid int64) []qrRow {
	var rows []qrRow
	_ = s.db().QueryRowsPartial(ctx, &rows, "select shortcut_id, shortcut, sort_order from archer_biz_qr where user_id = ? order by sort_order, shortcut_id", uid)
	return rows
}

func (s *Service) qrMsgs(ctx context.Context, uid int64, sid int32) []qrmRow {
	var rows []qrmRow
	_ = s.db().QueryRowsPartial(ctx, &rows, "select id, shortcut_id, text, entities, date from archer_biz_qrm where user_id = ? and shortcut_id = ? order by id", uid, sid)
	return rows
}

func (r qrmRow) ents() []*mtproto.MessageEntity {
	var e []*mtproto.MessageEntity
	_ = json.Unmarshal([]byte(r.Entities), &e)
	if e == nil {
		e = []*mtproto.MessageEntity{}
	}
	return e
}

func (r qrmRow) message(uid int64) *mtproto.Message {
	return mtproto.MakeTLMessage(&mtproto.Message{
		Out: true, Id: int32(r.Id), PeerId: mtproto.MakePeerUser(uid), FromId: mtproto.MakePeerUser(uid),
		Date: r.Date, Message: r.Text, Entities: r.ents(), QuickReplyShortcutId: wrapperspb.Int32(r.Shortcut),
	}).To_Message()
}

func (s *Service) qrObject(ctx context.Context, uid int64, q qrRow) (*mtproto.QuickReply, []qrmRow) {
	ms := s.qrMsgs(ctx, uid, q.Id)
	top := int32(0)
	if len(ms) > 0 {
		top = int32(ms[len(ms)-1].Id)
	}
	return mtproto.MakeTLQuickReply(&mtproto.QuickReply{ShortcutId: q.Id, Shortcut: q.Name, TopMessage: top, Count: int32(len(ms))}).To_QuickReply(), ms
}

func (s *Service) MessagesGetQuickReplies(ctx context.Context, in *mtproto.TLMessagesGetQuickReplies) (*mtproto.Messages_QuickReplies, error) {
	s.bizInit()
	uid := bizUid(ctx)
	qs, msgs := []*mtproto.QuickReply{}, []*mtproto.Message{}
	for _, q := range s.qrList(ctx, uid) {
		o, ms := s.qrObject(ctx, uid, q)
		qs = append(qs, o)
		if len(ms) > 0 {
			msgs = append(msgs, ms[len(ms)-1].message(uid))
		}
	}
	return mtproto.MakeTLMessagesQuickReplies(&mtproto.Messages_QuickReplies{QuickReplies: qs, Messages: msgs, Chats: []*mtproto.Chat{},
		Users: s.voipUsers(ctx, uid, uid)}).To_Messages_QuickReplies(), nil
}

func (s *Service) MessagesReorderQuickReplies(ctx context.Context, in *mtproto.TLMessagesReorderQuickReplies) (*mtproto.Bool, error) {
	s.bizInit()
	uid := bizUid(ctx)
	for i, id := range in.Order {
		_, _ = s.db().Exec(ctx, "update archer_biz_qr set sort_order = ? where user_id = ? and shortcut_id = ?", i+1, uid, id)
	}
	return mtproto.BoolTrue, nil
}

func (s *Service) MessagesCheckQuickReplyShortcut(ctx context.Context, in *mtproto.TLMessagesCheckQuickReplyShortcut) (*mtproto.Bool, error) {
	s.bizInit()
	uid := bizUid(ctx)
	for _, q := range s.qrList(ctx, uid) {
		if strings.EqualFold(q.Name, in.Shortcut) {
			return mtproto.BoolFalse, nil
		}
	}
	return mtproto.BoolTrue, nil
}

func (s *Service) MessagesEditQuickReplyShortcut(ctx context.Context, in *mtproto.TLMessagesEditQuickReplyShortcut) (*mtproto.Bool, error) {
	s.bizInit()
	uid := bizUid(ctx)
	name := strings.TrimSpace(in.Shortcut)
	if name == "" {
		return nil, status.Error(mtproto.ErrBadRequest, "SHORTCUT_INVALID")
	}
	for _, q := range s.qrList(ctx, uid) {
		if q.Id != in.ShortcutId && strings.EqualFold(q.Name, name) {
			return nil, status.Error(mtproto.ErrBadRequest, "SHORTCUT_INVALID")
		}
	}
	_, _ = s.db().Exec(ctx, "update archer_biz_qr set shortcut = ? where user_id = ? and shortcut_id = ?", name, uid, in.ShortcutId)
	return mtproto.BoolTrue, nil
}

func (s *Service) MessagesDeleteQuickReplyShortcut(ctx context.Context, in *mtproto.TLMessagesDeleteQuickReplyShortcut) (*mtproto.Bool, error) {
	s.bizInit()
	uid := bizUid(ctx)
	_, _ = s.db().Exec(ctx, "delete from archer_biz_qr where user_id = ? and shortcut_id = ?", uid, in.ShortcutId)
	_, _ = s.db().Exec(ctx, "delete from archer_biz_qrm where user_id = ? and shortcut_id = ?", uid, in.ShortcutId)
	return mtproto.BoolTrue, nil
}

func (s *Service) MessagesGetQuickReplyMessages(ctx context.Context, in *mtproto.TLMessagesGetQuickReplyMessages) (*mtproto.Messages_Messages, error) {
	s.bizInit()
	uid := bizUid(ctx)
	want := map[int32]bool{}
	for _, id := range in.Id {
		want[id] = true
	}
	msgs := []*mtproto.Message{}
	for _, r := range s.qrMsgs(ctx, uid, in.ShortcutId) {
		if len(want) == 0 || want[int32(r.Id)] {
			msgs = append(msgs, r.message(uid))
		}
	}
	return mtproto.MakeTLMessagesMessages(&mtproto.Messages_Messages{Messages: msgs, Chats: []*mtproto.Chat{}, Users: s.voipUsers(ctx, uid, uid)}).To_Messages_Messages(), nil
}

func (s *Service) MessagesDeleteQuickReplyMessages(ctx context.Context, in *mtproto.TLMessagesDeleteQuickReplyMessages) (*mtproto.Updates, error) {
	s.bizInit()
	uid := bizUid(ctx)
	for _, id := range in.Id {
		_, _ = s.db().Exec(ctx, "delete from archer_biz_qrm where user_id = ? and shortcut_id = ? and id = ?", uid, in.ShortcutId, id)
	}
	upd := []*mtproto.Update{}
	if len(s.qrMsgs(ctx, uid, in.ShortcutId)) == 0 {
		_, _ = s.db().Exec(ctx, "delete from archer_biz_qr where user_id = ? and shortcut_id = ?", uid, in.ShortcutId)
		upd = append(upd, mtproto.MakeTLUpdateDeleteQuickReply(&mtproto.Update{ShortcutId: in.ShortcutId}).To_Update())
	} else {
		upd = append(upd, mtproto.MakeTLUpdateDeleteQuickReplyMessages(&mtproto.Update{ShortcutId: in.ShortcutId, Messages: in.Id}).To_Update())
	}
	return mtproto.MakeUpdatesByUpdates(upd...), nil
}

// bizQuickReplyShortcut - the shortcut of a messages.sendMessage(quick_reply_shortcut); created on demand
func (s *Service) bizShortcutFor(ctx context.Context, uid int64, sc *mtproto.InputQuickReplyShortcut) (qrRow, error) {
	list := s.qrList(ctx, uid)
	if sc.GetPredicateName() == mtproto.Predicate_inputQuickReplyShortcutId {
		for _, q := range list {
			if q.Id == sc.GetShortcutId() {
				return q, nil
			}
		}
		return qrRow{}, status.Error(mtproto.ErrBadRequest, "SHORTCUT_INVALID")
	}
	name := strings.TrimSpace(sc.GetShortcut())
	if name == "" {
		return qrRow{}, status.Error(mtproto.ErrBadRequest, "SHORTCUT_INVALID")
	}
	var maxId int32
	for _, q := range list {
		if strings.EqualFold(q.Name, name) {
			return q, nil
		}
		if q.Id > maxId {
			maxId = q.Id
		}
	}
	q := qrRow{Id: maxId + 1, Name: name, Order: int32(len(list) + 1)}
	if _, err := s.db().Exec(ctx, "insert into archer_biz_qr(user_id,shortcut_id,shortcut,sort_order) values(?,?,?,?)", uid, q.Id, q.Name, q.Order); err != nil {
		return qrRow{}, err
	}
	return q, nil
}

func (s *Service) bizQuickReplySend(ctx context.Context, uid int64, in *mtproto.TLMessagesSendMessage) (*mtproto.Updates, error) {
	s.bizInit()
	if strings.TrimSpace(in.Message) == "" {
		return nil, mtproto.ErrMessageEmpty
	}
	q, err := s.bizShortcutFor(ctx, uid, in.QuickReplyShortcut)
	if err != nil {
		return nil, err
	}
	ents := in.Entities
	if ents == nil {
		ents = []*mtproto.MessageEntity{}
	}
	eb, _ := json.Marshal(ents)
	now := int32(time.Now().Unix())
	res, err := s.db().Exec(ctx, "insert into archer_biz_qrm(user_id,shortcut_id,text,entities,date) values(?,?,?,?,?)", uid, q.Id, in.Message, string(eb), now)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	row := qrmRow{Id: id, Shortcut: q.Id, Text: in.Message, Entities: string(eb), Date: now}
	qo, _ := s.qrObject(ctx, uid, q)
	return mtproto.MakeUpdatesByUpdatesUsers(s.voipUsers(ctx, uid, uid),
		mtproto.MakeTLUpdateMessageID(&mtproto.Update{Id_INT32: int32(id), RandomId: in.RandomId}).To_Update(),
		mtproto.MakeTLUpdateNewQuickReply(&mtproto.Update{QuickReply: qo}).To_Update(),
		mtproto.MakeTLUpdateQuickReplyMessage(&mtproto.Update{Message_MESSAGE: row.message(uid)}).To_Update(),
	), nil
}

func (s *Service) MessagesSendQuickReplyMessages(ctx context.Context, in *mtproto.TLMessagesSendQuickReplyMessages) (*mtproto.Updates, error) {
	s.bizInit()
	md := metadata.RpcMetadataFromIncoming(ctx)
	uid := md.UserId
	peer := mtproto.FromInputPeer2(uid, in.Peer)
	if !peer.IsUser() {
		return nil, status.Error(mtproto.ErrBadRequest, "PEER_ID_INVALID")
	}
	var last *mtproto.Updates
	for i, r := range s.qrMsgs(ctx, uid, in.ShortcutId) {
		var rnd int64
		if i < len(in.RandomId) {
			rnd = in.RandomId[i]
		} else {
			rnd = randomAccessHash()
		}
		msg := mtproto.MakeTLMessage(&mtproto.Message{Out: true, Date: int32(time.Now().Unix()), FromId: mtproto.MakePeerUser(uid),
			PeerId: peer.ToPeer(), Message: r.Text, Entities: r.ents()}).To_Message()
		upd, err := s.svcCtx.Dao.MsgClient.MsgSendMessageV2(ctx, &msgpb.TLMsgSendMessageV2{
			UserId: uid, AuthKeyId: md.PermAuthKeyId, PeerType: peer.PeerType, PeerId: peer.PeerId,
			Message: []*msgpb.OutboxMessage{msgpb.MakeTLOutboxMessage(&msgpb.OutboxMessage{RandomId: rnd, Message: msg}).To_OutboxMessage()},
		})
		if err != nil {
			return nil, err
		}
		last = upd
	}
	if last == nil {
		return mtproto.MakeUpdatesByUpdates(), nil
	}
	return last, nil
}

// ---------------------------------------------------------------- chat links

func bizSlug() string {
	const a = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	b := make([]byte, 12)
	for i := range b {
		b[i] = a[rand.Intn(len(a))]
	}
	return string(b)
}

type linkRow struct {
	Slug     string `db:"slug"`
	Message  string `db:"message"`
	Entities string `db:"entities"`
	Title    string `db:"title"`
	Views    int32  `db:"views"`
}

func (l linkRow) ents() []*mtproto.MessageEntity {
	var e []*mtproto.MessageEntity
	_ = json.Unmarshal([]byte(l.Entities), &e)
	if e == nil {
		e = []*mtproto.MessageEntity{}
	}
	return e
}

func (l linkRow) tl() *mtproto.BusinessChatLink {
	b := &mtproto.BusinessChatLink{Link: "https://t.me/m/" + l.Slug, Message: l.Message, Entities: l.ents(), Views: l.Views}
	if l.Title != "" {
		b.Title = wrapperspb.String(l.Title)
	}
	return mtproto.MakeTLBusinessChatLink(b).To_BusinessChatLink()
}

func (s *Service) AccountCreateBusinessChatLink(ctx context.Context, in *mtproto.TLAccountCreateBusinessChatLink) (*mtproto.BusinessChatLink, error) {
	s.bizInit()
	uid := bizUid(ctx)
	l := in.GetLink()
	var n struct {
		C int32 `db:"c"`
	}
	_ = s.db().QueryRowPartial(ctx, &n, "select count(*) c from archer_biz_link where user_id = ?", uid)
	if n.C >= 100 {
		return nil, status.Error(mtproto.ErrBadRequest, "CHATLINKS_TOO_MUCH")
	}
	eb, _ := json.Marshal(l.GetEntities())
	r := linkRow{Slug: bizSlug(), Message: l.GetMessage(), Entities: string(eb), Title: l.GetTitle().GetValue()}
	if _, err := s.db().Exec(ctx, "insert into archer_biz_link(slug,user_id,message,entities,title) values(?,?,?,?,?)", r.Slug, uid, r.Message, r.Entities, r.Title); err != nil {
		return nil, err
	}
	return r.tl(), nil
}

func slugOf(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndex(s, "/"); i >= 0 {
		s = s[i+1:]
	}
	return s
}

func (s *Service) AccountEditBusinessChatLink(ctx context.Context, in *mtproto.TLAccountEditBusinessChatLink) (*mtproto.BusinessChatLink, error) {
	s.bizInit()
	uid := bizUid(ctx)
	l := in.GetLink()
	slug := slugOf(in.Slug)
	eb, _ := json.Marshal(l.GetEntities())
	res, err := s.db().Exec(ctx, "update archer_biz_link set message = ?, entities = ?, title = ? where slug = ? and user_id = ?", l.GetMessage(), string(eb), l.GetTitle().GetValue(), slug, uid)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		var c struct {
			C int32 `db:"c"`
		}
		_ = s.db().QueryRowPartial(ctx, &c, "select count(*) c from archer_biz_link where slug = ? and user_id = ?", slug, uid)
		if c.C == 0 {
			return nil, status.Error(mtproto.ErrBadRequest, "CHATLINK_SLUG_EMPTY")
		}
	}
	var r linkRow
	_ = s.db().QueryRowPartial(ctx, &r, "select slug, message, entities, title, views from archer_biz_link where slug = ?", slug)
	return r.tl(), nil
}

func (s *Service) AccountDeleteBusinessChatLink(ctx context.Context, in *mtproto.TLAccountDeleteBusinessChatLink) (*mtproto.Bool, error) {
	s.bizInit()
	_, _ = s.db().Exec(ctx, "delete from archer_biz_link where slug = ? and user_id = ?", slugOf(in.Slug), bizUid(ctx))
	return mtproto.BoolTrue, nil
}

func (s *Service) AccountGetBusinessChatLinks(ctx context.Context, in *mtproto.TLAccountGetBusinessChatLinks) (*mtproto.Account_BusinessChatLinks, error) {
	s.bizInit()
	uid := bizUid(ctx)
	var rows []linkRow
	_ = s.db().QueryRowsPartial(ctx, &rows, "select slug, message, entities, title, views from archer_biz_link where user_id = ? order by views desc, slug", uid)
	ls := make([]*mtproto.BusinessChatLink, 0, len(rows))
	for _, r := range rows {
		ls = append(ls, r.tl())
	}
	return mtproto.MakeTLAccountBusinessChatLinks(&mtproto.Account_BusinessChatLinks{Links: ls, Chats: []*mtproto.Chat{}, Users: s.voipUsers(ctx, uid, uid)}).To_Account_BusinessChatLinks(), nil
}

func (s *Service) AccountResolveBusinessChatLink(ctx context.Context, in *mtproto.TLAccountResolveBusinessChatLink) (*mtproto.Account_ResolvedBusinessChatLinks, error) {
	s.bizInit()
	slug := slugOf(in.Slug)
	var r struct {
		linkRow
		Owner int64 `db:"user_id"`
	}
	if err := s.db().QueryRowPartial(ctx, &r, "select slug, message, entities, title, views, user_id from archer_biz_link where slug = ?", slug); err != nil || r.Owner == 0 {
		return nil, status.Error(mtproto.ErrBadRequest, "CHATLINK_SLUG_EXPIRED")
	}
	_, _ = s.db().Exec(ctx, "update archer_biz_link set views = views + 1 where slug = ?", slug)
	uid := bizUid(ctx)
	return mtproto.MakeTLAccountResolvedBusinessChatLinks(&mtproto.Account_ResolvedBusinessChatLinks{
		Peer: mtproto.MakePeerUser(r.Owner), Message: r.Message, Entities: r.ents(), Chats: []*mtproto.Chat{}, Users: s.voipUsers(ctx, uid, r.Owner),
	}).To_Account_ResolvedBusinessChatLinks(), nil
}

// ---------------------------------------------------------------- connected bots (settings only)

func (s *Service) AccountUpdateConnectedBot(ctx context.Context, in *mtproto.TLAccountUpdateConnectedBot) (*mtproto.Updates, error) {
	s.bizInit()
	uid := bizUid(ctx)
	if in.Deleted {
		s.bizSet(ctx, uid, "bot", nil)
		return mtproto.MakeUpdatesByUpdates(), nil
	}
	p := mtproto.FromInputUser(uid, in.Bot)
	if p == nil || p.PeerId == 0 {
		return nil, status.Error(mtproto.ErrBadRequest, "BOT_INVALID")
	}
	b := bizBot{BotId: p.PeerId, CanReply: in.CanReply, Date: int32(time.Now().Unix())}
	if r := in.Rights; r != nil {
		b.Rights = *r
		b.CanReply = r.Reply
	}
	if r := in.Recipients_INPUTBUSINESSBOTRECIPIENTS; r != nil {
		b.Rec = inRecip(uid, &mtproto.InputBusinessRecipients{ExistingChats: r.ExistingChats, NewChats: r.NewChats, Contacts: r.Contacts,
			NonContacts: r.NonContacts, ExcludeSelected: r.ExcludeSelected, Users: r.Users})
		for _, u := range r.ExcludeUsers {
			if q := mtproto.FromInputUser(uid, u); q != nil && q.PeerId != 0 {
				b.Rec.ExUsers = append(b.Rec.ExUsers, q.PeerId)
			}
		}
	} else if r := in.Recipients_INPUTBUSINESSRECIPIENTS; r != nil {
		b.Rec = inRecip(uid, r)
	}
	s.bizSet(ctx, uid, "bot", b)
	return mtproto.MakeUpdatesByUpdatesUsers(s.voipUsers(ctx, uid, uid, b.BotId)), nil
}

func (s *Service) AccountGetConnectedBots(ctx context.Context, in *mtproto.TLAccountGetConnectedBots) (*mtproto.Account_ConnectedBots, error) {
	s.bizInit()
	uid := bizUid(ctx)
	bots, ids := []*mtproto.ConnectedBot{}, []int64{uid}
	var b bizBot
	if s.bizGet(ctx, uid, "bot", &b) && b.BotId != 0 {
		rights := b.Rights
		cb := &mtproto.ConnectedBot{BotId: b.BotId, CanReply: b.CanReply,
			Rights: mtproto.MakeTLBusinessBotRights(&rights).To_BusinessBotRights()}
		u := b.Rec.Users
		if u == nil {
			u = []int64{}
		}
		ex := b.Rec.ExUsers
		if ex == nil {
			ex = []int64{}
		}
		cb.Recipients_BUSINESSBOTRECIPIENTS = mtproto.MakeTLBusinessBotRecipients(&mtproto.BusinessBotRecipients{ExistingChats: b.Rec.Existing,
			NewChats: b.Rec.New, Contacts: b.Rec.Contacts, NonContacts: b.Rec.NonContacts, ExcludeSelected: b.Rec.Exclude, Users: u, ExcludeUsers: ex}).To_BusinessBotRecipients()
		bots = append(bots, mtproto.MakeTLConnectedBot(cb).To_ConnectedBot())
		ids = append(ids, b.BotId)
	}
	return mtproto.MakeTLAccountConnectedBots(&mtproto.Account_ConnectedBots{ConnectedBots: bots, Users: s.voipUsers(ctx, uid, ids...)}).To_Account_ConnectedBots(), nil
}

func (s *Service) AccountToggleConnectedBotPaused(ctx context.Context, in *mtproto.TLAccountToggleConnectedBotPaused) (*mtproto.Bool, error) {
	return mtproto.BoolTrue, nil
}

func (s *Service) AccountDisablePeerConnectedBot(ctx context.Context, in *mtproto.TLAccountDisablePeerConnectedBot) (*mtproto.Bool, error) {
	return mtproto.BoolTrue, nil
}

// ---------------------------------------------------------------- greeting / away

func (s *Service) bizRecipOK(ctx context.Context, owner, peer int64, r bizRecip, existing bool) bool {
	listed := false
	for _, u := range r.Users {
		if u == peer {
			listed = true
		}
	}
	if r.Exclude {
		if listed {
			return false
		}
	}
	var one []struct {
		N int32 `db:"n"`
	}
	_ = s.db().QueryRowsPartial(ctx, &one, "select 1 as n from user_contacts where owner_user_id = ? and contact_user_id = ? and is_deleted = 0 limit 1", owner, peer)
	isContact := len(one) > 0
	ok := false
	if (existing && r.Existing) || (!existing && r.New) {
		ok = true
	}
	if ok && !((isContact && r.Contacts) || (!isContact && r.NonContacts)) {
		ok = false
	}
	if !r.Exclude && listed {
		ok = true
	}
	return ok
}

func (s *Service) bizSendShortcut(ctx context.Context, owner, to int64, sid int32) {
	for _, m := range s.qrMsgs(ctx, owner, sid) {
		s.botSend(ctx, owner, to, m.Text, m.ents(), nil)
	}
}

// bizOnMessage - after "from" wrote to "to": the greeting / away message of "to" (if set up) goes back to "from"
func (s *Service) bizOnMessage(ctx context.Context, from, to int64) {
	s.bizInit()
	if from == to || from <= 0 || to <= 0 {
		return
	}
	var g bizGreet
	var a bizAway
	hasG := s.bizGet(ctx, to, "greet", &g) && g.Shortcut != 0
	hasA := s.bizGet(ctx, to, "away", &a) && a.Shortcut != 0
	now := int32(time.Now().Unix())
	var seen struct {
		LastIn    int32 `db:"last_in"`
		LastGreet int32 `db:"last_greet"`
		LastAway  int32 `db:"last_away"`
	}
	known := s.db().QueryRowPartial(ctx, &seen, "select last_in, last_greet, last_away from archer_biz_seen where owner = ? and peer = ?", to, from) == nil
	// the owner writing himself makes the chat "active"
	_, _ = s.db().Exec(ctx, "insert into archer_biz_seen(owner,peer,last_in) values(?,?,?) on duplicate key update last_in = values(last_in)", to, from, now)
	_, _ = s.db().Exec(ctx, "insert into archer_biz_seen(owner,peer,last_in) values(?,?,0) on duplicate key update owner = owner", from, to)
	_, _ = s.db().Exec(ctx, "update archer_biz_seen set last_in = ? where owner = ? and peer = ?", now, from, to)
	if !hasG && !hasA {
		return
	}
	sent := false
	if hasG {
		days := g.Days
		if days < 1 {
			days = 7
		}
		quiet := !known || seen.LastIn == 0 || now-seen.LastIn >= days*86400
		if quiet && now-seen.LastGreet >= days*86400 && s.bizRecipOK(ctx, to, from, g.Rec, known) {
			s.bizSendShortcut(ctx, to, from, g.Shortcut)
			_, _ = s.db().Exec(ctx, "update archer_biz_seen set last_greet = ? where owner = ? and peer = ?", now, to, from)
			sent = true
		}
	}
	if hasA && !sent && now-seen.LastAway >= 86400 && s.bizAwayNow(ctx, to, a) && s.bizRecipOK(ctx, to, from, a.Rec, known) {
		s.bizSendShortcut(ctx, to, from, a.Shortcut)
		_, _ = s.db().Exec(ctx, "update archer_biz_seen set last_away = ? where owner = ? and peer = ?", now, to, from)
	}
}

func (s *Service) bizAwayNow(ctx context.Context, owner int64, a bizAway) bool {
	now := time.Now().Unix()
	switch a.Sched {
	case "custom":
		return now >= int64(a.Start) && now <= int64(a.End)
	case "outside":
		var h bizHours
		if !s.bizGet(ctx, owner, "hours", &h) {
			return false
		}
		return !h.openNow()
	}
	return true
}
