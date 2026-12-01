package service

// The cloud password (two-step verification) and the login email pattern: mtproto.RPCTwoFa served by app/archerpw.

import (
	"context"
	"fmt"

	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/proto/mtproto/rpc/metadata"
	"github.com/teamgram/teamgram-server/app/archermail"
	"github.com/teamgram/teamgram-server/app/archerpw"
	"google.golang.org/grpc/status"
)

func twoFaUser(ctx context.Context) (int64, error) {
	md := metadata.RpcMetadataFromIncoming(ctx)
	if md == nil || md.UserId == 0 {
		return 0, mtproto.ErrAuthKeyUnregistered
	}
	return md.UserId, nil
}

// AccountGetPassword
// account.getPassword#548a30f5 = account.Password;
func (s *Service) AccountGetPassword(ctx context.Context, in *mtproto.TLAccountGetPassword) (*mtproto.Account_Password, error) {
	uid, err := twoFaUser(ctx)
	if err != nil {
		return nil, err
	}
	return archerpw.Password(ctx, uid), nil
}

func (s *Service) AccountGetPasswordSettings(ctx context.Context, in *mtproto.TLAccountGetPasswordSettings) (*mtproto.Account_PasswordSettings, error) {
	uid, err := twoFaUser(ctx)
	if err != nil {
		return nil, err
	}
	return archerpw.Settings(ctx, uid, in.GetPassword())
}

// AccountUpdatePasswordSettings - set / change / remove the password; a new recovery email answers EMAIL_UNCONFIRMED_<len>
func (s *Service) AccountUpdatePasswordSettings(ctx context.Context, in *mtproto.TLAccountUpdatePasswordSettings) (*mtproto.Bool, error) {
	uid, err := twoFaUser(ctx)
	if err != nil {
		return nil, err
	}
	// ArcherGram: like Telegram, a new session cannot change the cloud password or its email for 7 days
	// (setting the first password is always allowed - only an existing one is protected)
	if md := metadata.RpcMetadataFromIncoming(ctx); md != nil && archerpw.Has(ctx, uid) {
		if err := archerpw.FreshPasswordError(ctx, uid, md.PermAuthKeyId); err != nil {
			return nil, err
		}
	}
	email, err := archerpw.Update(ctx, uid, in.GetPassword(), in.GetNewSettings())
	if err != nil {
		return nil, err
	}
	if email != "" {
		return nil, status.Error(mtproto.ErrBadRequest, fmt.Sprintf("EMAIL_UNCONFIRMED_%d", 6))
	}
	return mtproto.BoolTrue, nil
}

func (s *Service) AccountConfirmPasswordEmail(ctx context.Context, in *mtproto.TLAccountConfirmPasswordEmail) (*mtproto.Bool, error) {
	uid, err := twoFaUser(ctx)
	if err != nil {
		return nil, err
	}
	if err = archerpw.ConfirmEmail(ctx, uid, in.GetCode()); err != nil {
		return nil, err
	}
	return mtproto.BoolTrue, nil
}

func (s *Service) AccountResendPasswordEmail(ctx context.Context, in *mtproto.TLAccountResendPasswordEmail) (*mtproto.Bool, error) {
	uid, err := twoFaUser(ctx)
	if err != nil {
		return nil, err
	}
	if err = archerpw.ResendEmail(ctx, uid); err != nil {
		return nil, err
	}
	return mtproto.BoolTrue, nil
}

func (s *Service) AccountCancelPasswordEmail(ctx context.Context, in *mtproto.TLAccountCancelPasswordEmail) (*mtproto.Bool, error) {
	uid, err := twoFaUser(ctx)
	if err != nil {
		return nil, err
	}
	archerpw.CancelEmail(ctx, uid)
	return mtproto.BoolTrue, nil
}

func (s *Service) AccountDeclinePasswordReset(ctx context.Context, in *mtproto.TLAccountDeclinePasswordReset) (*mtproto.Bool, error) {
	uid, err := twoFaUser(ctx)
	if err != nil {
		return nil, err
	}
	archerpw.DeclineReset(ctx, uid)
	return mtproto.BoolTrue, nil
}

var _ = archermail.Pattern
