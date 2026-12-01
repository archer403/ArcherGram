package dao

import (
	kafka "github.com/teamgram/marmota/pkg/mq"
	sync_client "github.com/teamgram/teamgram-server/app/messenger/sync/client"
	authsession_client "github.com/teamgram/teamgram-server/app/service/authsession/client"
	"github.com/teamgram/marmota/pkg/net/rpcx"
	"github.com/teamgram/marmota/pkg/stores/sqlx"
	"github.com/teamgram/teamgram-server/app/bff/gifts/internal/config"
	msg_client "github.com/teamgram/teamgram-server/app/messenger/msg/msg/client"
	user_client "github.com/teamgram/teamgram-server/app/service/biz/user/client"
	media_client "github.com/teamgram/teamgram-server/app/service/media/client"
)

type Dao struct {
	user_client.UserClient
	msg_client.MsgClient
	authsession_client.AuthsessionClient
	sync_client.SyncClient
	MediaClient media_client.MediaClient
	DB *sqlx.DB
}

func New(c config.Config) *Dao {
	d := &Dao{
		UserClient: user_client.NewUserClient(rpcx.GetCachedRpcClient(c.UserClient)),
		MsgClient:  msg_client.NewMsgClient(rpcx.GetCachedRpcClient(c.MsgClient)),
		DB:         sqlx.NewMySQL(&c.Mysql),
	}
	if len(c.AuthsessionClient.Etcd.Hosts) > 0 || len(c.AuthsessionClient.Endpoints) > 0 {
		d.AuthsessionClient = authsession_client.NewAuthsessionClient(rpcx.GetCachedRpcClient(c.AuthsessionClient))
	}
	if len(c.MediaClient.Etcd.Hosts) > 0 || len(c.MediaClient.Endpoints) > 0 {
		d.MediaClient = media_client.NewMediaClient(rpcx.GetCachedRpcClient(c.MediaClient))
	}
	if c.SyncClient != nil {
		d.SyncClient = sync_client.NewSyncMqClient(kafka.MustKafkaProducer(c.SyncClient))
	}
	return d
}
