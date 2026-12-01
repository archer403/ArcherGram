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
