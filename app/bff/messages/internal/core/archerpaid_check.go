package core

import (
	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/teamgram-server/app/archerpaid"

	"google.golang.org/grpc/status"
)

// archerPaidCheck - "Messages for Stars": a message to a user who asked a price is sent only if the sender agreed to
// pay it (allow_paid_stars) and has the Stars; the Stars go to the recipient. Contacts and the free-sending
// exceptions write for free. Returns ALLOW_PAYMENT_REQUIRED_<price> so the app asks the sender to confirm the payment.
func (c *MessagesCore) archerPaidCheck(peer *mtproto.PeerUtil, allowStars int64) error {
	if peer == nil || !peer.IsUser() || peer.PeerId == c.MD.UserId {
		return nil
	}
	need := archerpaid.Required(c.ctx, c.MD.UserId, peer.PeerId)
	if need <= 0 {
		return nil
	}
	if allowStars < need {
		return status.Errorf(mtproto.ErrForbidden, "ALLOW_PAYMENT_REQUIRED_%d", need)
	}
	return archerpaid.Charge(c.ctx, c.MD.UserId, peer.PeerId, need)
}
