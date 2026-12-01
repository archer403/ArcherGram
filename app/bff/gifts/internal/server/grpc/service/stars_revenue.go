package service

// Stars revenue screen and top-up options: the client polls these and retried endlessly while they were
// unimplemented (the errors also opened the RPC circuit breaker).

import (
	"context"

	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/proto/mtproto/rpc/metadata"
)

func statsGraphUnavailable() *mtproto.StatsGraph {
	return mtproto.MakeTLStatsGraphError(&mtproto.StatsGraph{Error: "STATS_UNAVAILABLE"}).To_StatsGraph()
}

// PaymentsGetStarsRevenueStats - the user's own balance, withdrawals are not available in ArcherGram
func (s *Service) PaymentsGetStarsRevenueStats(ctx context.Context, in *mtproto.TLPaymentsGetStarsRevenueStats) (*mtproto.Payments_StarsRevenueStats, error) {
	md := metadata.RpcMetadataFromIncoming(ctx)
	owner := peerUserId(md.UserId, in.GetPeer())
	var bal int64
	if owner == md.UserId {
		bal = s.balance(ctx, owner)
	}
	return mtproto.MakeTLPaymentsStarsRevenueStats(&mtproto.Payments_StarsRevenueStats{
		RevenueGraph: statsGraphUnavailable(),
		Status: mtproto.MakeTLStarsRevenueStatus(&mtproto.StarsRevenueStatus{
			WithdrawalEnabled:            false,
			CurrentBalance_STARSAMOUNT:   starsAmount(bal),
			AvailableBalance_STARSAMOUNT: starsAmount(0),
			OverallRevenue_STARSAMOUNT:   starsAmount(0),
			CurrentBalance_INT64:         bal,
		}).To_StarsRevenueStatus(),
		UsdRate: 0.013,
	}).To_Payments_StarsRevenueStats(), nil
}

// PaymentsGetStarsTopupOptions - Stars are not sold for money in ArcherGram
func (s *Service) PaymentsGetStarsTopupOptions(ctx context.Context, in *mtproto.TLPaymentsGetStarsTopupOptions) (*mtproto.Vector_StarsTopupOption, error) {
	return &mtproto.Vector_StarsTopupOption{Datas: []*mtproto.StarsTopupOption{}}, nil
}
