package config

import (
	kafka "github.com/teamgram/marmota/pkg/mq"
	"github.com/teamgram/marmota/pkg/stores/sqlx"
	"github.com/zeromicro/go-zero/zrpc"
)

type Config struct {
	zrpc.RpcServerConf
	UserClient zrpc.RpcClientConf
	MsgClient  zrpc.RpcClientConf
	AuthsessionClient zrpc.RpcClientConf      `json:",optional"`
	MediaClient       zrpc.RpcClientConf      `json:",optional"`
	SyncClient        *kafka.KafkaProducerConf `json:",optional"`
	Mysql      sqlx.Config
	Minio      MinioConf
}

// MinioConf - where the GiftChanges animations are cached (the dfs "documents" bucket)
type MinioConf struct {
	Endpoint        string `json:",optional"`
	AccessKeyID     string `json:",optional"`
	SecretAccessKey string `json:",optional"`
	Bucket          string `json:",default=documents"`
}
