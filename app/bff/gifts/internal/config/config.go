package config

import (
	"github.com/teamgram/marmota/pkg/stores/sqlx"
	"github.com/zeromicro/go-zero/zrpc"
)

type Config struct {
	zrpc.RpcServerConf
	UserClient zrpc.RpcClientConf
	MsgClient  zrpc.RpcClientConf
	Mysql      sqlx.Config
}
