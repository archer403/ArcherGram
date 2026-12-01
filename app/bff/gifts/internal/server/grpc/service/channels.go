package service

// Channels (broadcast channels; megagroups use the same storage) - mtproto.RPCChannels plus the channel parts of
// messages.* / updates.getChannelDifference handed over through apphook. Every channel keeps its own message ids
// and pts (like Telegram): posts, edits and deletions are events with a pts, subscribers get them as
// updateNewChannelMessage / updateEditChannelMessage / updateDeleteChannelMessages and catch up with
// updates.getChannelDifference.

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/teamgram-server/app/bff/configuration/apphook"
	syncpb "github.com/teamgram/teamgram-server/app/messenger/sync/sync"
	"github.com/zeromicro/go-zero/core/logx"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

type channelDO struct {
	Id          int64  `db:"id"`
	AccessHash  int64  `db:"access_hash"`
	Creator     int64  `db:"creator"`
	Title       string `db:"title"`
	About       string `db:"about"`
	Username    string `db:"username"`
	Photo       string `db:"photo"`
	Broadcast   bool   `db:"broadcast"`
	Megagroup   bool   `db:"megagroup"`
	Signatures  bool   `db:"signatures"`
	Date        int32  `db:"date"`
	Pts         int32  `db:"pts"`
	TopId       int32  `db:"top_id"`
	Members     int32  `db:"members"`
	InviteHash  string `db:"invite_hash"`
	Deleted     bool   `db:"deleted"`
}

const channelCols = "id, access_hash, creator, title, about, username, photo, broadcast, megagroup, signatures, date, pts, top_id, members, invite_hash, deleted"

type memberDO struct {
	ChannelId int64  `db:"channel_id"`
	UserId    int64  `db:"user_id"`
	Role      string `db:"role"` // creator, admin, member
	Date      int32  `db:"date"`
	Inviter   int64  `db:"inviter"`
	ReadMax   int32  `db:"read_max"`
}

var (
	channelsOnce sync.Once
	channelLocks sync.Map // channel id -> *sync.Mutex (message ids / pts)
)

func channelLock(id int64) *sync.Mutex {
	v, _ := channelLocks.LoadOrStore(id, &sync.Mutex{})
	return v.(*sync.Mutex)
}

func (s *Service) channelsInit() {
	channelsOnce.Do(func() {
		ctx := context.Background()
		_, _ = s.db().Exec(ctx, `create table if not exists archer_channels(id bigint primary key, access_hash bigint not null, creator bigint not null,
			title varchar(255) not null, about text not null, username varchar(64) not null default '', photo mediumtext not null,
			broadcast tinyint not null default 1, megagroup tinyint not null default 0, signatures tinyint not null default 0,
			date int not null, pts int not null default 0, top_id int not null default 0, members int not null default 0,
			invite_hash varchar(64) not null default '', deleted tinyint not null default 0, key(username), key(invite_hash)) default charset=utf8mb4`)
		_, _ = s.db().Exec(ctx, `create table if not exists archer_channel_members(channel_id bigint not null, user_id bigint not null,
			role varchar(16) not null default 'member', date int not null, inviter bigint not null default 0, read_max int not null default 0,
			primary key(channel_id, user_id), key(user_id))`)
		_, _ = s.db().Exec(ctx, `create table if not exists archer_channel_msgs(channel_id bigint not null, id int not null, from_id bigint not null,
			date int not null, data mediumtext not null, views int not null default 0, edit_date int not null default 0,
			deleted tinyint not null default 0, pts int not null, primary key(channel_id, id)) default charset=utf8mb4`)
		_, _ = s.db().Exec(ctx, `create table if not exists archer_channel_events(channel_id bigint not null, pts int not null, kind varchar(16) not null,
			ids text not null, primary key(channel_id, pts))`)
		_, _ = s.db().Exec(ctx, "alter table archer_channel_msgs add column random_id bigint not null default 0")
		apphook.ChannelSendMessage = s.channelSendMessage
		apphook.ChannelSendMedia = s.channelSendMedia
		apphook.ChannelGetHistory = s.channelGetHistory
		apphook.ChannelEditMessage = s.channelEditMessage
		apphook.ChannelGetMessagesViews = s.channelGetMessagesViews
		apphook.ChannelDifference = s.channelDifference
		apphook.ChannelExportInvite = s.channelExportInvite
		apphook.ChannelDialogs = s.channelDialogs
		apphook.ChannelCheckUsername = s.channelCheckUsername
		apphook.ChannelUpdateUsername = s.channelUpdateUsername
		apphook.ChannelChats = s.channelChats
		apphook.ChannelSearch = s.channelSearch
		apphook.ChannelMessagesById = s.channelMessagesById
		apphook.ChannelPostForwarded = s.channelPostForwarded
		apphook.ChannelEditAbout = s.channelEditAbout
	})
}

// ---------------------------------------------------------------- loading

func (s *Service) loadChannel(ctx context.Context, id int64) *channelDO {
	var c channelDO
	if err := s.db().QueryRowPartial(ctx, &c, "select "+channelCols+" from archer_channels where id = ? limit 1", id); err != nil || c.Id == 0 {
		return nil
	}
	return &c
}

func (s *Service) loadMember(ctx context.Context, ch, uid int64) *memberDO {
	var m memberDO
	if err := s.db().QueryRowPartial(ctx, &m, "select channel_id, user_id, role, date, inviter, read_max from archer_channel_members where channel_id = ? and user_id = ? limit 1", ch, uid); err != nil || m.UserId == 0 {
		return nil
	}
	return &m
}

func canPost(c *channelDO, m *memberDO) bool {
	if m == nil {
		return false
	}
	if c.Megagroup {
		return true
	}
	return m.Role == "creator" || m.Role == "admin"
}

// inputChannelId - the channel of an InputChannel / InputPeer
func inputChannelId(in *mtproto.InputChannel) int64 { return in.GetChannelId() }

func fullAdminRights() *mtproto.ChatAdminRights {
	return mtproto.MakeTLChatAdminRights(&mtproto.ChatAdminRights{ChangeInfo: true, PostMessages: true, EditMessages: true, DeleteMessages: true,
		BanUsers: true, InviteUsers: true, PinMessages: true, AddAdmins: true, ManageCall: true, Other: true, PostStories: true, EditStories: true, DeleteStories: true}).To_ChatAdminRights()
}

// channelChat - the channel object as seen by viewer
func (s *Service) channelChat(ctx context.Context, c *channelDO, viewer int64) *mtproto.Chat {
	if c.Deleted {
		return mtproto.MakeTLChannelForbidden(&mtproto.Chat{Id: c.Id, AccessHash_INT64: c.AccessHash, Title: c.Title, Broadcast: c.Broadcast, Megagroup: c.Megagroup}).To_Chat()
	}
	m := s.loadMember(ctx, c.Id, viewer)
	ch := &mtproto.Chat{
		Id: c.Id, AccessHash_FLAGINT64: wrapperspb.Int64(c.AccessHash), Title: c.Title, Date: c.Date,
		Broadcast: c.Broadcast, Megagroup: c.Megagroup, Signatures: c.Signatures, Left: m == nil,
		ParticipantsCount_FLAGINT32: wrapperspb.Int32(c.Members),
		Photo: mtproto.MakeTLChatPhotoEmpty(nil).To_ChatPhoto(),
	}
	if c.Username != "" {
		ch.Username = wrapperspb.String(c.Username)
	}
	ch.Verified = s.channelVerified(ctx, c.Id)
	if m != nil && m.Role == "creator" {
		ch.Creator = true
		ch.AdminRights = fullAdminRights()
	} else if m != nil && m.Role == "admin" {
		ch.AdminRights = fullAdminRights()
	}
	if p := channelPhoto(c); p != nil {
		ch.Photo = mtproto.MakeTLChatPhoto(&mtproto.ChatPhoto{PhotoId: p.GetId(), DcId: 1}).To_ChatPhoto()
	}
	if c.Megagroup {
		ch.DefaultBannedRights = mtproto.MakeTLChatBannedRights(&mtproto.ChatBannedRights{UntilDate: 2147483647}).To_ChatBannedRights()
	}
	return mtproto.MakeTLChannel(ch).To_Chat()
}

func channelPhoto(c *channelDO) *mtproto.Photo {
	if c.Photo == "" {
		return nil
	}
	p := &mtproto.Photo{}
	if json.Unmarshal([]byte(c.Photo), p) != nil || p.Id == 0 {
		return nil
	}
	return mtproto.MakeTLPhoto(p).To_Photo()
}

// the message as stored, adjusted for the viewer (out flag, views)
func (s *Service) channelMessage(row *struct {
	Id    int32  `db:"id"`
	From  int64  `db:"from_id"`
	Data  string `db:"data"`
	Views int32  `db:"views"`
}, viewer int64) *mtproto.Message {
	m := &mtproto.Message{}
	if json.Unmarshal([]byte(row.Data), m) != nil {
		return nil
	}
	m.Out = row.From == viewer
	if m.Action == nil {
		m.Views = wrapperspb.Int32(row.Views)
		return mtproto.MakeTLMessage(m).To_Message()
	}
	return mtproto.MakeTLMessageService(m).To_Message()
}

type chanMsgRow = struct {
	Id    int32  `db:"id"`
	From  int64  `db:"from_id"`
	Data  string `db:"data"`
	Views int32  `db:"views"`
}

func (s *Service) channelMessages(ctx context.Context, ch int64, viewer int64, where string, args ...interface{}) ([]*mtproto.Message, []int64) {
	var rows []*chanMsgRow
	_ = s.db().QueryRowsPartial(ctx, &rows, "select id, from_id, data, views from archer_channel_msgs where channel_id = ? and deleted = 0 and "+where, append([]interface{}{ch}, args...)...)
	out := []*mtproto.Message{}
	users := []int64{}
	for _, r := range rows {
		if m := s.channelMessage(r, viewer); m != nil {
			out = append(out, m)
			users = append(users, r.From)
		}
	}
	return out, users
}

// ---------------------------------------------------------------- events and delivery

// nextPts - one more event of the channel (call with the channel lock held)
func (s *Service) channelEvent(ctx context.Context, ch int64, kind string, ids []int32) int32 {
	var r struct {
		Pts int32 `db:"pts"`
	}
	_ = s.db().QueryRowPartial(ctx, &r, "select pts from archer_channels where id = ? limit 1", ch)
	pts := r.Pts + 1
	idsJSON, _ := json.Marshal(ids)
	_, _ = s.db().Exec(ctx, "update archer_channels set pts = ? where id = ?", pts, ch)
	_, _ = s.db().Exec(ctx, "insert into archer_channel_events(channel_id, pts, kind, ids) values (?, ?, ?, ?)", ch, pts, kind, string(idsJSON))
	return pts
}

func (s *Service) channelMembers(ctx context.Context, ch int64) []int64 {
	var rows []struct {
		U int64 `db:"user_id"`
	}
	_ = s.db().QueryRowsPartial(ctx, &rows, "select user_id from archer_channel_members where channel_id = ? limit 200000", ch)
	out := make([]int64, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.U)
	}
	return out
}

func (s *Service) pushChannelUpdates(ctx context.Context, c *channelDO, skip int64, userIds []int64, mk func(viewer int64) *mtproto.Update) {
	if s.svcCtx.Dao.SyncClient == nil {
		return
	}
	for _, uid := range s.channelMembers(ctx, c.Id) {
		if uid == skip {
			continue
		}
		upd := mk(uid)
		if upd == nil {
			continue
		}
		updates := mtproto.MakeTLUpdates(&mtproto.Updates{
			Updates: []*mtproto.Update{upd}, Users: s.storyUsers(ctx, uid, userIds...), Chats: []*mtproto.Chat{s.channelChat(ctx, c, uid)},
			Date: int32(time.Now().Unix()), Seq: 0,
		}).To_Updates()
		s.syncPush(ctx, uid, updates)
	}
}

// ---------------------------------------------------------------- posting

func (s *Service) channelPost(ctx context.Context, chId, uid int64, m *mtproto.Message, randomId int64) (*mtproto.Updates, error) {
	s.channelsInit()
	c := s.loadChannel(ctx, chId)
	if c == nil || c.Deleted {
		return nil, mtproto.ErrChannelInvalid
	}
	mem := s.loadMember(ctx, chId, uid)
	if !canPost(c, mem) {
		return nil, mtproto.ErrChatAdminRequired
	}
	lk := channelLock(chId)
	lk.Lock()
	if randomId != 0 {
		// the same send again (a retry) - answer with the post already made
		var old []*chanMsgRow
		_ = s.db().QueryRowsPartial(ctx, &old, "select id, from_id, data, views from archer_channel_msgs where channel_id = ? and from_id = ? and random_id = ? limit 1", chId, uid, randomId)
		if len(old) > 0 {
			lk.Unlock()
			// the current pts with pts_count 0: the app applies it whatever pts it already has
			var p struct {
				Pts int32 `db:"pts"`
			}
			_ = s.db().QueryRowPartial(ctx, &p, "select pts from archer_channels where id = ? limit 1", chId)
			return mtproto.MakeTLUpdates(&mtproto.Updates{Updates: []*mtproto.Update{
				mtproto.MakeTLUpdateMessageID(&mtproto.Update{Id_INT32: old[0].Id, RandomId: randomId}).To_Update(),
				mtproto.MakeTLUpdateNewChannelMessage(&mtproto.Update{Message_MESSAGE: s.channelMessage(old[0], uid), Pts_INT32: p.Pts, PtsCount: 0}).To_Update(),
			}, Users: s.storyUsers(ctx, uid, uid), Chats: []*mtproto.Chat{s.channelChat(ctx, c, uid)}, Date: int32(time.Now().Unix())}).To_Updates(), nil
		}
	}
	var top struct {
		Top int32 `db:"top_id"`
	}
	_ = s.db().QueryRowPartial(ctx, &top, "select top_id from archer_channels where id = ? limit 1", chId)
	id := top.Top + 1
	m.Id = id
	m.PeerId = mtproto.MakeTLPeerChannel(&mtproto.Peer{ChannelId: chId}).To_Peer()
	m.Date = int32(time.Now().Unix())
	if c.Broadcast {
		m.Post = true
		if c.Signatures {
			name := s.bapiUserRow(ctx, uid).First
			m.PostAuthor = wrapperspb.String(name)
		}
	} else {
		m.FromId = mtproto.MakePeerUser(uid)
	}
	if m.Entities == nil {
		m.Entities = []*mtproto.MessageEntity{}
	}
	pts := s.channelEvent(ctx, chId, "new", []int32{id})
	data, _ := json.Marshal(mtproto.MakeTLMessage(m).To_Message())
	_, err := s.db().Exec(ctx, "insert into archer_channel_msgs(channel_id, id, from_id, date, data, pts, random_id) values (?, ?, ?, ?, ?, ?, ?)", chId, id, uid, m.Date, string(data), pts, randomId)
	_, _ = s.db().Exec(ctx, "update archer_channels set top_id = ? where id = ?", id, chId)
	_, _ = s.db().Exec(ctx, "update archer_channel_members set read_max = ? where channel_id = ? and user_id = ?", id, chId, uid)
	lk.Unlock()
	if err != nil {
		logx.WithContext(ctx).Errorf("channel post: %v", err)
		return nil, mtproto.ErrInternalServerError
	}
	c.Pts, c.TopId = pts, id
	row := &chanMsgRow{Id: id, From: uid, Data: string(data)}
	go s.pushChannelUpdates(context.Background(), c, uid, []int64{uid}, func(viewer int64) *mtproto.Update {
		return mtproto.MakeTLUpdateNewChannelMessage(&mtproto.Update{Message_MESSAGE: s.channelMessage(row, viewer), Pts_INT32: pts, PtsCount: 1}).To_Update()
	})
	upds := []*mtproto.Update{}
	if randomId != 0 {
		upds = append(upds, mtproto.MakeTLUpdateMessageID(&mtproto.Update{Id_INT32: id, RandomId: randomId}).To_Update())
	}
	upds = append(upds, mtproto.MakeTLUpdateNewChannelMessage(&mtproto.Update{Message_MESSAGE: s.channelMessage(row, uid), Pts_INT32: pts, PtsCount: 1}).To_Update())
	return mtproto.MakeTLUpdates(&mtproto.Updates{Updates: upds, Users: s.storyUsers(ctx, uid, uid), Chats: []*mtproto.Chat{s.channelChat(ctx, c, uid)}, Date: int32(time.Now().Unix())}).To_Updates(), nil
}

func replyHeader(in *mtproto.InputReplyTo) *mtproto.MessageReplyHeader {
	if in == nil || in.GetReplyToMsgId() == 0 {
		return nil
	}
	id := in.GetReplyToMsgId()
	return mtproto.MakeTLMessageReplyHeader(&mtproto.MessageReplyHeader{ReplyToMsgId_FLAGINT32: wrapperspb.Int32(id), ReplyToMsgId_INT32: id, ReplyToMsgId: id}).To_MessageReplyHeader()
}

func (s *Service) channelSendMessage(ctx context.Context, in *mtproto.TLMessagesSendMessage) (*mtproto.Updates, error) {
	uid := voipUser(ctx)
	if strings.TrimSpace(in.GetMessage()) == "" {
		return nil, mtproto.ErrMessageEmpty
	}
	m := &mtproto.Message{Message: in.GetMessage(), Entities: in.GetEntities(), ReplyMarkup: in.GetReplyMarkup(), Silent: in.GetSilent(), Noforwards: in.GetNoforwards(),
		ReplyTo: replyHeader(in.GetReplyTo())}
	return s.channelPost(ctx, in.GetPeer().GetChannelId(), uid, m, in.GetRandomId())
}

func (s *Service) channelSendMedia(ctx context.Context, in *mtproto.TLMessagesSendMedia) (*mtproto.Updates, error) {
	uid := voipUser(ctx)
	media, err := s.storyMedia(ctx, uploadOwner(ctx, uid), in.GetMedia())
	if err != nil {
		return nil, mtproto.ErrMediaInvalid
	}
	m := &mtproto.Message{Message: in.GetMessage(), Entities: in.GetEntities(), Media: media, ReplyMarkup: in.GetReplyMarkup(), Silent: in.GetSilent(),
		ReplyTo: replyHeader(in.GetReplyTo())}
	return s.channelPost(ctx, in.GetPeer().GetChannelId(), uid, m, in.GetRandomId())
}

func (s *Service) channelEditMessage(ctx context.Context, in *mtproto.TLMessagesEditMessage) (*mtproto.Updates, error) {
	s.channelsInit()
	uid := voipUser(ctx)
	chId := in.GetPeer().GetChannelId()
	c := s.loadChannel(ctx, chId)
	if c == nil {
		return nil, mtproto.ErrChannelInvalid
	}
	var rows []*chanMsgRow
	_ = s.db().QueryRowsPartial(ctx, &rows, "select id, from_id, data, views from archer_channel_msgs where channel_id = ? and id = ? and deleted = 0 limit 1", chId, in.GetId())
	if len(rows) == 0 {
		return nil, mtproto.ErrMessageIdInvalid
	}
	mem := s.loadMember(ctx, chId, uid)
	if mem == nil || (rows[0].From != uid && mem.Role != "creator" && mem.Role != "admin") {
		return nil, mtproto.ErrMessageAuthorRequired
	}
	m := &mtproto.Message{}
	_ = json.Unmarshal([]byte(rows[0].Data), m)
	if in.GetMessage() != nil {
		m.Message = in.GetMessage().GetValue()
		m.Entities = in.GetEntities()
		if m.Entities == nil {
			m.Entities = []*mtproto.MessageEntity{}
		}
	}
	if in.GetReplyMarkup() != nil {
		m.ReplyMarkup = in.GetReplyMarkup()
	}
	if in.GetMedia() != nil {
		if media, err := s.storyMedia(ctx, uploadOwner(ctx, uid), in.GetMedia()); err == nil {
			m.Media = media
		}
	}
	m.EditDate = wrapperspb.Int32(int32(time.Now().Unix()))
	lk := channelLock(chId)
	lk.Lock()
	pts := s.channelEvent(ctx, chId, "edit", []int32{in.GetId()})
	data, _ := json.Marshal(m)
	_, _ = s.db().Exec(ctx, "update archer_channel_msgs set data = ?, edit_date = ? where channel_id = ? and id = ?", string(data), m.EditDate.Value, chId, in.GetId())
	lk.Unlock()
	row := &chanMsgRow{Id: in.GetId(), From: rows[0].From, Data: string(data), Views: rows[0].Views}
	go s.pushChannelUpdates(context.Background(), c, uid, []int64{rows[0].From}, func(viewer int64) *mtproto.Update {
		return mtproto.MakeTLUpdateEditChannelMessage(&mtproto.Update{Message_MESSAGE: s.channelMessage(row, viewer), Pts_INT32: pts, PtsCount: 1}).To_Update()
	})
	return mtproto.MakeTLUpdates(&mtproto.Updates{
		Updates: []*mtproto.Update{mtproto.MakeTLUpdateEditChannelMessage(&mtproto.Update{Message_MESSAGE: s.channelMessage(row, uid), Pts_INT32: pts, PtsCount: 1}).To_Update()},
		Users: s.storyUsers(ctx, uid, rows[0].From), Chats: []*mtproto.Chat{s.channelChat(ctx, c, uid)}, Date: int32(time.Now().Unix()),
	}).To_Updates(), nil
}

// ---------------------------------------------------------------- reading

func (s *Service) channelGetHistory(ctx context.Context, in *mtproto.TLMessagesGetHistory) (*mtproto.Messages_Messages, error) {
	s.channelsInit()
	uid := voipUser(ctx)
	chId := in.GetPeer().GetChannelId()
	c := s.loadChannel(ctx, chId)
	if c == nil {
		return nil, mtproto.ErrChannelInvalid
	}
	limit := in.GetLimit()
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	off, add := in.GetOffsetId(), in.GetAddOffset()
	var msgs []*mtproto.Message
	var users []int64
	switch {
	case off == 0 || off > c.TopId:
		msgs, users = s.channelMessages(ctx, chId, uid, "1 order by id desc limit ?", limit)
	case add >= 0:
		msgs, users = s.channelMessages(ctx, chId, uid, "id < ? order by id desc limit ? offset ?", off, limit, add)
	default:
		newer, u1 := s.channelMessages(ctx, chId, uid, "id >= ? order by id asc limit ?", off, -add)
		older, u2 := s.channelMessages(ctx, chId, uid, "id < ? order by id desc limit ?", off, limit+add)
		sort.Slice(newer, func(i, j int) bool { return newer[i].Id > newer[j].Id })
		msgs, users = append(newer, older...), append(u1, u2...)
	}
	var cnt struct {
		N int32 `db:"n"`
	}
	_ = s.db().QueryRowPartial(ctx, &cnt, "select count(*) n from archer_channel_msgs where channel_id = ? and deleted = 0", chId)
	return mtproto.MakeTLMessagesChannelMessages(&mtproto.Messages_Messages{
		Pts: c.Pts, Count: cnt.N, Messages: msgs, Chats: []*mtproto.Chat{s.channelChat(ctx, c, uid)}, Users: s.storyUsers(ctx, uid, users...),
	}).To_Messages_Messages(), nil
}

func (s *Service) channelGetMessagesViews(ctx context.Context, in *mtproto.TLMessagesGetMessagesViews) (*mtproto.Messages_MessageViews, error) {
	s.channelsInit()
	uid := voipUser(ctx)
	chId := in.GetPeer().GetChannelId()
	views := []*mtproto.MessageViews{}
	for _, id := range in.GetId() {
		if mtproto.FromBool(in.GetIncrement()) {
			_, _ = s.db().Exec(ctx, "update archer_channel_msgs set views = views + 1 where channel_id = ? and id = ?", chId, id)
		}
		var r struct {
			V int32 `db:"views"`
		}
		_ = s.db().QueryRowPartial(ctx, &r, "select views from archer_channel_msgs where channel_id = ? and id = ? limit 1", chId, id)
		views = append(views, mtproto.MakeTLMessageViews(&mtproto.MessageViews{Views: wrapperspb.Int32(r.V)}).To_MessageViews())
	}
	chats := []*mtproto.Chat{}
	if c := s.loadChannel(ctx, chId); c != nil {
		chats = append(chats, s.channelChat(ctx, c, uid))
	}
	return mtproto.MakeTLMessagesMessageViews(&mtproto.Messages_MessageViews{Views: views, Chats: chats, Users: []*mtproto.User{}}).To_Messages_MessageViews(), nil
}

// updates.getChannelDifference: new posts after pts, edits and deletions as other updates
func (s *Service) channelDifference(ctx context.Context, in *mtproto.TLUpdatesGetChannelDifference) (*mtproto.Updates_ChannelDifference, error) {
	s.channelsInit()
	uid := voipUser(ctx)
	chId := in.GetChannel().GetChannelId()
	c := s.loadChannel(ctx, chId)
	if c == nil {
		return nil, mtproto.ErrChannelInvalid
	}
	pts := in.GetPts()
	if pts <= 0 || pts >= c.Pts {
		return mtproto.MakeTLUpdatesChannelDifferenceEmpty(&mtproto.Updates_ChannelDifference{Final: true, Pts: c.Pts, Timeout: wrapperspb.Int32(30)}).To_Updates_ChannelDifference(), nil
	}
	var evs []struct {
		Pts  int32  `db:"pts"`
		Kind string `db:"kind"`
		Ids  string `db:"ids"`
	}
	_ = s.db().QueryRowsPartial(ctx, &evs, "select pts, kind, ids from archer_channel_events where channel_id = ? and pts > ? order by pts limit 2000", chId, pts)
	newIds := map[int32]bool{}
	other := []*mtproto.Update{}
	for _, e := range evs {
		var ids []int32
		_ = json.Unmarshal([]byte(e.Ids), &ids)
		switch e.Kind {
		case "new":
			for _, id := range ids {
				newIds[id] = true
			}
		case "edit":
			for _, id := range ids {
				if newIds[id] {
					continue
				}
				if ms, _ := s.channelMessages(ctx, chId, uid, "id = ? limit 1", id); len(ms) > 0 {
					other = append(other, mtproto.MakeTLUpdateEditChannelMessage(&mtproto.Update{Message_MESSAGE: ms[0], Pts_INT32: e.Pts, PtsCount: 1}).To_Update())
				}
			}
		case "delete":
			other = append(other, mtproto.MakeTLUpdateDeleteChannelMessages(&mtproto.Update{ChannelId: chId, Messages: ids, Pts_INT32: e.Pts, PtsCount: int32(len(ids))}).To_Update())
		}
	}
	newMsgs := []*mtproto.Message{}
	users := []int64{}
	if len(newIds) > 0 {
		ids := make([]string, 0, len(newIds))
		for id := range newIds {
			ids = append(ids, fmt.Sprint(id))
		}
		newMsgs, users = s.channelMessages(ctx, chId, uid, "id in ("+strings.Join(ids, ",")+") order by id")
	}
	return mtproto.MakeTLUpdatesChannelDifference(&mtproto.Updates_ChannelDifference{
		Final: true, Pts: c.Pts, Timeout: wrapperspb.Int32(30), NewMessages: newMsgs, OtherUpdates: other,
		Chats: []*mtproto.Chat{s.channelChat(ctx, c, uid)}, Users: s.storyUsers(ctx, uid, users...),
	}).To_Updates_ChannelDifference(), nil
}

// the channels in the chat list
func (s *Service) channelDialogs(ctx context.Context, uid int64, ids []int64) ([]*mtproto.Dialog, []*mtproto.Message, []*mtproto.Chat, []*mtproto.User) {
	s.channelsInit()
	var mems []*memberDO
	_ = s.db().QueryRowsPartial(ctx, &mems, "select channel_id, user_id, role, date, inviter, read_max from archer_channel_members where user_id = ? limit 500", uid)
	dialogs := []*mtproto.Dialog{}
	msgs := []*mtproto.Message{}
	chats := []*mtproto.Chat{}
	users := []int64{}
	for _, m := range mems {
		if ids != nil && !hasId(ids, m.ChannelId) {
			continue
		}
		c := s.loadChannel(ctx, m.ChannelId)
		if c == nil || c.Deleted {
			continue
		}
		var unread struct {
			N int32 `db:"n"`
		}
		_ = s.db().QueryRowPartial(ctx, &unread, "select count(*) n from archer_channel_msgs where channel_id = ? and id > ? and deleted = 0 and from_id <> ?", c.Id, m.ReadMax, uid)
		top, u := s.channelMessages(ctx, c.Id, uid, "1 order by id desc limit 1")
		topId := int32(0)
		if len(top) > 0 {
			topId = top[0].Id
			msgs = append(msgs, top[0])
			users = append(users, u...)
		}
		dialogs = append(dialogs, mtproto.MakeTLDialog(&mtproto.Dialog{
			Peer: mtproto.MakeTLPeerChannel(&mtproto.Peer{ChannelId: c.Id}).To_Peer(), TopMessage: topId, ReadInboxMaxId: m.ReadMax, ReadOutboxMaxId: c.TopId,
			UnreadCount: unread.N, Pts: wrapperspb.Int32(c.Pts),
			NotifySettings: mtproto.MakeTLPeerNotifySettings(&mtproto.PeerNotifySettings{}).To_PeerNotifySettings(),
		}).To_Dialog())
		chats = append(chats, s.channelChat(ctx, c, uid))
	}
	return dialogs, msgs, chats, s.storyUsers(ctx, uid, users...)
}

func (s *Service) channelExportInvite(ctx context.Context, in *mtproto.TLMessagesExportChatInvite) (*mtproto.ExportedChatInvite, error) {
	s.channelsInit()
	uid := voipUser(ctx)
	chId := in.GetPeer().GetChannelId()
	c := s.loadChannel(ctx, chId)
	if c == nil {
		return nil, mtproto.ErrChannelInvalid
	}
	hash := c.InviteHash
	if hash == "" || in.GetLegacyRevokePermanent() {
		hash = randHex(8)
		_, _ = s.db().Exec(ctx, "update archer_channels set invite_hash = ? where id = ?", hash, chId)
	}
	return mtproto.MakeTLChatInviteExported(&mtproto.ExportedChatInvite{Permanent: true, Link: "https://archergram.com/+" + hash, AdminId: uid, Date: c.Date}).To_ExportedChatInvite(), nil
}

// ---------------------------------------------------------------- RPCChannels

func (s *Service) ChannelsCreateChannel(ctx context.Context, in *mtproto.TLChannelsCreateChannel) (*mtproto.Updates, error) {
	s.channelsInit()
	uid := voipUser(ctx)
	title := strings.TrimSpace(in.GetTitle())
	if uid == 0 || title == "" {
		return nil, mtproto.ErrChatTitleEmpty
	}
	var next struct {
		Id int64 `db:"n"`
	}
	_ = s.db().QueryRowPartial(ctx, &next, "select greatest(coalesce(max(id), 0) + 1, 1000000001) n from archer_channels")
	now := int32(time.Now().Unix())
	c := &channelDO{Id: next.Id, AccessHash: rand.Int63(), Creator: uid, Title: title, About: in.GetAbout(), Broadcast: !in.GetMegagroup(), Megagroup: in.GetMegagroup(), Date: now, Members: 1}
	if _, err := s.db().Exec(ctx, "insert into archer_channels(id, access_hash, creator, title, about, photo, broadcast, megagroup, date, members) values (?, ?, ?, ?, ?, '', ?, ?, ?, 1)",
		c.Id, c.AccessHash, uid, c.Title, c.About, c.Broadcast, c.Megagroup, now); err != nil {
		logx.WithContext(ctx).Errorf("channels.createChannel: %v", err)
		return nil, mtproto.ErrInternalServerError
	}
	_, _ = s.db().Exec(ctx, "insert into archer_channel_members(channel_id, user_id, role, date) values (?, ?, 'creator', ?)", c.Id, uid, now)
	// the "channel created" service message
	action := mtproto.MakeTLMessageActionChannelCreate(&mtproto.MessageAction{Title_STRING: title}).To_MessageAction()
	return s.channelService(ctx, c, uid, action)
}

// channelService - a service message (created, title changed...) in the channel
func (s *Service) channelService(ctx context.Context, c *channelDO, uid int64, action *mtproto.MessageAction) (*mtproto.Updates, error) {
	lk := channelLock(c.Id)
	lk.Lock()
	var top struct {
		Top int32 `db:"top_id"`
	}
	_ = s.db().QueryRowPartial(ctx, &top, "select top_id from archer_channels where id = ? limit 1", c.Id)
	id := top.Top + 1
	m := &mtproto.Message{Id: id, PeerId: mtproto.MakeTLPeerChannel(&mtproto.Peer{ChannelId: c.Id}).To_Peer(), Date: int32(time.Now().Unix()), Action: action, Post: c.Broadcast}
	if !c.Broadcast {
		m.FromId = mtproto.MakePeerUser(uid)
	}
	pts := s.channelEvent(ctx, c.Id, "new", []int32{id})
	data, _ := json.Marshal(mtproto.MakeTLMessageService(m).To_Message())
	_, _ = s.db().Exec(ctx, "insert into archer_channel_msgs(channel_id, id, from_id, date, data, pts) values (?, ?, ?, ?, ?, ?)", c.Id, id, uid, m.Date, string(data), pts)
	_, _ = s.db().Exec(ctx, "update archer_channels set top_id = ? where id = ?", id, c.Id)
	_, _ = s.db().Exec(ctx, "update archer_channel_members set read_max = ? where channel_id = ? and user_id = ?", id, c.Id, uid)
	lk.Unlock()
	c.Pts, c.TopId = pts, id
	row := &chanMsgRow{Id: id, From: uid, Data: string(data)}
	go s.pushChannelUpdates(context.Background(), c, uid, []int64{uid}, func(viewer int64) *mtproto.Update {
		return mtproto.MakeTLUpdateNewChannelMessage(&mtproto.Update{Message_MESSAGE: s.channelMessage(row, viewer), Pts_INT32: pts, PtsCount: 1}).To_Update()
	})
	return mtproto.MakeTLUpdates(&mtproto.Updates{
		Updates: []*mtproto.Update{
			mtproto.MakeTLUpdateChannel(&mtproto.Update{ChannelId: c.Id}).To_Update(),
			mtproto.MakeTLUpdateNewChannelMessage(&mtproto.Update{Message_MESSAGE: s.channelMessage(row, uid), Pts_INT32: pts, PtsCount: 1}).To_Update(),
		},
		Users: s.storyUsers(ctx, uid, uid), Chats: []*mtproto.Chat{s.channelChat(ctx, c, uid)}, Date: int32(time.Now().Unix()),
	}).To_Updates(), nil
}

func (s *Service) channelUpdate(ctx context.Context, c *channelDO, uid int64) *mtproto.Updates {
	return mtproto.MakeTLUpdates(&mtproto.Updates{
		Updates: []*mtproto.Update{mtproto.MakeTLUpdateChannel(&mtproto.Update{ChannelId: c.Id}).To_Update()},
		Users:   []*mtproto.User{}, Chats: []*mtproto.Chat{s.channelChat(ctx, c, uid)}, Date: int32(time.Now().Unix()),
	}).To_Updates()
}

func (s *Service) ChannelsGetChannels(ctx context.Context, in *mtproto.TLChannelsGetChannels) (*mtproto.Messages_Chats, error) {
	s.channelsInit()
	uid := voipUser(ctx)
	chats := []*mtproto.Chat{}
	for _, ic := range in.GetId() {
		if c := s.loadChannel(ctx, inputChannelId(ic)); c != nil {
			chats = append(chats, s.channelChat(ctx, c, uid))
		}
	}
	return mtproto.MakeTLMessagesChats(&mtproto.Messages_Chats{Chats: chats}).To_Messages_Chats(), nil
}

func (s *Service) ChannelsGetFullChannel(ctx context.Context, in *mtproto.TLChannelsGetFullChannel) (*mtproto.Messages_ChatFull, error) {
	s.channelsInit()
	uid := voipUser(ctx)
	c := s.loadChannel(ctx, inputChannelId(in.GetChannel()))
	if c == nil {
		return nil, mtproto.ErrChannelInvalid
	}
	m := s.loadMember(ctx, c.Id, uid)
	admin := m != nil && (m.Role == "creator" || m.Role == "admin")
	var admins struct {
		N int32 `db:"n"`
	}
	_ = s.db().QueryRowPartial(ctx, &admins, "select count(*) n from archer_channel_members where channel_id = ? and role in ('creator', 'admin')", c.Id)
	full := &mtproto.ChatFull{
		Id: c.Id, About: c.About, ParticipantsCount: wrapperspb.Int32(c.Members), AdminsCount: wrapperspb.Int32(admins.N),
		ReadInboxMaxId: c.TopId, ReadOutboxMaxId: c.TopId, Pts: c.Pts, CanViewParticipants: admin || c.Megagroup, CanSetUsername: admin, CanDeleteChannel: m != nil && m.Role == "creator",
		NotifySettings: mtproto.MakeTLPeerNotifySettings(&mtproto.PeerNotifySettings{}).To_PeerNotifySettings(), BotInfo: []*mtproto.BotInfo{},
		ChatPhoto: mtproto.MakeTLPhotoEmpty(nil).To_Photo(), KickedCount: wrapperspb.Int32(0), BannedCount: wrapperspb.Int32(0),
	}
	if m != nil {
		full.ReadInboxMaxId = m.ReadMax
	}
	if p := channelPhoto(c); p != nil {
		full.ChatPhoto = p
	}
	if admin && c.InviteHash != "" {
		full.ExportedInvite = mtproto.MakeTLChatInviteExported(&mtproto.ExportedChatInvite{Permanent: true, Link: "https://archergram.com/+" + c.InviteHash, AdminId: c.Creator, Date: c.Date}).To_ExportedChatInvite()
	}
	return mtproto.MakeTLMessagesChatFull(&mtproto.Messages_ChatFull{
		FullChat: mtproto.MakeTLChannelFull(full).To_ChatFull(), Chats: []*mtproto.Chat{s.channelChat(ctx, c, uid)}, Users: s.storyUsers(ctx, uid, c.Creator),
	}).To_Messages_ChatFull(), nil
}

func (s *Service) participant(m *memberDO, viewer int64) *mtproto.ChannelParticipant {
	switch {
	case m.Role == "creator":
		return mtproto.MakeTLChannelParticipantCreator(&mtproto.ChannelParticipant{UserId: m.UserId, AdminRights: fullAdminRights()}).To_ChannelParticipant()
	case m.Role == "admin":
		return mtproto.MakeTLChannelParticipantAdmin(&mtproto.ChannelParticipant{UserId: m.UserId, Date: m.Date, AdminRights: fullAdminRights(), PromotedBy: m.Inviter, Self: m.UserId == viewer}).To_ChannelParticipant()
	case m.UserId == viewer:
		return mtproto.MakeTLChannelParticipantSelf(&mtproto.ChannelParticipant{UserId: m.UserId, Date: m.Date, InviterId_INT64: m.Inviter}).To_ChannelParticipant()
	}
	return mtproto.MakeTLChannelParticipant(&mtproto.ChannelParticipant{UserId: m.UserId, Date: m.Date}).To_ChannelParticipant()
}

func (s *Service) ChannelsGetParticipants(ctx context.Context, in *mtproto.TLChannelsGetParticipants) (*mtproto.Channels_ChannelParticipants, error) {
	s.channelsInit()
	uid := voipUser(ctx)
	chId := inputChannelId(in.GetChannel())
	where := ""
	if in.GetFilter().GetPredicateName() == mtproto.Predicate_channelParticipantsAdmins {
		where = " and role in ('creator', 'admin')"
	}
	limit := in.GetLimit()
	if limit <= 0 || limit > 200 {
		limit = 200
	}
	var mems []*memberDO
	_ = s.db().QueryRowsPartial(ctx, &mems, "select channel_id, user_id, role, date, inviter, read_max from archer_channel_members where channel_id = ?"+where+" order by role = 'creator' desc, date limit ? offset ?", chId, limit, in.GetOffset())
	parts := []*mtproto.ChannelParticipant{}
	ids := []int64{}
	for _, m := range mems {
		parts = append(parts, s.participant(m, uid))
		ids = append(ids, m.UserId)
	}
	var cnt struct {
		N int32 `db:"n"`
	}
	_ = s.db().QueryRowPartial(ctx, &cnt, "select count(*) n from archer_channel_members where channel_id = ?"+where, chId)
	return mtproto.MakeTLChannelsChannelParticipants(&mtproto.Channels_ChannelParticipants{Count: cnt.N, Participants: parts, Chats: []*mtproto.Chat{}, Users: s.storyUsers(ctx, uid, ids...)}).To_Channels_ChannelParticipants(), nil
}

func (s *Service) ChannelsGetParticipant(ctx context.Context, in *mtproto.TLChannelsGetParticipant) (*mtproto.Channels_ChannelParticipant, error) {
	s.channelsInit()
	uid := voipUser(ctx)
	target := storyPeer(in.GetParticipant(), uid)
	m := s.loadMember(ctx, inputChannelId(in.GetChannel()), target)
	if m == nil {
		return nil, mtproto.ErrUserNotParticipant
	}
	return mtproto.MakeTLChannelsChannelParticipant(&mtproto.Channels_ChannelParticipant{Participant: s.participant(m, uid), Chats: []*mtproto.Chat{}, Users: s.storyUsers(ctx, uid, target)}).To_Channels_ChannelParticipant(), nil
}

func (s *Service) addMember(ctx context.Context, c *channelDO, uid, inviter int64) bool {
	res, err := s.db().Exec(ctx, "insert ignore into archer_channel_members(channel_id, user_id, role, date, inviter, read_max) values (?, ?, 'member', ?, ?, ?)", c.Id, uid, time.Now().Unix(), inviter, c.TopId)
	if err != nil {
		return false
	}
	if n, _ := res.RowsAffected(); n == 1 {
		_, _ = s.db().Exec(ctx, "update archer_channels set members = members + 1 where id = ?", c.Id)
		c.Members++
		return true
	}
	return false
}

func (s *Service) channelJoin(ctx context.Context, ic *mtproto.InputChannel) (*mtproto.Updates, error) {
	s.channelsInit()
	uid := voipUser(ctx)
	c := s.loadChannel(ctx, inputChannelId(ic))
	if c == nil || c.Deleted {
		return nil, mtproto.ErrChannelInvalid
	}
	s.addMember(ctx, c, uid, 0)
	return s.channelUpdate(ctx, c, uid), nil
}

func (s *Service) ChannelsJoinChannel7F6A1E22(ctx context.Context, in *mtproto.TLChannelsJoinChannel7F6A1E22) (*mtproto.Messages_ChatInviteJoinResult, error) {
	u, err := s.channelJoin(ctx, in.GetChannel())
	if err != nil {
		return nil, err
	}
	return mtproto.MakeTLMessagesChatInviteJoinResultOk(&mtproto.Messages_ChatInviteJoinResult{Updates: u}).To_Messages_ChatInviteJoinResult(), nil
}

func (s *Service) ChannelsJoinChannel24B524C5(ctx context.Context, in *mtproto.TLChannelsJoinChannel24B524C5) (*mtproto.Updates, error) {
	return s.channelJoin(ctx, in.GetChannel())
}

func (s *Service) ChannelsLeaveChannel(ctx context.Context, in *mtproto.TLChannelsLeaveChannel) (*mtproto.Updates, error) {
	s.channelsInit()
	uid := voipUser(ctx)
	c := s.loadChannel(ctx, inputChannelId(in.GetChannel()))
	if c == nil {
		return nil, mtproto.ErrChannelInvalid
	}
	if res, err := s.db().Exec(ctx, "delete from archer_channel_members where channel_id = ? and user_id = ? and role <> 'creator'", c.Id, uid); err == nil {
		if n, _ := res.RowsAffected(); n == 1 {
			_, _ = s.db().Exec(ctx, "update archer_channels set members = greatest(members - 1, 0) where id = ?", c.Id)
		}
	}
	return s.channelUpdate(ctx, c, uid), nil
}

func (s *Service) inviteUsers(ctx context.Context, ic *mtproto.InputChannel, users []*mtproto.InputUser) (*mtproto.Updates, error) {
	s.channelsInit()
	uid := voipUser(ctx)
	c := s.loadChannel(ctx, inputChannelId(ic))
	if c == nil {
		return nil, mtproto.ErrChannelInvalid
	}
	m := s.loadMember(ctx, c.Id, uid)
	if m == nil {
		return nil, mtproto.ErrChatAdminRequired
	}
	for _, u := range users {
		if id := u.GetUserId(); id != 0 && s.addMember(ctx, c, id, uid) {
			s.syncPush(ctx, id, s.channelUpdate(ctx, c, id))
		}
	}
	return s.channelUpdate(ctx, c, uid), nil
}

func (s *Service) ChannelsInviteToChannelC9E33D54(ctx context.Context, in *mtproto.TLChannelsInviteToChannelC9E33D54) (*mtproto.Messages_InvitedUsers, error) {
	u, err := s.inviteUsers(ctx, in.GetChannel(), in.GetUsers())
	if err != nil {
		return nil, err
	}
	return mtproto.MakeTLMessagesInvitedUsers(&mtproto.Messages_InvitedUsers{Updates: u, MissingInvitees: []*mtproto.MissingInvitee{}}).To_Messages_InvitedUsers(), nil
}

func (s *Service) ChannelsInviteToChannel199F3A6C(ctx context.Context, in *mtproto.TLChannelsInviteToChannel199F3A6C) (*mtproto.Updates, error) {
	return s.inviteUsers(ctx, in.GetChannel(), in.GetUsers())
}

func (s *Service) channelAdmin(ctx context.Context, ic *mtproto.InputChannel) (*channelDO, int64, error) {
	s.channelsInit()
	uid := voipUser(ctx)
	c := s.loadChannel(ctx, inputChannelId(ic))
	if c == nil || c.Deleted {
		return nil, uid, mtproto.ErrChannelInvalid
	}
	if m := s.loadMember(ctx, c.Id, uid); m == nil || (m.Role != "creator" && m.Role != "admin") {
		return nil, uid, mtproto.ErrChatAdminRequired
	}
	return c, uid, nil
}

func (s *Service) ChannelsEditTitle(ctx context.Context, in *mtproto.TLChannelsEditTitle) (*mtproto.Updates, error) {
	c, uid, err := s.channelAdmin(ctx, in.GetChannel())
	if err != nil {
		return nil, err
	}
	title := strings.TrimSpace(in.GetTitle())
	if title == "" {
		return nil, mtproto.ErrChatTitleEmpty
	}
	_, _ = s.db().Exec(ctx, "update archer_channels set title = ? where id = ?", title, c.Id)
	c.Title = title
	return s.channelService(ctx, c, uid, mtproto.MakeTLMessageActionChatEditTitle(&mtproto.MessageAction{Title_STRING: title}).To_MessageAction())
}

func (s *Service) ChannelsEditPhoto(ctx context.Context, in *mtproto.TLChannelsEditPhoto) (*mtproto.Updates, error) {
	c, uid, err := s.channelAdmin(ctx, in.GetChannel())
	if err != nil {
		return nil, err
	}
	p := in.GetPhoto()
	if p.GetPredicateName() == mtproto.Predicate_inputChatPhotoEmpty {
		_, _ = s.db().Exec(ctx, "update archer_channels set photo = '' where id = ?", c.Id)
		c.Photo = ""
		return s.channelService(ctx, c, uid, mtproto.MakeTLMessageActionChatDeletePhoto(nil).To_MessageAction())
	}
	media, err := s.storyMedia(ctx, uploadOwner(ctx, uid), mtproto.MakeTLInputMediaUploadedPhoto(&mtproto.InputMedia{File: p.GetFile()}).To_InputMedia())
	if err != nil || media.GetPhoto_FLAGPHOTO() == nil {
		return nil, mtproto.ErrPhotoInvalid
	}
	raw, _ := json.Marshal(media.GetPhoto_FLAGPHOTO())
	_, _ = s.db().Exec(ctx, "update archer_channels set photo = ? where id = ?", string(raw), c.Id)
	c.Photo = string(raw)
	return s.channelService(ctx, c, uid, mtproto.MakeTLMessageActionChatEditPhoto(&mtproto.MessageAction{Photo: media.GetPhoto_FLAGPHOTO()}).To_MessageAction())
}

func (s *Service) ChannelsDeleteChannel(ctx context.Context, in *mtproto.TLChannelsDeleteChannel) (*mtproto.Updates, error) {
	s.channelsInit()
	uid := voipUser(ctx)
	c := s.loadChannel(ctx, inputChannelId(in.GetChannel()))
	if c == nil || c.Creator != uid {
		return nil, mtproto.ErrChatAdminRequired
	}
	_, _ = s.db().Exec(ctx, "update archer_channels set deleted = 1 where id = ?", c.Id)
	c.Deleted = true
	for _, m := range s.channelMembers(ctx, c.Id) {
		if m != uid {
			s.syncPush(ctx, m, s.channelUpdate(ctx, c, m))
		}
	}
	_, _ = s.db().Exec(ctx, "delete from archer_channel_members where channel_id = ?", c.Id)
	return s.channelUpdate(ctx, c, uid), nil
}

func (s *Service) ChannelsReadHistory(ctx context.Context, in *mtproto.TLChannelsReadHistory) (*mtproto.Bool, error) {
	s.channelsInit()
	uid := voipUser(ctx)
	_, _ = s.db().Exec(ctx, "update archer_channel_members set read_max = greatest(read_max, ?) where channel_id = ? and user_id = ?", in.GetMaxId(), inputChannelId(in.GetChannel()), uid)
	return mtproto.BoolTrue, nil
}

func (s *Service) ChannelsReadMessageContents(ctx context.Context, in *mtproto.TLChannelsReadMessageContents) (*mtproto.Bool, error) {
	return mtproto.BoolTrue, nil
}

func (s *Service) ChannelsGetMessages(ctx context.Context, in *mtproto.TLChannelsGetMessages) (*mtproto.Messages_Messages, error) {
	s.channelsInit()
	uid := voipUser(ctx)
	chId := inputChannelId(in.GetChannel())
	c := s.loadChannel(ctx, chId)
	if c == nil {
		return nil, mtproto.ErrChannelInvalid
	}
	ids := []string{}
	for _, im := range in.GetId_VECTORINPUTMESSAGE() {
		ids = append(ids, fmt.Sprint(im.GetId()))
	}
	msgs, users := []*mtproto.Message{}, []int64{}
	if len(ids) > 0 {
		msgs, users = s.channelMessages(ctx, chId, uid, "id in ("+strings.Join(ids, ",")+")")
	}
	return mtproto.MakeTLMessagesChannelMessages(&mtproto.Messages_Messages{Pts: c.Pts, Count: int32(len(msgs)), Messages: msgs, Chats: []*mtproto.Chat{s.channelChat(ctx, c, uid)}, Users: s.storyUsers(ctx, uid, users...)}).To_Messages_Messages(), nil
}

func (s *Service) ChannelsDeleteMessages(ctx context.Context, in *mtproto.TLChannelsDeleteMessages) (*mtproto.Messages_AffectedMessages, error) {
	s.channelsInit()
	uid := voipUser(ctx)
	chId := inputChannelId(in.GetChannel())
	c := s.loadChannel(ctx, chId)
	if c == nil {
		return nil, mtproto.ErrChannelInvalid
	}
	m := s.loadMember(ctx, chId, uid)
	admin := m != nil && (m.Role == "creator" || m.Role == "admin")
	done := []int32{}
	for _, id := range in.GetId() {
		q := "update archer_channel_msgs set deleted = 1 where channel_id = ? and id = ? and deleted = 0"
		args := []interface{}{chId, id}
		if !admin {
			q += " and from_id = ?"
			args = append(args, uid)
		}
		if res, err := s.db().Exec(ctx, q, args...); err == nil {
			if n, _ := res.RowsAffected(); n == 1 {
				done = append(done, id)
			}
		}
	}
	if len(done) == 0 {
		return mtproto.MakeTLMessagesAffectedMessages(&mtproto.Messages_AffectedMessages{Pts: c.Pts, PtsCount: 0}).To_Messages_AffectedMessages(), nil
	}
	lk := channelLock(chId)
	lk.Lock()
	pts := s.channelEvent(ctx, chId, "delete", done)
	lk.Unlock()
	go s.pushChannelUpdates(context.Background(), c, uid, nil, func(viewer int64) *mtproto.Update {
		return mtproto.MakeTLUpdateDeleteChannelMessages(&mtproto.Update{ChannelId: chId, Messages: done, Pts_INT32: pts, PtsCount: int32(len(done))}).To_Update()
	})
	return mtproto.MakeTLMessagesAffectedMessages(&mtproto.Messages_AffectedMessages{Pts: pts, PtsCount: int32(len(done))}).To_Messages_AffectedMessages(), nil
}

func (s *Service) ChannelsExportMessageLink(ctx context.Context, in *mtproto.TLChannelsExportMessageLink) (*mtproto.ExportedMessageLink, error) {
	c := s.loadChannel(ctx, inputChannelId(in.GetChannel()))
	if c == nil {
		return nil, mtproto.ErrChannelInvalid
	}
	link := fmt.Sprintf("https://archergram.com/c/%d/%d", c.Id, in.GetId())
	if c.Username != "" {
		link = fmt.Sprintf("https://archergram.com/%s/%d", c.Username, in.GetId())
	}
	return mtproto.MakeTLExportedMessageLink(&mtproto.ExportedMessageLink{Link: link, Html: ""}).To_ExportedMessageLink(), nil
}

func (s *Service) ChannelsToggleSignatures(ctx context.Context, in *mtproto.TLChannelsToggleSignatures) (*mtproto.Updates, error) {
	c, uid, err := s.channelAdmin(ctx, in.GetChannel())
	if err != nil {
		return nil, err
	}
	on := in.GetSignaturesEnabled()
	_, _ = s.db().Exec(ctx, "update archer_channels set signatures = ? where id = ?", on, c.Id)
	c.Signatures = on
	return s.channelUpdate(ctx, c, uid), nil
}

func (s *Service) ChannelsGetAdminedPublicChannels(ctx context.Context, in *mtproto.TLChannelsGetAdminedPublicChannels) (*mtproto.Messages_Chats, error) {
	s.channelsInit()
	uid := voipUser(ctx)
	var list []*channelDO
	_ = s.db().QueryRowsPartial(ctx, &list, "select "+channelCols+" from archer_channels where creator = ? and username <> '' and deleted = 0", uid)
	chats := []*mtproto.Chat{}
	for _, c := range list {
		chats = append(chats, s.channelChat(ctx, c, uid))
	}
	return mtproto.MakeTLMessagesChats(&mtproto.Messages_Chats{Chats: chats}).To_Messages_Chats(), nil
}

func (s *Service) ChannelsEditAdmin(ctx context.Context, in *mtproto.TLChannelsEditAdmin) (*mtproto.Updates, error) {
	c, uid, err := s.channelAdmin(ctx, in.GetChannel())
	if err != nil {
		return nil, err
	}
	target := in.GetUserId().GetUserId()
	role := "admin"
	r := in.GetAdminRights()
	if r == nil || (!r.GetPostMessages() && !r.GetChangeInfo() && !r.GetEditMessages() && !r.GetDeleteMessages() && !r.GetInviteUsers() && !r.GetBanUsers() && !r.GetPinMessages() && !r.GetAddAdmins() && !r.GetOther()) {
		role = "member"
	}
	if s.loadMember(ctx, c.Id, target) == nil {
		s.addMember(ctx, c, target, uid)
	}
	_, _ = s.db().Exec(ctx, "update archer_channel_members set role = ?, inviter = ? where channel_id = ? and user_id = ? and role <> 'creator'", role, uid, c.Id, target)
	s.syncPush(ctx, target, s.channelUpdate(ctx, c, target))
	return s.channelUpdate(ctx, c, uid), nil
}

func (s *Service) ChannelsEditBanned(ctx context.Context, in *mtproto.TLChannelsEditBanned) (*mtproto.Updates, error) {
	c, uid, err := s.channelAdmin(ctx, in.GetChannel())
	if err != nil {
		return nil, err
	}
	target := storyPeer(in.GetParticipant(), uid)
	if in.GetBannedRights().GetViewMessages() {
		if res, err := s.db().Exec(ctx, "delete from archer_channel_members where channel_id = ? and user_id = ? and role <> 'creator'", c.Id, target); err == nil {
			if n, _ := res.RowsAffected(); n == 1 {
				_, _ = s.db().Exec(ctx, "update archer_channels set members = greatest(members - 1, 0) where id = ?", c.Id)
				s.syncPush(ctx, target, s.channelUpdate(ctx, c, target))
			}
		}
	}
	return s.channelUpdate(ctx, c, uid), nil
}

func (s *Service) ChannelsGetInactiveChannels(ctx context.Context, in *mtproto.TLChannelsGetInactiveChannels) (*mtproto.Messages_InactiveChats, error) {
	return mtproto.MakeTLMessagesInactiveChats(&mtproto.Messages_InactiveChats{Dates: []int32{}, Chats: []*mtproto.Chat{}, Users: []*mtproto.User{}}).To_Messages_InactiveChats(), nil
}

func (s *Service) ChannelsGetGroupsForDiscussion(ctx context.Context, in *mtproto.TLChannelsGetGroupsForDiscussion) (*mtproto.Messages_Chats, error) {
	return mtproto.MakeTLMessagesChats(&mtproto.Messages_Chats{Chats: []*mtproto.Chat{}}).To_Messages_Chats(), nil
}

// syncPush - updates to all devices of a user
func (s *Service) syncPush(ctx context.Context, uid int64, upd *mtproto.Updates) {
	if s.svcCtx.Dao.SyncClient == nil || uid == 0 {
		return
	}
	if _, err := s.svcCtx.Dao.SyncClient.SyncPushUpdates(ctx, &syncpb.TLSyncPushUpdates{UserId: uid, Updates: upd}); err != nil {
		logx.WithContext(ctx).Errorf("channel push to %d: %v", uid, err)
	}
}

// ---------------------------------------------------------------- usernames

func validUsername(u string) bool {
	if len(u) < 5 || len(u) > 32 || (u[0] >= '0' && u[0] <= '9') || u[0] == '_' {
		return false
	}
	for _, r := range u {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_') {
			return false
		}
	}
	return true
}

func (s *Service) channelUsernameFree(ctx context.Context, uid, chId int64, u string) (bool, error) {
	if !validUsername(u) {
		return false, mtproto.ErrUsernameInvalid
	}
	if apphook.UsernameTaken != nil && apphook.UsernameTaken(ctx, u, -1) {
		return false, nil
	}
	var r struct {
		T int32 `db:"peer_type"`
		P int64 `db:"peer_id"`
	}
	_ = s.db().QueryRowPartial(ctx, &r, "select peer_type, peer_id from username where username = ? limit 1", u)
	return r.P == 0 || (r.T == mtproto.PEER_CHANNEL && r.P == chId), nil
}

func (s *Service) channelCheckUsername(ctx context.Context, uid, chId int64, u string) (bool, error) {
	s.channelsInit()
	return s.channelUsernameFree(ctx, uid, chId, u)
}

func (s *Service) channelUpdateUsername(ctx context.Context, uid, chId int64, u string) (bool, error) {
	s.channelsInit()
	c := s.loadChannel(ctx, chId)
	if c == nil || c.Deleted {
		return false, mtproto.ErrChannelInvalid
	}
	if m := s.loadMember(ctx, chId, uid); m == nil || (m.Role != "creator" && m.Role != "admin") {
		return false, mtproto.ErrChatAdminRequired
	}
	if u != "" {
		ok, err := s.channelUsernameFree(ctx, uid, chId, u)
		if err != nil {
			return false, err
		}
		if !ok {
			return false, mtproto.ErrUsernameOccupied
		}
	} else if c.Username == "" {
		return false, mtproto.ErrUsernameNotModified
	}
	_, _ = s.db().Exec(ctx, "delete from username where peer_type = ? and peer_id = ?", mtproto.PEER_CHANNEL, chId)
	if u != "" {
		if _, err := s.db().Exec(ctx, "insert into username(username, peer_type, peer_id, editable, active, order2) values (?, ?, ?, 1, 1, 0)", u, mtproto.PEER_CHANNEL, chId); err != nil {
			return false, mtproto.ErrUsernameOccupied
		}
	}
	_, _ = s.db().Exec(ctx, "update archer_channels set username = ? where id = ?", u, chId)
	c.Username = u
	go func() {
		bg := context.Background()
		for _, m := range s.channelMembers(bg, chId) {
			s.syncPush(bg, m, s.channelUpdate(bg, c, m))
		}
	}()
	return true, nil
}

func (s *Service) channelChats(ctx context.Context, uid int64, ids ...int64) []*mtproto.Chat {
	s.channelsInit()
	out := []*mtproto.Chat{}
	for _, id := range ids {
		if c := s.loadChannel(ctx, id); c != nil {
			out = append(out, s.channelChat(ctx, c, uid))
		}
	}
	return out
}

// ---------------------------------------------------------------- search (media tabs, pinned, text)

func (s *Service) channelSearch(ctx context.Context, in *mtproto.TLMessagesSearch) (*mtproto.Messages_Messages, error) {
	s.channelsInit()
	uid := voipUser(ctx)
	chId := in.GetPeer().GetChannelId()
	c := s.loadChannel(ctx, chId)
	if c == nil {
		return nil, mtproto.ErrChannelInvalid
	}
	where := "action_free"
	args := []interface{}{}
	like := func(v string) string { args = append(args, "%"+v+"%"); return "data like ?" }
	switch in.GetFilter().GetPredicateName() {
	case mtproto.Predicate_inputMessagesFilterPhotos:
		where = like(`"messageMediaPhoto"`)
	case mtproto.Predicate_inputMessagesFilterVideo:
		where = like(`"documentAttributeVideo"`)
	case mtproto.Predicate_inputMessagesFilterPhotoVideo:
		where = "(" + like(`"messageMediaPhoto"`) + " or " + like(`"documentAttributeVideo"`) + ")"
	case mtproto.Predicate_inputMessagesFilterDocument:
		where = like(`"messageMediaDocument"`) + " and not " + like(`"documentAttributeVideo"`) + " and not " + like(`"documentAttributeAudio"`) + " and not " + like(`"documentAttributeSticker"`)
	case mtproto.Predicate_inputMessagesFilterMusic:
		where = like(`"documentAttributeAudio"`) + " and not " + like(`"voice":true`)
	case mtproto.Predicate_inputMessagesFilterVoice, mtproto.Predicate_inputMessagesFilterRoundVoice, mtproto.Predicate_inputMessagesFilterRoundVideo:
		where = like(`"voice":true`)
	case mtproto.Predicate_inputMessagesFilterGif:
		where = like(`"documentAttributeAnimated"`)
	case mtproto.Predicate_inputMessagesFilterUrl:
		where = "(" + like(`messageEntityUrl`) + " or " + like(`messageEntityTextUrl`) + ")"
	case mtproto.Predicate_inputMessagesFilterPinned:
		where = like(`"pinned":true`)
	case mtproto.Predicate_inputMessagesFilterEmpty, "":
		if strings.TrimSpace(in.GetQ()) == "" {
			where = "1"
		} else {
			where = "1"
		}
	default:
		where = "0"
	}
	if where == "action_free" {
		where = "1"
	}
	if q := strings.TrimSpace(in.GetQ()); q != "" {
		where += " and " + like(q)
	}
	where = "data not like '%\"action\":%' and " + where
	var cnt struct {
		N int32 `db:"n"`
	}
	_ = s.db().QueryRowPartial(ctx, &cnt, "select count(*) n from archer_channel_msgs where channel_id = ? and deleted = 0 and "+where, append([]interface{}{chId}, args...)...)
	limit := in.GetLimit()
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	page := where
	pargs := append([]interface{}{}, args...)
	if off := in.GetOffsetId(); off > 0 {
		page += " and id < ?"
		pargs = append(pargs, off)
	}
	page += " order by id desc limit ?"
	pargs = append(pargs, limit)
	msgs, users := s.channelMessages(ctx, chId, uid, page, pargs...)
	return mtproto.MakeTLMessagesChannelMessages(&mtproto.Messages_Messages{
		Pts: c.Pts, Count: cnt.N, Messages: msgs, Chats: []*mtproto.Chat{s.channelChat(ctx, c, uid)}, Users: s.storyUsers(ctx, uid, users...),
	}).To_Messages_Messages(), nil
}

// ---------------------------------------------------------------- forwarding, about

// channelMessagesById - posts of a channel as message boxes for messages.forwardMessages
func (s *Service) channelMessagesById(ctx context.Context, uid, chId int64, ids []int32) ([]*mtproto.MessageBox, error) {
	s.channelsInit()
	c := s.loadChannel(ctx, chId)
	if c == nil || c.Deleted {
		return nil, mtproto.ErrChannelInvalid
	}
	if len(ids) == 0 {
		return []*mtproto.MessageBox{}, nil
	}
	in := make([]string, 0, len(ids))
	for _, id := range ids {
		in = append(in, fmt.Sprint(id))
	}
	var rows []*chanMsgRow
	_ = s.db().QueryRowsPartial(ctx, &rows, "select id, from_id, data, views from archer_channel_msgs where channel_id = ? and deleted = 0 and id in ("+strings.Join(in, ",")+") order by id desc", chId)
	out := []*mtproto.MessageBox{}
	for _, r := range rows {
		m := s.channelMessage(r, uid)
		if m == nil || m.Action != nil {
			continue
		}
		if c.Broadcast && m.Views == nil {
			m.Views = wrapperspb.Int32(r.Views)
		}
		out = append(out, &mtproto.MessageBox{UserId: uid, MessageId: r.Id, SenderUserId: r.From, PeerType: mtproto.PEER_CHANNEL, PeerId: chId, Message: m})
	}
	return out, nil
}

// channelPostForwarded - forwarded messages become posts of the channel
func (s *Service) channelPostForwarded(ctx context.Context, uid, chId int64, msgs []*mtproto.Message, rids []int64) (*mtproto.Updates, error) {
	s.channelsInit()
	all := &mtproto.Updates{Updates: []*mtproto.Update{}, Users: []*mtproto.User{}, Chats: []*mtproto.Chat{}}
	for i, m := range msgs {
		post := &mtproto.Message{Message: m.GetMessage(), Entities: m.GetEntities(), Media: m.GetMedia(), FwdFrom: m.GetFwdFrom(), GroupedId: m.GetGroupedId(), Silent: m.GetSilent()}
		var rid int64
		if i < len(rids) {
			rid = rids[i]
		}
		u, err := s.channelPost(ctx, chId, uid, post, rid)
		if err != nil {
			return nil, err
		}
		all.Updates = append(all.Updates, u.GetUpdates()...)
		if len(all.Users) == 0 {
			all.Users, all.Chats = u.GetUsers(), u.GetChats()
		}
		all.Date = u.GetDate()
	}
	return mtproto.MakeTLUpdates(all).To_Updates(), nil
}

func (s *Service) channelEditAbout(ctx context.Context, uid, chId int64, about string) (bool, error) {
	s.channelsInit()
	c := s.loadChannel(ctx, chId)
	if c == nil || c.Deleted {
		return false, mtproto.ErrChannelInvalid
	}
	if m := s.loadMember(ctx, chId, uid); m == nil || (m.Role != "creator" && m.Role != "admin") {
		return false, mtproto.ErrChatAdminRequired
	}
	if len([]rune(about)) > 255 {
		return false, mtproto.ErrChatAboutTooLong
	}
	_, _ = s.db().Exec(ctx, "update archer_channels set about = ? where id = ?", about, chId)
	return true, nil
}
