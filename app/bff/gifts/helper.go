// ArcherGram: Star gifts, Stars balance and gift payments for the Telegram client.
// Teamgram has no payments module, so this one answers payments.getStarGifts, payments.getStarsStatus,
// payments.getPaymentForm (inputInvoiceStarGift), payments.sendStarsForm and payments.getSavedStarGifts.
package gifts_helper

import (
	"github.com/teamgram/teamgram-server/app/bff/gifts/internal/config"
	"github.com/teamgram/teamgram-server/app/bff/gifts/internal/server/grpc/service"
	"github.com/teamgram/teamgram-server/app/bff/gifts/internal/svc"
)

type (
	Config    = config.Config
	MinioConf = config.MinioConf
)

func New(c Config) *service.Service {
	return service.New(svc.NewServiceContext(c))
}
