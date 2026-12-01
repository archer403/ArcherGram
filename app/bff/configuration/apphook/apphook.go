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
