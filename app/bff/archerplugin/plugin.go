// Package archerplugin - ArcherGram moderation inside the bff process:
//   - blocked ("deleted by the admin") numbers cannot log in: auth.sendCode answers PHONE_NUMBER_BANNED,
//     the client shows "this number is banned" with a button to send an appeal;
//   - frozen accounts can log in and read everything, but cannot write to anybody except support
//     (the founder's accounts), like Telegram's frozen accounts.
package archerplugin

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/teamgram/marmota/pkg/stores/sqlx"
	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/proto/mtproto/rpc/metadata"
	"github.com/zeromicro/go-zero/core/logx"
	"google.golang.org/grpc"
	"google.golang.org/grpc/status"
)

type Plugin struct {
	db      *sqlx.DB
	mu      sync.RWMutex
	frozen  map[int64]bool
	support map[int64]bool
	banned  map[int64]bool
	loaded  time.Time
}

func New(c sqlx.Config) *Plugin {
	return &Plugin{db: sqlx.NewMySQL(&c), frozen: map[int64]bool{}, support: map[int64]bool{}}
}

// ---------------------------------------------------------------- authorization plugin

func (p *Plugin) OnAuthLogout(ctx context.Context, userId int64, keys ...int64) error { return nil }

func (p *Plugin) OnAuthAction(ctx context.Context, authKeyId, msgId int64, clientIp string, phoneNumber string, actionType int, log string) {
}

func (p *Plugin) CheckPhoneNumberBanned(ctx context.Context, phoneNumber string) (bool, error) {
	var r struct {
		C int32 `db:"c"`
	}
	phone := strings.TrimPrefix(phoneNumber, "+")
	if err := p.db.QueryRowPartial(ctx, &r, "select count(*) c from archer_bans where phone = ?", phone); err != nil {
		return false, nil
	}
	return r.C > 0, nil
}


// CheckSessionPasswordNeeded - a cloud password is set (QR login, future auth tokens)
func (p *Plugin) CheckSessionPasswordNeeded(ctx context.Context, userId int64) bool {
	var r struct {
		Id int64 `db:"user_id"`
	}
	return p.db != nil && p.db.QueryRowPartial(ctx, &r, "select user_id from archer_password where user_id = ? limit 1", userId) == nil && r.Id != 0
}

// ---------------------------------------------------------------- frozen accounts

func (p *Plugin) refresh() {
	p.mu.RLock()
	fresh := time.Since(p.loaded) < 10*time.Second
	p.mu.RUnlock()
	if fresh {
		return
	}
	ctx := context.Background()
	var fr, sp, bn []struct {
		Id int64 `db:"id"`
	}
	_ = p.db.QueryRowsPartial(ctx, &fr, "select user_id id from archer_frozen where until_date > unix_timestamp()")
	_ = p.db.QueryRowsPartial(ctx, &sp,
		// like Telegram: a frozen account may write only to @SpamBot (the appeal) and to the support account
		"select peer_id id from username where username = 'SpamBot' and peer_type = 2"+
			" union select id from users where support = 1 and id <> 777000")
	_ = p.db.QueryRowsPartial(ctx, &bn, "select user_id id from archer_bans where user_id > 0")
	f, s, b := map[int64]bool{}, map[int64]bool{}, map[int64]bool{}
	for _, v := range bn {
		b[v.Id] = true
	}
	for _, v := range fr {
		f[v.Id] = true
	}
	for _, v := range sp {
		s[v.Id] = true
	}
	p.mu.Lock()
	p.frozen, p.support, p.banned, p.loaded = f, s, b, time.Now()
	p.mu.Unlock()
}

// methods a frozen account may not call (sending, creating, calling, paying)
var frozenBlocked = map[string]bool{
	"messages_sendMessage": true, "messages_sendMedia": true, "messages_sendMultiMedia": true,
	"messages_forwardMessages": true, "messages_sendInlineBotResult": true, "messages_sendReaction": true,
	"messages_editMessage": true, "messages_createChat": true, "channels_createChannel": true,
	"messages_sendScreenshotNotification": true, "phone_requestCall": true, "payments_sendStarsForm": true,
	"stories_sendStory": true, "messages_sendQuickReplyMessages": true, "channels_inviteToChannel": true,
	"messages_addChatUser": true, "contacts_addContact": true,
	// like Telegram: a frozen account is read-only - no joining, no profile changes, no paying
	"channels_joinChannel": true, "messages_importChatInvite": true, "contacts_importContacts": true,
	"account_updateProfile": true, "account_updateUsername": true, "account_updateBirthday": true,
	"account_updateEmojiStatus": true, "account_updateColor": true, "account_updatePersonalChannel": true,
	"photos_uploadProfilePhoto": true, "photos_updateProfilePhoto": true, "channels_updateUsername": true,
	"channels_editTitle": true, "channels_editPhoto": true, "messages_editChatTitle": true, "messages_editChatPhoto": true,
	"messages_sendPaidReaction": true, "payments_sendPaymentForm": true, "stories_sendReaction": true,
	"messages_sendVote": true, "channels_createForumTopic": true,
}

var errFrozen = status.Error(420, "FROZEN_METHOD_INVALID")

var errPeerDeleted = status.Error(400, "INPUT_USER_DEACTIVATED")

type hasPeer interface{ GetPeer() *mtproto.InputPeer }
type hasToPeer interface{ GetToPeer() *mtproto.InputPeer }

// FrozenInterceptor - rejects sending for frozen accounts, except to support
func (p *Plugin) FrozenInterceptor() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req interface{}, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (interface{}, error) {
		i := strings.LastIndex(info.FullMethod, "/")
		if i < 0 || !frozenBlocked[info.FullMethod[i+1:]] {
			return handler(ctx, req)
		}
		md := metadata.RpcMetadataFromIncoming(ctx)
		if md == nil || md.UserId == 0 {
			return handler(ctx, req)
		}
		p.refresh()
		p.mu.RLock()
		frozen := p.frozen[md.UserId]
		support := p.support
		banned := p.banned
		p.mu.RUnlock()
		var peer *mtproto.InputPeer
		if v, ok := req.(hasToPeer); ok {
			peer = v.GetToPeer()
		} else if v, ok := req.(hasPeer); ok {
			peer = v.GetPeer()
		}
		// a deleted (banned) account cannot be written to
		if peer != nil && peer.GetPredicateName() == mtproto.Predicate_inputPeerUser && banned[peer.GetUserId()] {
			return nil, errPeerDeleted
		}
		if !frozen {
			return handler(ctx, req)
		}
		if peer != nil && peer.GetPredicateName() == mtproto.Predicate_inputPeerUser && support[peer.GetUserId()] {
			return handler(ctx, req) // writing to support is allowed
		}
		logx.WithContext(ctx).Infof("frozen account %d: %s blocked", md.UserId, info.FullMethod)
		return nil, errFrozen
	}
}
