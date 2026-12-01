package service

// "Service notifications" (the ArcherGram account 777000) controlled from the admin panel:
// a message to one user or to everybody, and the account's name / bio.

import (
	"context"
	"fmt"
	"math/rand"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/proto/mtproto/rpc/metadata"
	msgpb "github.com/teamgram/teamgram-server/app/messenger/msg/msg/msg"
	userpb "github.com/teamgram/teamgram-server/app/service/biz/user/user"
	"github.com/zeromicro/go-zero/core/logx"
)

func u16len(s string) int32 { return int32(len(utf16.Encode([]rune(s)))) }

// serviceMessage - optional bold title on the first line, then the text
func serviceMessage(toUserId int64, title, text string) *mtproto.Message {
	title, text = strings.TrimSpace(title), strings.TrimSpace(text)
	body := text
	entities := []*mtproto.MessageEntity{}
	if title != "" {
		body = title + "\n\n" + text
		entities = append(entities, mtproto.MakeTLMessageEntityBold(&mtproto.MessageEntity{Offset: 0, Length: u16len(title)}).To_MessageEntity())
	}
	return mtproto.MakeTLMessage(&mtproto.Message{
		Out:      true,
		Date:     int32(time.Now().Unix()),
		FromId:   mtproto.MakePeerUser(systemUserId),
		PeerId:   mtproto.MakeTLPeerUser(&mtproto.Peer{UserId: toUserId}).To_Peer(),
		Message:  body,
		Entities: entities,
	}).To_Message()
}

func (s *Service) sendServiceMessage(ctx context.Context, toUserId int64, title, text string) error {
	_, err := s.svcCtx.Dao.MsgClient.MsgPushUserMessage(ctx, &msgpb.TLMsgPushUserMessage{
		UserId:    systemUserId,
		AuthKeyId: 0,
		PeerType:  mtproto.PEER_USER,
		PeerId:    toUserId,
		PushType:  1,
		Message: msgpb.MakeTLOutboxMessage(&msgpb.OutboxMessage{
			RandomId: rand.Int63(),
			Message:  serviceMessage(toUserId, title, text),
		}).To_OutboxMessage(),
	})
	return err
}

// broadcast - to every active account, in the background; returns how many will get it
func (s *Service) broadcast(ctx context.Context, adminId int64, title, text string) (int, error) {
	var ids []struct {
		Id int64 `db:"id"`
	}
	if err := s.db().QueryRowsPartial(ctx, &ids, "select id from users where deleted = 0 and is_bot = 0 and id <> ?", systemUserId); err != nil {
		return 0, err
	}
	_, _ = s.db().Exec(ctx, "insert into archer_service_log(admin_id, target, title, text, date) values (?, 0, ?, ?, ?)", adminId, title, text, time.Now().Unix())
	go func() {
		bg := context.Background()
		sent := 0
		for _, v := range ids {
			if err := s.sendServiceMessage(bg, v.Id, title, text); err != nil {
				logx.Errorf("broadcast to %d: %v", v.Id, err)
				continue
			}
			sent++
			time.Sleep(50 * time.Millisecond)
		}
		logx.Infof("service broadcast by %d: %d of %d delivered", adminId, sent, len(ids))
	}()
	return len(ids), nil
}

func (s *Service) notifyOne(ctx context.Context, adminId, uid int64, title, text string) error {
	if strings.TrimSpace(text) == "" {
		return fmt.Errorf("пустое сообщение")
	}
	if err := s.sendServiceMessage(ctx, uid, title, text); err != nil {
		return err
	}
	_, _ = s.db().Exec(ctx, "insert into archer_service_log(admin_id, target, title, text, date) values (?, ?, ?, ?, ?)", adminId, uid, title, text, time.Now().Unix())
	return nil
}

func (s *Service) setServiceProfile(ctx context.Context, firstName, about string) error {
	firstName = strings.TrimSpace(firstName)
	if firstName == "" || len([]rune(firstName)) > 64 {
		return fmt.Errorf("имя от 1 до 64 символов")
	}
	if _, err := s.svcCtx.Dao.UserClient.UserUpdateFirstAndLastName(ctx, &userpb.TLUserUpdateFirstAndLastName{UserId: systemUserId, FirstName: firstName}); err != nil {
		return err
	}
	if len([]rune(about)) > 140 {
		return fmt.Errorf("описание до 140 символов")
	}
	_, err := s.svcCtx.Dao.UserClient.UserUpdateAbout(ctx, &userpb.TLUserUpdateAbout{UserId: systemUserId, About: about})
	return err
}

// ---------------------------------------------------------------- balances on profiles

// peerBalance - payments.getStarsStatus for another user's profile: their own balance, no history
func (s *Service) peerBalance(ctx context.Context, in *mtproto.TLPaymentsGetStarsStatus) (*mtproto.Payments_StarsStatus, bool) {
	md := metadata.RpcMetadataFromIncoming(ctx)
	p := in.GetPeer()
	if p == nil || p.GetPredicateName() != mtproto.Predicate_inputPeerUser || p.GetUserId() == md.UserId || p.GetUserId() == 0 {
		return nil, false
	}
	uid := p.GetUserId()
	var bal *mtproto.StarsAmount
	if in.GetTon() {
		bal = tonAmount(s.tonBalance(ctx, uid))
	} else {
		b := s.balance(ctx, uid)
		if s.isOwner(ctx, uid) {
			b = ownerUnlimited
		}
		bal = starsAmount(b)
	}
	return mtproto.MakeTLPaymentsStarsStatus(&mtproto.Payments_StarsStatus{
		Balance_STARSAMOUNT: bal,
		History:             []*mtproto.StarsTransaction{},
		Chats:               []*mtproto.Chat{},
		Users:               []*mtproto.User{},
	}).To_Payments_StarsStatus(), true
}
