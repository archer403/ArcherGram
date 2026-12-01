package service

// Voice and video calls (1:1), the Telegram protocol: the server only relays the call setup - the DH exchange
// (g_a_hash -> g_b -> g_a + key fingerprint, the key never reaches the server), the WebRTC signaling data
// (phone.sendSignalingData) and the end of the call; audio/video go peer-to-peer or through our TURN server
// (coturn with use-auth-secret: short-lived credentials HMAC-SHA1(secret, "expiry:user")).
// A finished call leaves a "phone call" service message in the chat, like in Telegram.

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"fmt"
	"math/rand"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/proto/mtproto/crypto"
	"github.com/teamgram/teamgram-server/app/archerpw"
	"github.com/teamgram/proto/mtproto/rpc/metadata"
	msgpb "github.com/teamgram/teamgram-server/app/messenger/msg/msg/msg"
	syncpb "github.com/teamgram/teamgram-server/app/messenger/sync/sync"
	userpb "github.com/teamgram/teamgram-server/app/service/biz/user/user"
	"github.com/zeromicro/go-zero/core/logx"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

type voipCall struct {
	id, accessHash   int64
	admin, part      int64
	date             int32
	video            bool
	gAHash, gA, gB   []byte
	keyFP            int64
	protocol         *mtproto.PhoneCallProtocol
	state            string // requested, accepted, active, ended
	receiveDate      int32
	startDate        int32
	ended            time.Time
}

var voip = struct {
	sync.Mutex
	m map[int64]*voipCall
}{m: map[int64]*voipCall{}}

func voipUser(ctx context.Context) int64 {
	if md := metadata.RpcMetadataFromIncoming(ctx); md != nil {
		return md.UserId
	}
	return 0
}

// voipGet - the call by input peer, if uid takes part in it
func voipGet(in *mtproto.InputPhoneCall, uid int64) *voipCall {
	voip.Lock()
	defer voip.Unlock()
	c := voip.m[in.GetId()]
	if c == nil || c.accessHash != in.GetAccessHash() || (c.admin != uid && c.part != uid) {
		return nil
	}
	return c
}

func voipBusy(uid int64) bool {
	voip.Lock()
	defer voip.Unlock()
	for id, c := range voip.m {
		if c.state == "ended" {
			if time.Since(c.ended) > 10*time.Minute {
				delete(voip.m, id)
			}
			continue
		}
		if time.Unix(int64(c.date), 0).Before(time.Now().Add(-4 * time.Hour)) {
			delete(voip.m, id)
			continue
		}
		if c.admin == uid || c.part == uid {
			return true
		}
	}
	return false
}

// turn credentials for the call connections (coturn use-auth-secret)
func turnConnections(uid int64) []*mtproto.PhoneConnection {
	secret := strings.TrimSpace(os.Getenv("ARCHER_TURN_SECRET"))
	host := strings.TrimSpace(os.Getenv("ARCHER_TURN_HOST"))
	if host == "" {
		host = "2.26.84.209"
	}
	conns := []*mtproto.PhoneConnection{}
	if secret == "" {
		// STUN only: direct connections still work on most networks
		conns = append(conns, mtproto.MakeTLPhoneConnectionWebrtc(&mtproto.PhoneConnection{Id: 1, Ip: host, Ipv6: "", Port: 3478, Stun: true}).To_PhoneConnection())
		return conns
	}
	user := fmt.Sprintf("%d:%d", time.Now().Add(24*time.Hour).Unix(), uid)
	m := hmac.New(sha1.New, []byte(secret))
	m.Write([]byte(user))
	pass := base64.StdEncoding.EncodeToString(m.Sum(nil))
	conns = append(conns, mtproto.MakeTLPhoneConnectionWebrtc(&mtproto.PhoneConnection{
		Id: 1, Ip: host, Ipv6: "", Port: 3478, Turn: true, Stun: true, Username: user, Password: pass,
	}).To_PhoneConnection())
	return conns
}

func voipProtocol(p *mtproto.PhoneCallProtocol) *mtproto.PhoneCallProtocol {
	if p == nil {
		p = &mtproto.PhoneCallProtocol{MinLayer: 65, MaxLayer: 92, UdpP2P: true, UdpReflector: true, LibraryVersions: []string{"2.4.4"}}
	}
	return mtproto.MakeTLPhoneCallProtocol(&mtproto.PhoneCallProtocol{
		UdpP2P: p.GetUdpP2P(), UdpReflector: p.GetUdpReflector(), MinLayer: p.GetMinLayer(), MaxLayer: p.GetMaxLayer(), LibraryVersions: p.GetLibraryVersions(),
	}).To_PhoneCallProtocol()
}

// users of the call as seen by viewer
func (s *Service) voipUsers(ctx context.Context, viewer int64, ids ...int64) []*mtproto.User {
	users, err := s.svcCtx.Dao.UserClient.UserGetMutableUsers(ctx, &userpb.TLUserGetMutableUsers{Id: ids, To: []int64{viewer}})
	if err != nil {
		return []*mtproto.User{}
	}
	return users.GetUserListByIdList(viewer, ids...)
}

func (s *Service) voipPush(ctx context.Context, to int64, users []*mtproto.User, upd *mtproto.Update) {
	if s.svcCtx.Dao.SyncClient == nil {
		return
	}
	if _, err := s.svcCtx.Dao.SyncClient.SyncPushUpdates(ctx, &syncpb.TLSyncPushUpdates{
		UserId:  to,
		Updates: mtproto.MakeUpdatesByUpdatesUsers(users, upd),
	}); err != nil {
		logx.WithContext(ctx).Errorf("voip push to %d: %v", to, err)
	}
}

func (c *voipCall) base() *mtproto.PhoneCall {
	return &mtproto.PhoneCall{Id: c.id, AccessHash: c.accessHash, Date: c.date, AdminId: c.admin, ParticipantId: c.part, Video: c.video, Protocol: voipProtocol(c.protocol), P2PAllowed: true}
}

func (c *voipCall) waiting() *mtproto.PhoneCall {
	p := c.base()
	if c.receiveDate > 0 {
		p.ReceiveDate = wrapperspb.Int32(c.receiveDate)
	}
	return mtproto.MakeTLPhoneCallWaiting(p).To_PhoneCall()
}

func (c *voipCall) active(viewer int64) *mtproto.PhoneCall {
	p := c.base()
	if viewer == c.admin {
		p.GAOrB = c.gB
	} else {
		p.GAOrB = c.gA
	}
	p.KeyFingerprint = c.keyFP
	p.Connections = turnConnections(viewer)
	p.StartDate = c.startDate
	return mtproto.MakeTLPhoneCall(p).To_PhoneCall()
}

func discarded(c *voipCall, reason *mtproto.PhoneCallDiscardReason, duration int32) *mtproto.PhoneCall {
	p := &mtproto.PhoneCall{Id: c.id, Video: c.video, Reason: reason}
	if duration > 0 {
		p.Duration = wrapperspb.Int32(duration)
		p.NeedRating = false
	}
	return mtproto.MakeTLPhoneCallDiscarded(p).To_PhoneCall()
}

func (s *Service) phoneCallResult(ctx context.Context, viewer int64, pc *mtproto.PhoneCall, c *voipCall) *mtproto.Phone_PhoneCall {
	return mtproto.MakeTLPhonePhoneCall(&mtproto.Phone_PhoneCall{PhoneCall: pc, Users: s.voipUsers(ctx, viewer, c.admin, c.part)}).To_Phone_PhoneCall()
}

func callInvalid() error { return mtproto.ErrCallPeerInvalid }

// PhoneGetCallConfig
func (s *Service) PhoneGetCallConfig(ctx context.Context, in *mtproto.TLPhoneGetCallConfig) (*mtproto.DataJSON, error) {
	return mtproto.MakeTLDataJSON(&mtproto.DataJSON{Data: `{"audio_frame_size":60,"jitter_min_delay_60":2,"jitter_max_delay_60":10,"jitter_max_slots_60":20,"jitter_losses_to_reset":20,"jitter_resync_threshold":0.5,"audio_congestion_window":1024,"audio_max_bitrate":20000,"audio_max_bitrate_edge":16000,"audio_max_bitrate_gprs":8000,"audio_max_bitrate_saving":8000,"audio_init_bitrate":16000,"audio_init_bitrate_edge":8000,"audio_init_bitrate_gprs":8000,"audio_init_bitrate_saving":8000,"audio_bitrate_step_incr":1000,"audio_bitrate_step_decr":1000,"use_system_ns":true,"use_system_aec":true,"force_tcp":false,"jitter_initial_delay_60":2}`}).To_DataJSON(), nil
}

// PhoneRequestCall - A calls B
func (s *Service) PhoneRequestCall(ctx context.Context, in *mtproto.TLPhoneRequestCall) (*mtproto.Phone_PhoneCall, error) {
	uid := voipUser(ctx)
	to := in.GetUserId().GetUserId()
	if uid == 0 || to == 0 || to == uid {
		return nil, mtproto.ErrUserIdInvalid
	}
	callee, err := s.svcCtx.Dao.UserClient.UserGetImmutableUser(ctx, &userpb.TLUserGetImmutableUser{Id: to})
	if err != nil || callee == nil || callee.Deleted() || callee.IsBot() || to == systemUserId {
		return nil, mtproto.ErrUserIdInvalid
	}
	c := &voipCall{
		id: rand.Int63(), accessHash: rand.Int63(), admin: uid, part: to, date: int32(time.Now().Unix()),
		video: in.GetVideo(), gAHash: in.GetGAHash(), protocol: in.GetProtocol(), state: "requested",
	}
	if voipBusy(to) {
		// the other side is in a call: Telegram answers "busy" right away
		return s.phoneCallResult(ctx, uid, discarded(c, mtproto.MakeTLPhoneCallDiscardReasonBusy(nil).To_PhoneCallDiscardReason(), 0), c), nil
	}
	voip.Lock()
	voip.m[c.id] = c
	voip.Unlock()
	req := c.base()
	req.GAHash = c.gAHash
	s.voipPush(ctx, to, s.voipUsers(ctx, to, uid, to), mtproto.MakeTLUpdatePhoneCall(&mtproto.Update{PhoneCall: mtproto.MakeTLPhoneCallRequested(req).To_PhoneCall()}).To_Update())
	// unanswered for 60 seconds -> missed
	go func(id int64) {
		time.Sleep(60 * time.Second)
		voip.Lock()
		cc := voip.m[id]
		missed := cc != nil && (cc.state == "requested")
		voip.Unlock()
		if missed {
			s.endCall(context.Background(), cc, uid, mtproto.MakeTLPhoneCallDiscardReasonMissed(nil).To_PhoneCallDiscardReason(), 0)
		}
	}(c.id)
	return s.phoneCallResult(ctx, uid, c.waiting(), c), nil
}

// PhoneReceivedCall - B's device rings
func (s *Service) PhoneReceivedCall(ctx context.Context, in *mtproto.TLPhoneReceivedCall) (*mtproto.Bool, error) {
	uid := voipUser(ctx)
	c := voipGet(in.GetPeer(), uid)
	if c == nil {
		return nil, callInvalid()
	}
	voip.Lock()
	if c.receiveDate == 0 {
		c.receiveDate = int32(time.Now().Unix())
	}
	voip.Unlock()
	s.voipPush(ctx, c.admin, s.voipUsers(ctx, c.admin, c.admin, c.part), mtproto.MakeTLUpdatePhoneCall(&mtproto.Update{PhoneCall: c.waiting()}).To_Update())
	return mtproto.BoolTrue, nil
}

// PhoneAcceptCall - B answers with g_b
func (s *Service) PhoneAcceptCall(ctx context.Context, in *mtproto.TLPhoneAcceptCall) (*mtproto.Phone_PhoneCall, error) {
	uid := voipUser(ctx)
	c := voipGet(in.GetPeer(), uid)
	if c == nil || c.part != uid {
		return nil, callInvalid()
	}
	voip.Lock()
	if c.state != "requested" {
		voip.Unlock()
		return nil, mtproto.ErrCallAlreadyAccepted
	}
	c.state, c.gB = "accepted", in.GetGB()
	voip.Unlock()
	acc := c.base()
	acc.GB = c.gB
	s.voipPush(ctx, c.admin, s.voipUsers(ctx, c.admin, c.admin, c.part), mtproto.MakeTLUpdatePhoneCall(&mtproto.Update{PhoneCall: mtproto.MakeTLPhoneCallAccepted(acc).To_PhoneCall()}).To_Update())
	return s.phoneCallResult(ctx, uid, c.waiting(), c), nil
}

// PhoneConfirmCall - A sends g_a and the key fingerprint: the call starts for both
func (s *Service) PhoneConfirmCall(ctx context.Context, in *mtproto.TLPhoneConfirmCall) (*mtproto.Phone_PhoneCall, error) {
	uid := voipUser(ctx)
	c := voipGet(in.GetPeer(), uid)
	if c == nil || c.admin != uid {
		return nil, callInvalid()
	}
	voip.Lock()
	if c.state != "accepted" {
		voip.Unlock()
		return nil, mtproto.ErrCallAlreadyDeclined
	}
	c.state, c.gA, c.keyFP, c.startDate = "active", in.GetGA(), in.GetKeyFingerprint(), int32(time.Now().Unix())
	voip.Unlock()
	s.voipPush(ctx, c.part, s.voipUsers(ctx, c.part, c.admin, c.part), mtproto.MakeTLUpdatePhoneCall(&mtproto.Update{PhoneCall: c.active(c.part)}).To_Update())
	return s.phoneCallResult(ctx, uid, c.active(uid), c), nil
}

// PhoneSendSignalingData - WebRTC signaling between the two devices
func (s *Service) PhoneSendSignalingData(ctx context.Context, in *mtproto.TLPhoneSendSignalingData) (*mtproto.Bool, error) {
	uid := voipUser(ctx)
	c := voipGet(in.GetPeer(), uid)
	if c == nil {
		return nil, callInvalid()
	}
	other := c.part
	if uid == c.part {
		other = c.admin
	}
	s.voipPush(ctx, other, []*mtproto.User{}, mtproto.MakeTLUpdatePhoneCallSignalingData(&mtproto.Update{PhoneCallId: c.id, Data_FLAGBYTES: in.GetData()}).To_Update())
	return mtproto.BoolTrue, nil
}

// PhoneDiscardCall - hang up / decline / cancel
func (s *Service) PhoneDiscardCall(ctx context.Context, in *mtproto.TLPhoneDiscardCall) (*mtproto.Updates, error) {
	uid := voipUser(ctx)
	c := voipGet(in.GetPeer(), uid)
	if c == nil {
		return nil, callInvalid()
	}
	reason := in.GetReason()
	if reason == nil {
		reason = mtproto.MakeTLPhoneCallDiscardReasonHangup(nil).To_PhoneCallDiscardReason()
	}
	voip.Lock()
	state := c.state
	voip.Unlock()
	// declined by the callee before answering = busy for the caller's history; cancelled by the caller = missed
	if state == "requested" && reason.GetPredicateName() == mtproto.Predicate_phoneCallDiscardReasonHangup {
		if uid == c.part {
			reason = mtproto.MakeTLPhoneCallDiscardReasonBusy(nil).To_PhoneCallDiscardReason()
		} else {
			reason = mtproto.MakeTLPhoneCallDiscardReasonMissed(nil).To_PhoneCallDiscardReason()
		}
	}
	duration := in.GetDuration()
	if state == "active" && duration <= 0 && c.startDate > 0 {
		duration = int32(time.Now().Unix()) - c.startDate
	}
	if state != "active" {
		duration = 0
	}
	pc := s.endCall(ctx, c, uid, reason, duration)
	if pc == nil {
		pc = discarded(c, reason, duration)
	}
	return mtproto.MakeUpdatesByUpdatesUsers(s.voipUsers(ctx, uid, c.admin, c.part),
		mtproto.MakeTLUpdatePhoneCall(&mtproto.Update{PhoneCall: pc}).To_Update()), nil
}

// endCall - ends the call once: tells the other side and writes the call into the chat
func (s *Service) endCall(ctx context.Context, c *voipCall, by int64, reason *mtproto.PhoneCallDiscardReason, duration int32) *mtproto.PhoneCall {
	voip.Lock()
	if c.state == "ended" {
		voip.Unlock()
		return nil
	}
	c.state, c.ended = "ended", time.Now()
	voip.Unlock()
	pc := discarded(c, reason, duration)
	other := c.part
	if by == c.part {
		other = c.admin
	}
	s.voipPush(ctx, other, s.voipUsers(ctx, other, c.admin, c.part), mtproto.MakeTLUpdatePhoneCall(&mtproto.Update{PhoneCall: pc}).To_Update())
	if by != c.admin && by != c.part {
		s.voipPush(ctx, c.part, s.voipUsers(ctx, c.part, c.admin, c.part), mtproto.MakeTLUpdatePhoneCall(&mtproto.Update{PhoneCall: pc}).To_Update())
	}
	// the "phone call" service message from the caller to the callee
	action := &mtproto.MessageAction{CallId: c.id, Reason: reason, Video: c.video}
	if duration > 0 {
		action.Duration = wrapperspb.Int32(duration)
	}
	message := mtproto.MakeTLMessageService(&mtproto.Message{
		Out: true, FromId: mtproto.MakePeerUser(c.admin), PeerId: mtproto.MakePeerUser(c.part), Date: int32(time.Now().Unix()),
		Action: mtproto.MakeTLMessageActionPhoneCall(action).To_MessageAction(),
	}).To_Message()
	if _, err := s.svcCtx.Dao.MsgClient.MsgSendMessageV2(ctx, &msgpb.TLMsgSendMessageV2{
		UserId: c.admin, AuthKeyId: 0, PeerType: mtproto.PEER_USER, PeerId: c.part,
		Message: []*msgpb.OutboxMessage{msgpb.MakeTLOutboxMessage(&msgpb.OutboxMessage{NoWebpage: true, RandomId: rand.Int63(), Message: message}).To_OutboxMessage()},
	}); err != nil {
		logx.WithContext(ctx).Errorf("voip: call message: %v", err)
	}
	return pc
}

func (s *Service) PhoneSetCallRating(ctx context.Context, in *mtproto.TLPhoneSetCallRating) (*mtproto.Updates, error) {
	return mtproto.MakeUpdatesByUpdates(), nil
}

func (s *Service) PhoneSaveCallDebug(ctx context.Context, in *mtproto.TLPhoneSaveCallDebug) (*mtproto.Bool, error) {
	return mtproto.BoolTrue, nil
}

func (s *Service) PhoneSaveCallLog(ctx context.Context, in *mtproto.TLPhoneSaveCallLog) (*mtproto.Bool, error) {
	return mtproto.BoolTrue, nil
}

// MessagesGetDhConfig - the DH parameters the apps need to start a call (g_a / g_b): Telegram's 2048-bit safe prime, g = 3
// messages.getDhConfig#26cf8950 version:int random_length:int = messages.DhConfig;
func (s *Service) MessagesGetDhConfig(ctx context.Context, in *mtproto.TLMessagesGetDhConfig) (*mtproto.Messages_DhConfig, error) {
	n := in.GetRandomLength()
	if n < 0 || n > 1024 {
		n = 256
	}
	random := crypto.RandomBytes(int(n))
	if in.GetVersion() == 1 {
		return mtproto.MakeTLMessagesDhConfigNotModified(&mtproto.Messages_DhConfig{Random: random}).To_Messages_DhConfig(), nil
	}
	return mtproto.MakeTLMessagesDhConfig(&mtproto.Messages_DhConfig{G: archerpw.DhG(), P: archerpw.DhPrime(), Version: 1, Random: random}).To_Messages_DhConfig(), nil
}
