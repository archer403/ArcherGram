package service

// Stories (mtproto.RPCStories) for user profiles, like Telegram: photo / video stories that live 6-48 hours,
// privacy (everybody / contacts / close friends / selected users, minus excluded users), the stories bar of
// contacts (stories.getAllStories), read marks, views and reactions, pinning to the profile, archive, deletion.
// New stories are pushed (updateStory) to the people who can see them.

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/proto/mtproto/rpc/metadata"
	mediapb "github.com/teamgram/teamgram-server/app/service/media/media"
	userpb "github.com/teamgram/teamgram-server/app/service/biz/user/user"
	"github.com/zeromicro/go-zero/core/logx"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

type storyDO struct {
	OwnerId    int64  `db:"owner_id"`
	Id         int32  `db:"id"`
	Date       int32  `db:"date"`
	Expire     int32  `db:"expire"`
	Pinned     bool   `db:"pinned"`
	Privacy    string `db:"privacy"` // public, contacts, close, selected
	Allow      string `db:"allow_ids"`
	Deny       string `db:"deny_ids"`
	Caption    string `db:"caption"`
	Entities   string `db:"entities"`
	Media      string `db:"media"`
	Areas      string `db:"areas"`
	Noforwards bool   `db:"noforwards"`
	Edited     bool   `db:"edited"`
	Deleted    bool   `db:"deleted"`
}

const storyCols = "owner_id, id, date, expire, pinned, privacy, allow_ids, deny_ids, caption, entities, media, areas, noforwards, edited, deleted"

var storiesOnce sync.Once

func (s *Service) storiesInit() {
	storiesOnce.Do(func() {
		ctx := context.Background()
		_, _ = s.db().Exec(ctx, `create table if not exists archer_stories(owner_id bigint not null, id int not null, date int not null, expire int not null,
			pinned tinyint not null default 0, privacy varchar(16) not null default 'contacts', allow_ids text not null, deny_ids text not null,
			caption text not null, entities mediumtext not null, media mediumtext not null, areas mediumtext not null,
			noforwards tinyint not null default 0, edited tinyint not null default 0, deleted tinyint not null default 0,
			primary key(owner_id, id), key(expire)) default charset=utf8mb4`)
		_, _ = s.db().Exec(ctx, `create table if not exists archer_story_views(owner_id bigint not null, story_id int not null, viewer_id bigint not null,
			date int not null, reaction varchar(128) not null default '', primary key(owner_id, story_id, viewer_id))`)
		_, _ = s.db().Exec(ctx, `create table if not exists archer_story_reads(viewer_id bigint not null, owner_id bigint not null, max_id int not null, primary key(viewer_id, owner_id))`)
		mtproto.ArcherStoriesMaxId = s.storiesMaxIdCached
		go func() {
			for {
				s.refreshStoriesMax(context.Background())
				time.Sleep(30 * time.Second)
			}
		}()
	})
}

// ---------------------------------------------------------------- the max active story id of users (avatar ring)

var storiesMax = struct {
	sync.RWMutex
	m map[int64]int32
}{m: map[int64]int32{}}

func (s *Service) refreshStoriesMax(ctx context.Context) {
	var rows []struct {
		Owner int64 `db:"owner_id"`
		Max   int32 `db:"m"`
	}
	if err := s.db().QueryRowsPartial(ctx, &rows, "select owner_id, max(id) m from archer_stories where deleted = 0 and expire > ? group by owner_id", time.Now().Unix()); err != nil {
		return
	}
	m := make(map[int64]int32, len(rows))
	for _, r := range rows {
		m[r.Owner] = r.Max
	}
	storiesMax.Lock()
	storiesMax.m = m
	storiesMax.Unlock()
}

func (s *Service) storiesMaxIdCached(uid int64) int32 {
	storiesMax.RLock()
	defer storiesMax.RUnlock()
	return storiesMax.m[uid]
}

// ---------------------------------------------------------------- privacy

func idList(s string) []int64 {
	out := []int64{}
	for _, p := range strings.Split(s, ",") {
		if v, err := strconv.ParseInt(strings.TrimSpace(p), 10, 64); err == nil && v != 0 {
			out = append(out, v)
		}
	}
	return out
}

func joinIds(ids []int64) string {
	ss := make([]string, 0, len(ids))
	for _, v := range ids {
		ss = append(ss, strconv.FormatInt(v, 10))
	}
	return strings.Join(ss, ",")
}

func hasId(ids []int64, v int64) bool {
	for _, x := range ids {
		if x == v {
			return true
		}
	}
	return false
}

func privacyFromInput(rules []*mtproto.InputPrivacyRule) (kind string, allow, deny []int64) {
	kind = ""
	for _, r := range rules {
		switch r.GetPredicateName() {
		case mtproto.Predicate_inputPrivacyValueAllowAll:
			kind = "public"
		case mtproto.Predicate_inputPrivacyValueAllowContacts:
			if kind == "" {
				kind = "contacts"
			}
		case mtproto.Predicate_inputPrivacyValueAllowCloseFriends:
			if kind == "" {
				kind = "close"
			}
		case mtproto.Predicate_inputPrivacyValueAllowUsers:
			for _, u := range r.GetUsers() {
				allow = append(allow, u.GetUserId())
			}
		case mtproto.Predicate_inputPrivacyValueDisallowUsers:
			for _, u := range r.GetUsers() {
				deny = append(deny, u.GetUserId())
			}
		}
	}
	if kind == "" {
		if len(allow) > 0 {
			kind = "selected"
		} else {
			kind = "contacts"
		}
	}
	return
}

func privacyRules(st *storyDO) []*mtproto.PrivacyRule {
	rules := []*mtproto.PrivacyRule{}
	switch st.Privacy {
	case "public":
		rules = append(rules, mtproto.MakeTLPrivacyValueAllowAll(nil).To_PrivacyRule())
	case "close":
		rules = append(rules, mtproto.MakeTLPrivacyValueAllowCloseFriends(nil).To_PrivacyRule())
	case "selected":
		rules = append(rules, mtproto.MakeTLPrivacyValueAllowUsers(&mtproto.PrivacyRule{Users: idList(st.Allow)}).To_PrivacyRule())
	default:
		rules = append(rules, mtproto.MakeTLPrivacyValueAllowContacts(nil).To_PrivacyRule())
	}
	if d := idList(st.Deny); len(d) > 0 {
		rules = append(rules, mtproto.MakeTLPrivacyValueDisallowUsers(&mtproto.PrivacyRule{Users: d}).To_PrivacyRule())
	}
	return rules
}

// contactOf - owner has viewer in contacts (closeOnly: as a close friend)
func (s *Service) contactOf(ctx context.Context, owner, viewer int64, closeOnly bool) bool {
	var r struct {
		Id int64 `db:"id"`
	}
	q := "select id from user_contacts where owner_user_id = ? and contact_user_id = ? and is_deleted = 0"
	if closeOnly {
		q += " and close_friend = 1"
	}
	return s.db().QueryRowPartial(ctx, &r, q+" limit 1", owner, viewer) == nil && r.Id != 0
}

func (s *Service) canSeeStory(ctx context.Context, st *storyDO, viewer int64) bool {
	if st.OwnerId == viewer {
		return true
	}
	if st.Deleted || hasId(idList(st.Deny), viewer) {
		return false
	}
	switch st.Privacy {
	case "public":
		return true
	case "close":
		return s.contactOf(ctx, st.OwnerId, viewer, true)
	case "selected":
		return hasId(idList(st.Allow), viewer)
	default:
		return s.contactOf(ctx, st.OwnerId, viewer, false)
	}
}

// ---------------------------------------------------------------- story items

func (s *Service) storyViews(ctx context.Context, st *storyDO) *mtproto.StoryViews {
	var rows []struct {
		Viewer   int64  `db:"viewer_id"`
		Reaction string `db:"reaction"`
	}
	_ = s.db().QueryRowsPartial(ctx, &rows, "select viewer_id, reaction from archer_story_views where owner_id = ? and story_id = ? order by date desc limit 1000", st.OwnerId, st.Id)
	recent := []int64{}
	reactions := map[string]int32{}
	var rc int32
	for _, r := range rows {
		if len(recent) < 3 {
			recent = append(recent, r.Viewer)
		}
		if r.Reaction != "" {
			reactions[r.Reaction]++
			rc++
		}
	}
	v := &mtproto.StoryViews{HasViewers: len(rows) > 0, ViewsCount: int32(len(rows)), RecentViewers: recent}
	if rc > 0 {
		v.ReactionsCount_FLAGINT32 = wrapperspb.Int32(rc)
		v.ReactionsCount_INT32 = rc
		for e, n := range reactions {
			v.Reactions = append(v.Reactions, mtproto.MakeTLReactionCount(&mtproto.ReactionCount{
				Reaction_REACTION: mtproto.MakeTLReactionEmoji(&mtproto.Reaction{Emoticon: e}).To_Reaction(), Count: n,
			}).To_ReactionCount())
		}
	}
	return mtproto.MakeTLStoryViews(v).To_StoryViews()
}

func (s *Service) storyItem(ctx context.Context, st *storyDO, viewer int64) *mtproto.StoryItem {
	if st.Deleted {
		return mtproto.MakeTLStoryItemDeleted(&mtproto.StoryItem{Id: st.Id}).To_StoryItem()
	}
	it := &mtproto.StoryItem{
		Id: st.Id, Date: st.Date, ExpireDate: st.Expire, Pinned: st.Pinned, Noforwards: st.Noforwards, Edited: st.Edited,
		Out: viewer == st.OwnerId, Public: st.Privacy == "public", CloseFriends: st.Privacy == "close",
		Contacts: st.Privacy == "contacts", SelectedContacts: st.Privacy == "selected", Entities: []*mtproto.MessageEntity{},
	}
	if st.Caption != "" {
		it.Caption = wrapperspb.String(st.Caption)
		_ = json.Unmarshal([]byte(st.Entities), &it.Entities)
	}
	md := &mtproto.MessageMedia{}
	if json.Unmarshal([]byte(st.Media), md) == nil {
		it.Media = md
	}
	if st.Areas != "" {
		_ = json.Unmarshal([]byte(st.Areas), &it.MediaAreas)
	}
	if viewer == st.OwnerId {
		it.Privacy = privacyRules(st)
		it.Views = s.storyViews(ctx, st)
	} else {
		var r struct {
			Reaction string `db:"reaction"`
		}
		if s.db().QueryRowPartial(ctx, &r, "select reaction from archer_story_views where owner_id = ? and story_id = ? and viewer_id = ? limit 1", st.OwnerId, st.Id, viewer) == nil && r.Reaction != "" {
			it.SentReaction = mtproto.MakeTLReactionEmoji(&mtproto.Reaction{Emoticon: r.Reaction}).To_Reaction()
		}
	}
	return mtproto.MakeTLStoryItem(it).To_StoryItem()
}

func (s *Service) loadStories(ctx context.Context, where string, args ...interface{}) []*storyDO {
	var list []*storyDO
	_ = s.db().QueryRowsPartial(ctx, &list, "select "+storyCols+" from archer_stories where "+where, args...)
	return list
}

func (s *Service) storyUsers(ctx context.Context, viewer int64, ids ...int64) []*mtproto.User {
	if len(ids) == 0 {
		return []*mtproto.User{}
	}
	users, err := s.svcCtx.Dao.UserClient.UserGetMutableUsers(ctx, &userpb.TLUserGetMutableUsers{Id: append(ids, viewer), To: []int64{viewer}})
	if err != nil {
		return []*mtproto.User{}
	}
	return users.GetUserListByIdList(viewer, ids...)
}

// storyPeer - the user of an InputPeer (self, user)
func storyPeer(p *mtproto.InputPeer, self int64) int64 {
	switch p.GetPredicateName() {
	case mtproto.Predicate_inputPeerSelf:
		return self
	case mtproto.Predicate_inputPeerUser, mtproto.Predicate_inputPeerUserFromMessage:
		return p.GetUserId()
	}
	return 0
}

func (s *Service) maxRead(ctx context.Context, viewer, owner int64) int32 {
	var r struct {
		Max int32 `db:"max_id"`
	}
	_ = s.db().QueryRowPartial(ctx, &r, "select max_id from archer_story_reads where viewer_id = ? and owner_id = ? limit 1", viewer, owner)
	return r.Max
}

func (s *Service) peerStories(ctx context.Context, viewer, owner int64) *mtproto.PeerStories {
	items := []*mtproto.StoryItem{}
	for _, st := range s.loadStories(ctx, "owner_id = ? and deleted = 0 and expire > ? order by id", owner, time.Now().Unix()) {
		if s.canSeeStory(ctx, st, viewer) {
			items = append(items, s.storyItem(ctx, st, viewer))
		}
	}
	ps := &mtproto.PeerStories{Peer: mtproto.MakePeerUser(owner), Stories: items}
	if mr := s.maxRead(ctx, viewer, owner); mr > 0 {
		ps.MaxReadId = wrapperspb.Int32(mr)
	}
	return mtproto.MakeTLPeerStories(ps).To_PeerStories()
}

func (s *Service) storiesResult(ctx context.Context, viewer, owner int64, list []*storyDO, count int32) *mtproto.Stories_Stories {
	items := []*mtproto.StoryItem{}
	for _, st := range list {
		if s.canSeeStory(ctx, st, viewer) {
			items = append(items, s.storyItem(ctx, st, viewer))
		}
	}
	if count == 0 {
		count = int32(len(items))
	}
	return mtproto.MakeTLStoriesStories(&mtproto.Stories_Stories{Count: count, Stories: items, PinnedToTop: []int32{}, Chats: []*mtproto.Chat{}, Users: s.storyUsers(ctx, viewer, owner)}).To_Stories_Stories()
}

// the media of a new story: uploaded photo / video, or an existing one
func (s *Service) storyMedia(ctx context.Context, uid int64, media *mtproto.InputMedia) (*mtproto.MessageMedia, error) {
	mc := s.svcCtx.Dao.MediaClient
	if mc == nil {
		return nil, mtproto.ErrMediaInvalid
	}
	switch media.GetPredicateName() {
	case mtproto.Predicate_inputMediaUploadedPhoto:
		photo, err := mc.MediaUploadPhotoFile(ctx, &mediapb.TLMediaUploadPhotoFile{OwnerId: uid, File: media.GetFile()})
		if err != nil {
			return nil, err
		}
		return mtproto.MakeTLMessageMediaPhoto(&mtproto.MessageMedia{Photo_FLAGPHOTO: photo}).To_MessageMedia(), nil
	case mtproto.Predicate_inputMediaUploadedDocument:
		return mc.MediaUploadedDocumentMedia(ctx, &mediapb.TLMediaUploadedDocumentMedia{OwnerId: uid, Media: media})
	case mtproto.Predicate_inputMediaPhoto:
		id := media.To_InputMediaPhoto().GetId_INPUTPHOTO()
		sizes, err := mc.MediaGetPhotoSizeList(ctx, &mediapb.TLMediaGetPhotoSizeList{SizeId: id.GetId()})
		if err != nil {
			return nil, err
		}
		photo := mtproto.MakeTLPhoto(&mtproto.Photo{Id: id.GetId(), AccessHash: id.GetAccessHash(), FileReference: []byte{}, Date: int32(time.Now().Unix()), Sizes: sizes.Sizes, DcId: sizes.DcId}).To_Photo()
		return mtproto.MakeTLMessageMediaPhoto(&mtproto.MessageMedia{Photo_FLAGPHOTO: photo}).To_MessageMedia(), nil
	case mtproto.Predicate_inputMediaDocument:
		doc, err := mc.MediaGetDocument(ctx, &mediapb.TLMediaGetDocument{Id: media.To_InputMediaDocument().GetId_INPUTDOCUMENT().GetId()})
		if err != nil {
			return nil, err
		}
		return mtproto.MakeTLMessageMediaDocument(&mtproto.MessageMedia{Document: doc}).To_MessageMedia(), nil
	}
	return nil, mtproto.ErrMediaInvalid
}

// pushStory - updateStory to the people who see the owner's stories (contacts) and the owner's other devices
func (s *Service) pushStory(ctx context.Context, st *storyDO) {
	var rows []struct {
		Owner int64 `db:"owner_user_id"`
	}
	_ = s.db().QueryRowsPartial(ctx, &rows, "select owner_user_id from user_contacts where contact_user_id = ? and is_deleted = 0 limit 5000", st.OwnerId)
	viewers := []int64{st.OwnerId}
	for _, r := range rows {
		viewers = append(viewers, r.Owner)
	}
	for _, v := range viewers {
		if !st.Deleted && !s.canSeeStory(ctx, st, v) {
			continue
		}
		upd := mtproto.MakeTLUpdateStory(&mtproto.Update{Peer_PEER: mtproto.MakePeerUser(st.OwnerId), Story: s.storyItem(ctx, st, v)}).To_Update()
		s.voipPush(ctx, v, s.storyUsers(ctx, v, st.OwnerId), upd)
	}
}

// ---------------------------------------------------------------- RPCs

func (s *Service) StoriesCanSendStory30EB63F0(ctx context.Context, in *mtproto.TLStoriesCanSendStory30EB63F0) (*mtproto.Stories_CanSendStoryCount, error) {
	return mtproto.MakeTLStoriesCanSendStoryCount(&mtproto.Stories_CanSendStoryCount{CountRemains: 100}).To_Stories_CanSendStoryCount(), nil
}

func (s *Service) StoriesCanSendStoryC7DFDFDD(ctx context.Context, in *mtproto.TLStoriesCanSendStoryC7DFDFDD) (*mtproto.Bool, error) {
	return mtproto.BoolTrue, nil
}

func (s *Service) StoriesCanSendStoryB100D45D(ctx context.Context, in *mtproto.TLStoriesCanSendStoryB100D45D) (*mtproto.Bool, error) {
	return mtproto.BoolTrue, nil
}

func (s *Service) StoriesSendStory(ctx context.Context, in *mtproto.TLStoriesSendStory) (*mtproto.Updates, error) {
	s.storiesInit()
	uid := voipUser(ctx)
	if uid == 0 || storyPeer(in.GetPeer(), uid) != uid {
		return nil, mtproto.ErrPeerIdInvalid
	}
	media, err := s.storyMedia(ctx, uploadOwner(ctx, uid), in.GetMedia())
	if err != nil {
		logx.WithContext(ctx).Errorf("stories.sendStory media: %v", err)
		return nil, mtproto.ErrMediaInvalid
	}
	period := int32(86400)
	if p := in.GetPeriod(); p != nil && p.Value > 0 {
		period = p.Value
		if period > 48*3600 {
			period = 48 * 3600
		}
		if period < 3600 {
			period = 3600
		}
	}
	kind, allow, deny := privacyFromInput(in.GetPrivacyRules())
	mediaJSON, _ := json.Marshal(media)
	entJSON, _ := json.Marshal(in.GetEntities())
	areasJSON, _ := json.Marshal(in.GetMediaAreas())
	now := int32(time.Now().Unix())
	var next struct {
		Id int32 `db:"n"`
	}
	_ = s.db().QueryRowPartial(ctx, &next, "select coalesce(max(id), 0) + 1 n from archer_stories where owner_id = ?", uid)
	st := &storyDO{OwnerId: uid, Id: next.Id, Date: now, Expire: now + period, Pinned: in.GetPinned(), Privacy: kind, Allow: joinIds(allow), Deny: joinIds(deny),
		Caption: in.GetCaption().GetValue(), Entities: string(entJSON), Media: string(mediaJSON), Areas: string(areasJSON), Noforwards: in.GetNoforwards()}
	if _, err = s.db().Exec(ctx, "insert into archer_stories("+storyCols+") values (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, 0)",
		st.OwnerId, st.Id, st.Date, st.Expire, st.Pinned, st.Privacy, st.Allow, st.Deny, st.Caption, st.Entities, st.Media, st.Areas, st.Noforwards); err != nil {
		logx.WithContext(ctx).Errorf("stories.sendStory: %v", err)
		return nil, mtproto.ErrInternalServerError
	}
	storiesMax.Lock()
	storiesMax.m[uid] = st.Id
	storiesMax.Unlock()
	go s.pushStory(context.Background(), st)
	return mtproto.MakeUpdatesByUpdatesUsers(s.storyUsers(ctx, uid, uid),
		mtproto.MakeTLUpdateStoryID(&mtproto.Update{Id_INT32: st.Id, RandomId: in.GetRandomId()}).To_Update(),
		mtproto.MakeTLUpdateStory(&mtproto.Update{Peer_PEER: mtproto.MakePeerUser(uid), Story: s.storyItem(ctx, st, uid)}).To_Update()), nil
}

func (s *Service) StoriesEditStory(ctx context.Context, in *mtproto.TLStoriesEditStory) (*mtproto.Updates, error) {
	s.storiesInit()
	uid := voipUser(ctx)
	list := s.loadStories(ctx, "owner_id = ? and id = ? and deleted = 0", uid, in.GetId())
	if len(list) == 0 {
		return nil, mtproto.ErrPeerIdInvalid
	}
	st := list[0]
	if in.GetMedia() != nil {
		if media, err := s.storyMedia(ctx, uploadOwner(ctx, uid), in.GetMedia()); err == nil {
			raw, _ := json.Marshal(media)
			st.Media = string(raw)
		}
	}
	if in.GetCaption() != nil {
		st.Caption = in.GetCaption().GetValue()
		raw, _ := json.Marshal(in.GetEntities())
		st.Entities = string(raw)
	}
	if len(in.GetPrivacyRules()) > 0 {
		kind, allow, deny := privacyFromInput(in.GetPrivacyRules())
		st.Privacy, st.Allow, st.Deny = kind, joinIds(allow), joinIds(deny)
	}
	st.Edited = true
	_, _ = s.db().Exec(ctx, "update archer_stories set media = ?, caption = ?, entities = ?, privacy = ?, allow_ids = ?, deny_ids = ?, edited = 1 where owner_id = ? and id = ?",
		st.Media, st.Caption, st.Entities, st.Privacy, st.Allow, st.Deny, uid, st.Id)
	go s.pushStory(context.Background(), st)
	return mtproto.MakeUpdatesByUpdatesUsers(s.storyUsers(ctx, uid, uid),
		mtproto.MakeTLUpdateStory(&mtproto.Update{Peer_PEER: mtproto.MakePeerUser(uid), Story: s.storyItem(ctx, st, uid)}).To_Update()), nil
}

func (s *Service) StoriesDeleteStories(ctx context.Context, in *mtproto.TLStoriesDeleteStories) (*mtproto.Vector_Int, error) {
	s.storiesInit()
	uid := voipUser(ctx)
	done := []int32{}
	for _, id := range in.GetId() {
		res, err := s.db().Exec(ctx, "update archer_stories set deleted = 1 where owner_id = ? and id = ? and deleted = 0", uid, id)
		if err != nil {
			continue
		}
		if n, _ := res.RowsAffected(); n == 1 {
			done = append(done, id)
			go s.pushStory(context.Background(), &storyDO{OwnerId: uid, Id: id, Deleted: true})
		}
	}
	s.refreshStoriesMax(ctx)
	return &mtproto.Vector_Int{Datas: done}, nil
}

func (s *Service) StoriesTogglePinned(ctx context.Context, in *mtproto.TLStoriesTogglePinned) (*mtproto.Vector_Int, error) {
	s.storiesInit()
	uid := voipUser(ctx)
	pinned := mtproto.FromBool(in.GetPinned())
	done := []int32{}
	for _, id := range in.GetId() {
		if _, err := s.db().Exec(ctx, "update archer_stories set pinned = ? where owner_id = ? and id = ? and deleted = 0", pinned, uid, id); err == nil {
			done = append(done, id)
		}
	}
	return &mtproto.Vector_Int{Datas: done}, nil
}

func (s *Service) StoriesTogglePinnedToTop(ctx context.Context, in *mtproto.TLStoriesTogglePinnedToTop) (*mtproto.Bool, error) {
	return mtproto.BoolTrue, nil
}

// the stories bar: me + my contacts with active stories I can see
func (s *Service) StoriesGetAllStories(ctx context.Context, in *mtproto.TLStoriesGetAllStories) (*mtproto.Stories_AllStories, error) {
	s.storiesInit()
	uid := voipUser(ctx)
	now := time.Now().Unix()
	var owners []struct {
		Owner int64 `db:"owner_id"`
	}
	hidden := 0
	if in.GetHidden() {
		hidden = 1
	}
	_ = s.db().QueryRowsPartial(ctx, &owners, `select distinct s.owner_id from archer_stories s
		left join user_contacts c on c.owner_user_id = ? and c.contact_user_id = s.owner_id and c.is_deleted = 0
		where s.deleted = 0 and s.expire > ? and (s.owner_id = ? or (c.id is not null and c.stories_hidden = ?) or s.privacy = 'public' and ? = 0 and s.owner_id in (select peer_id from dialogs where user_id = ? and peer_type = 2 and deleted = 0))
		order by s.owner_id = ? desc, s.owner_id limit 200`, uid, now, uid, hidden, hidden, uid, uid)
	list := []*mtproto.PeerStories{}
	ids := []int64{}
	for _, o := range owners {
		if in.GetHidden() && o.Owner == uid {
			continue
		}
		ps := s.peerStories(ctx, uid, o.Owner)
		if len(ps.GetStories()) == 0 {
			continue
		}
		list = append(list, ps)
		ids = append(ids, o.Owner)
	}
	return mtproto.MakeTLStoriesAllStories(&mtproto.Stories_AllStories{
		HasMore: false, Count: int32(len(list)), State: fmt.Sprintf("s%d", now), PeerStories: list,
		Chats: []*mtproto.Chat{}, Users: s.storyUsers(ctx, uid, ids...),
		StealthMode: mtproto.MakeTLStoriesStealthMode(&mtproto.StoriesStealthMode{}).To_StoriesStealthMode(),
	}).To_Stories_AllStories(), nil
}

func (s *Service) StoriesGetPeerStories(ctx context.Context, in *mtproto.TLStoriesGetPeerStories) (*mtproto.Stories_PeerStories, error) {
	s.storiesInit()
	uid := voipUser(ctx)
	owner := storyPeer(in.GetPeer(), uid)
	if owner == 0 {
		return mtproto.MakeTLStoriesPeerStories(&mtproto.Stories_PeerStories{Stories: mtproto.MakeTLPeerStories(&mtproto.PeerStories{Peer: mtproto.MakePeerUser(uid), Stories: []*mtproto.StoryItem{}}).To_PeerStories(), Chats: []*mtproto.Chat{}, Users: []*mtproto.User{}}).To_Stories_PeerStories(), nil
	}
	return mtproto.MakeTLStoriesPeerStories(&mtproto.Stories_PeerStories{Stories: s.peerStories(ctx, uid, owner), Chats: []*mtproto.Chat{}, Users: s.storyUsers(ctx, uid, owner)}).To_Stories_PeerStories(), nil
}

func (s *Service) StoriesGetPinnedStories(ctx context.Context, in *mtproto.TLStoriesGetPinnedStories) (*mtproto.Stories_Stories, error) {
	s.storiesInit()
	uid := voipUser(ctx)
	owner := storyPeer(in.GetPeer(), uid)
	off, limit := in.GetOffsetId(), in.GetLimit()
	if off <= 0 {
		off = 1 << 30
	}
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	return s.storiesResult(ctx, uid, owner, s.loadStories(ctx, "owner_id = ? and pinned = 1 and deleted = 0 and id < ? order by id desc limit ?", owner, off, limit), 0), nil
}

func (s *Service) StoriesGetStoriesArchive(ctx context.Context, in *mtproto.TLStoriesGetStoriesArchive) (*mtproto.Stories_Stories, error) {
	s.storiesInit()
	uid := voipUser(ctx)
	off, limit := in.GetOffsetId(), in.GetLimit()
	if off <= 0 {
		off = 1 << 30
	}
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	return s.storiesResult(ctx, uid, uid, s.loadStories(ctx, "owner_id = ? and deleted = 0 and id < ? order by id desc limit ?", uid, off, limit), 0), nil
}

func (s *Service) StoriesGetStoriesByID(ctx context.Context, in *mtproto.TLStoriesGetStoriesByID) (*mtproto.Stories_Stories, error) {
	s.storiesInit()
	uid := voipUser(ctx)
	owner := storyPeer(in.GetPeer(), uid)
	out := []*storyDO{}
	now := int32(time.Now().Unix())
	for _, id := range in.GetId() {
		list := s.loadStories(ctx, "owner_id = ? and id = ? limit 1", owner, id)
		if len(list) == 0 {
			continue
		}
		st := list[0]
		if !st.Deleted && st.Expire <= now && !st.Pinned && owner != uid {
			continue
		}
		out = append(out, st)
	}
	return s.storiesResult(ctx, uid, owner, out, 0), nil
}

func (s *Service) StoriesReadStories(ctx context.Context, in *mtproto.TLStoriesReadStories) (*mtproto.Vector_Int, error) {
	s.storiesInit()
	uid := voipUser(ctx)
	owner := storyPeer(in.GetPeer(), uid)
	_, _ = s.db().Exec(ctx, "insert into archer_story_reads(viewer_id, owner_id, max_id) values (?, ?, ?) on duplicate key update max_id = greatest(max_id, values(max_id))", uid, owner, in.GetMaxId())
	ids := []int32{}
	for _, st := range s.loadStories(ctx, "owner_id = ? and id <= ? and deleted = 0 and expire > ?", owner, in.GetMaxId(), time.Now().Unix()) {
		ids = append(ids, st.Id)
		if owner != uid {
			_, _ = s.db().Exec(ctx, "insert ignore into archer_story_views(owner_id, story_id, viewer_id, date) values (?, ?, ?, ?)", owner, st.Id, uid, time.Now().Unix())
		}
	}
	return &mtproto.Vector_Int{Datas: ids}, nil
}

func (s *Service) StoriesIncrementStoryViews(ctx context.Context, in *mtproto.TLStoriesIncrementStoryViews) (*mtproto.Bool, error) {
	s.storiesInit()
	uid := voipUser(ctx)
	owner := storyPeer(in.GetPeer(), uid)
	if owner != uid {
		for _, id := range in.GetId() {
			_, _ = s.db().Exec(ctx, "insert ignore into archer_story_views(owner_id, story_id, viewer_id, date) values (?, ?, ?, ?)", owner, id, uid, time.Now().Unix())
		}
	}
	return mtproto.BoolTrue, nil
}

func (s *Service) StoriesGetStoriesViews(ctx context.Context, in *mtproto.TLStoriesGetStoriesViews) (*mtproto.Stories_StoryViews, error) {
	s.storiesInit()
	uid := voipUser(ctx)
	views := []*mtproto.StoryViews{}
	ids := []int64{}
	for _, id := range in.GetId() {
		list := s.loadStories(ctx, "owner_id = ? and id = ? limit 1", uid, id)
		if len(list) == 0 {
			views = append(views, mtproto.MakeTLStoryViews(&mtproto.StoryViews{RecentViewers: []int64{}}).To_StoryViews())
			continue
		}
		v := s.storyViews(ctx, list[0])
		ids = append(ids, v.GetRecentViewers()...)
		views = append(views, v)
	}
	return mtproto.MakeTLStoriesStoryViews(&mtproto.Stories_StoryViews{Views: views, Users: s.storyUsers(ctx, uid, ids...)}).To_Stories_StoryViews(), nil
}

func (s *Service) StoriesGetStoryViewsList(ctx context.Context, in *mtproto.TLStoriesGetStoryViewsList) (*mtproto.Stories_StoryViewsList, error) {
	s.storiesInit()
	uid := voipUser(ctx)
	limit := in.GetLimit()
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	offset, _ := strconv.Atoi(in.GetOffset())
	var rows []struct {
		Viewer   int64  `db:"viewer_id"`
		Date     int32  `db:"date"`
		Reaction string `db:"reaction"`
	}
	order := "date desc"
	if in.GetReactionsFirst() {
		order = "reaction = '' asc, date desc"
	}
	_ = s.db().QueryRowsPartial(ctx, &rows, "select viewer_id, date, reaction from archer_story_views where owner_id = ? and story_id = ? order by "+order+" limit ? offset ?", uid, in.GetId(), limit, offset)
	var total struct {
		N int32 `db:"n"`
		R int32 `db:"r"`
	}
	_ = s.db().QueryRowPartial(ctx, &total, "select count(*) n, sum(reaction <> '') r from archer_story_views where owner_id = ? and story_id = ?", uid, in.GetId())
	views := []*mtproto.StoryView{}
	ids := []int64{}
	for _, r := range rows {
		v := &mtproto.StoryView{UserId: r.Viewer, Date: r.Date}
		if r.Reaction != "" {
			v.Reaction = mtproto.MakeTLReactionEmoji(&mtproto.Reaction{Emoticon: r.Reaction}).To_Reaction()
		}
		views = append(views, mtproto.MakeTLStoryView(v).To_StoryView())
		ids = append(ids, r.Viewer)
	}
	res := &mtproto.Stories_StoryViewsList{Count: total.N, ViewsCount: total.N, ReactionsCount: total.R, Views: views, Chats: []*mtproto.Chat{}, Users: s.storyUsers(ctx, uid, ids...)}
	if offset+len(rows) < int(total.N) {
		res.NextOffset = wrapperspb.String(strconv.Itoa(offset + len(rows)))
	}
	return mtproto.MakeTLStoriesStoryViewsList(res).To_Stories_StoryViewsList(), nil
}

func (s *Service) StoriesSendReaction(ctx context.Context, in *mtproto.TLStoriesSendReaction) (*mtproto.Updates, error) {
	s.storiesInit()
	uid := voipUser(ctx)
	owner := storyPeer(in.GetPeer(), uid)
	emo := in.GetReaction().GetEmoticon()
	_, _ = s.db().Exec(ctx, "insert into archer_story_views(owner_id, story_id, viewer_id, date, reaction) values (?, ?, ?, ?, ?) on duplicate key update reaction = values(reaction)",
		owner, in.GetStoryId(), uid, time.Now().Unix(), emo)
	return mtproto.MakeUpdatesByUpdates(), nil
}

func (s *Service) StoriesExportStoryLink(ctx context.Context, in *mtproto.TLStoriesExportStoryLink) (*mtproto.ExportedStoryLink, error) {
	uid := voipUser(ctx)
	owner := storyPeer(in.GetPeer(), uid)
	name := s.currentUsername(ctx, owner)
	if name == "" {
		return nil, mtproto.ErrUsernameNotOccupied
	}
	return mtproto.MakeTLExportedStoryLink(&mtproto.ExportedStoryLink{Link: fmt.Sprintf("https://archergram.com/%s/s/%d", name, in.GetId())}).To_ExportedStoryLink(), nil
}

func (s *Service) StoriesToggleAllStoriesHidden(ctx context.Context, in *mtproto.TLStoriesToggleAllStoriesHidden) (*mtproto.Bool, error) {
	return mtproto.BoolTrue, nil
}

func (s *Service) StoriesTogglePeerStoriesHidden(ctx context.Context, in *mtproto.TLStoriesTogglePeerStoriesHidden) (*mtproto.Bool, error) {
	uid := voipUser(ctx)
	owner := storyPeer(in.GetPeer(), uid)
	_, _ = s.db().Exec(ctx, "update user_contacts set stories_hidden = ? where owner_user_id = ? and contact_user_id = ?", mtproto.FromBool(in.GetHidden()), uid, owner)
	return mtproto.BoolTrue, nil
}

func (s *Service) StoriesHidden(ctx context.Context, in *mtproto.TLContactsToggleStoriesHidden) (*mtproto.Bool, error) {
	uid := voipUser(ctx)
	_, _ = s.db().Exec(ctx, "update user_contacts set stories_hidden = ? where owner_user_id = ? and contact_user_id = ?", mtproto.FromBool(in.GetHidden()), uid, in.GetId().GetUserId())
	return mtproto.BoolTrue, nil
}

func (s *Service) StoriesGetPeerMaxIDs78499170(ctx context.Context, in *mtproto.TLStoriesGetPeerMaxIDs78499170) (*mtproto.Vector_RecentStory, error) {
	s.storiesInit()
	uid := voipUser(ctx)
	out := []*mtproto.RecentStory{}
	for _, p := range in.GetId() {
		rs := &mtproto.RecentStory{}
		if m := s.storiesMaxIdCached(storyPeer(p, uid)); m > 0 {
			rs.MaxId = wrapperspb.Int32(m)
		}
		out = append(out, mtproto.MakeTLRecentStory(rs).To_RecentStory())
	}
	return &mtproto.Vector_RecentStory{Datas: out}, nil
}

func (s *Service) StoriesGetPeerMaxIDs535983C3(ctx context.Context, in *mtproto.TLStoriesGetPeerMaxIDs535983C3) (*mtproto.Vector_Int, error) {
	s.storiesInit()
	uid := voipUser(ctx)
	out := []int32{}
	for _, p := range in.GetId() {
		out = append(out, s.storiesMaxIdCached(storyPeer(p, uid)))
	}
	return &mtproto.Vector_Int{Datas: out}, nil
}

func (s *Service) StoriesMaxIDs(ctx context.Context, in *mtproto.TLUsersGetStoriesMaxIDs) (*mtproto.Vector_Int, error) {
	s.storiesInit()
	out := []int32{}
	for _, u := range in.GetId() {
		out = append(out, s.storiesMaxIdCached(u.GetUserId()))
	}
	return &mtproto.Vector_Int{Datas: out}, nil
}

func (s *Service) StoriesGetAllReadPeerStories(ctx context.Context, in *mtproto.TLStoriesGetAllReadPeerStories) (*mtproto.Updates, error) {
	return mtproto.MakeUpdatesByUpdates(), nil
}

func (s *Service) StoriesActivateStealthMode(ctx context.Context, in *mtproto.TLStoriesActivateStealthMode) (*mtproto.Updates, error) {
	return mtproto.MakeUpdatesByUpdates(), nil
}

func (s *Service) StoriesGetChatsToSend(ctx context.Context, in *mtproto.TLStoriesGetChatsToSend) (*mtproto.Messages_Chats, error) {
	return mtproto.MakeTLMessagesChats(&mtproto.Messages_Chats{Chats: []*mtproto.Chat{}}).To_Messages_Chats(), nil
}

func (s *Service) StoriesReport19D8EB45(ctx context.Context, in *mtproto.TLStoriesReport19D8EB45) (*mtproto.ReportResult, error) {
	return mtproto.MakeTLReportResultReported(nil).To_ReportResult(), nil
}

func (s *Service) StoriesReport1923FA8C(ctx context.Context, in *mtproto.TLStoriesReport1923FA8C) (*mtproto.Bool, error) {
	return mtproto.BoolTrue, nil
}

func (s *Service) StoriesReportC95BE06A(ctx context.Context, in *mtproto.TLStoriesReportC95BE06A) (*mtproto.Bool, error) {
	return mtproto.BoolTrue, nil
}

// uploadOwner - uploaded file parts belong to the auth key that uploaded them
func uploadOwner(ctx context.Context, uid int64) int64 {
	if md := metadata.RpcMetadataFromIncoming(ctx); md != nil && md.PermAuthKeyId != 0 {
		return md.PermAuthKeyId
	}
	return uid
}

func (s *Service) StoriesGetAlbums(ctx context.Context, in *mtproto.TLStoriesGetAlbums) (*mtproto.Stories_Albums, error) {
	return mtproto.MakeTLStoriesAlbums(&mtproto.Stories_Albums{Hash: 0, Albums: []*mtproto.StoryAlbum{}}).To_Stories_Albums(), nil
}
