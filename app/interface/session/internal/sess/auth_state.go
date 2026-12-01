package sess

import "github.com/teamgram/proto/mtproto"

func shouldRefreshAuthState(state int) bool {
	switch state {
	case mtproto.AuthStateNew,
		mtproto.AuthStateWaitInit,
		mtproto.AuthStateUnauthorized:
		return true
	default:
		return false
	}
}

func rpcErrorForAuthState(state int) error {
	switch state {
	case mtproto.AuthStateNew,
		mtproto.AuthStateWaitInit:
		return mtproto.ErrAuthRestart
	case mtproto.AuthStateUnauthorized:
		// ArcherGram: like Telegram - a key without an account gets AUTH_KEY_UNREGISTERED for non-login methods,
		// so the app opens the login screen (AUTH_RESTART made it reconnect forever: "Connecting" / "Updating")
		return mtproto.ErrAuthKeyUnregistered
	default:
		return mtproto.ErrAuthKeyUnregistered
	}
}
