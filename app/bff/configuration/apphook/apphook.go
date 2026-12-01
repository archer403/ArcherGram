// Package apphook lets another bff module answer help.getAppUpdate (ArcherGram: updates published by the owner).
package apphook

import (
	"context"

	"github.com/teamgram/proto/mtproto"
)

// GetAppUpdate is set by the gifts module at start; nil = "no update"
var GetAppUpdate func(ctx context.Context) (*mtproto.Help_AppUpdate, error)

// AppConfigExtra - extra string keys of help.getAppConfig for this user (ArcherGram: the admin panel link)
var AppConfigExtra func(ctx context.Context, userId int64) map[string]interface{}

// GetSupport answers help.getSupport (ArcherGram: the "Volunteer Support" account, set by the gifts module)
var GetSupport func(ctx context.Context, userId int64) (*mtproto.Help_Support, error)

// BotMenuButton - the menu button of a bot (ArcherGram: BotFather's mini app, bots' own mini apps), nil = default
var BotMenuButton func(ctx context.Context, botId int64) *mtproto.BotMenuButton

// UsernameTaken - set by the gifts service: the name is a collectible username of another account
// (account.checkUsername / account.updateUsername refuse it)
var UsernameTaken func(ctx context.Context, name string, userId int64) bool

// Channels (set by the gifts service): the messages / dialogs / updates modules hand channel peers over
var (
	ChannelSendMessage      func(ctx context.Context, in *mtproto.TLMessagesSendMessage) (*mtproto.Updates, error)
	ChannelSendMedia        func(ctx context.Context, in *mtproto.TLMessagesSendMedia) (*mtproto.Updates, error)
	ChannelGetHistory       func(ctx context.Context, in *mtproto.TLMessagesGetHistory) (*mtproto.Messages_Messages, error)
	ChannelEditMessage      func(ctx context.Context, in *mtproto.TLMessagesEditMessage) (*mtproto.Updates, error)
	ChannelGetMessagesViews func(ctx context.Context, in *mtproto.TLMessagesGetMessagesViews) (*mtproto.Messages_MessageViews, error)
	ChannelDifference       func(ctx context.Context, in *mtproto.TLUpdatesGetChannelDifference) (*mtproto.Updates_ChannelDifference, error)
	ChannelExportInvite     func(ctx context.Context, in *mtproto.TLMessagesExportChatInvite) (*mtproto.ExportedChatInvite, error)
	// ChannelDialogs - the channels of a user for messages.getDialogs / getPeerDialogs (ids == nil: all)
	ChannelDialogs func(ctx context.Context, userId int64, ids []int64) ([]*mtproto.Dialog, []*mtproto.Message, []*mtproto.Chat, []*mtproto.User)
)

// channel usernames / resolving channels (bff gifts service)
var ChannelCheckUsername func(ctx context.Context, userId, channelId int64, username string) (bool, error)
var ChannelUpdateUsername func(ctx context.Context, userId, channelId int64, username string) (bool, error)
var ChannelChats func(ctx context.Context, userId int64, ids ...int64) []*mtproto.Chat

// messages.search inside a channel
var ChannelSearch func(ctx context.Context, in *mtproto.TLMessagesSearch) (*mtproto.Messages_Messages, error)

// forwarding from / to channels, channel about
var ChannelMessagesById func(ctx context.Context, userId, channelId int64, ids []int32) ([]*mtproto.MessageBox, error)
var ChannelPostForwarded func(ctx context.Context, userId, channelId int64, msgs []*mtproto.Message, randomIds []int64) (*mtproto.Updates, error)
var ChannelEditAbout func(ctx context.Context, userId, channelId int64, about string) (bool, error)
