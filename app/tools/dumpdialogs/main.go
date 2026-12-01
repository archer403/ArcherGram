// dumpdialogs - debugging tool: asks bff for messages.getDialogs of a user and writes the layer-encoded reply
package main

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/teamgram/marmota/pkg/net/rpcx"
	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/proto/mtproto/rpc/metadata"
	"github.com/zeromicro/go-zero/zrpc"
)

func main() {
	uid, _ := strconv.ParseInt(os.Args[1], 10, 64)
	perm, _ := strconv.ParseInt(os.Args[2], 10, 64)
	cli := rpcx.GetCachedRpcClient(zrpc.RpcClientConf{Endpoints: []string{"127.0.0.1:20010"}, NonBlock: true, Timeout: 10000})
	md := &metadata.RpcMetadata{UserId: uid, AuthId: perm, PermAuthKeyId: perm, Layer: 230, Client: "android", Langpack: "android", LangCode: "ru", ServerId: "dump", ReceiveTime: time.Now().Unix()}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ctx2, _ := metadata.RpcMetadataToOutgoing(ctx, md)
	if len(os.Args) > 4 && os.Args[4] == "file" {
		pid, _ := strconv.ParseInt(os.Args[5], 10, 64)
		loc := mtproto.MakeTLInputPeerPhotoFileLocation(&mtproto.InputFileLocation{Peer: mtproto.MakeTLInputPeerSelf(nil).To_InputPeer(), PhotoId: pid}).To_InputFileLocation()
		q := &mtproto.TLUploadGetFile{Constructor: mtproto.CRC32_upload_getFile_be5335be, Location: loc, Limit: 65536}
		r := new(mtproto.Upload_File)
		if err := cli.Conn().Invoke(ctx2, "/mtproto.RPCFiles/upload_getFile", q, r); err != nil {
			fmt.Println("getFile error:", err)
			os.Exit(1)
		}
		fmt.Println("getFile OK bytes:", len(r.GetBytes()), r.GetType().GetPredicateName())
		return
	}
	if len(os.Args) > 4 && os.Args[4] == "top" {
		r := new(mtproto.Contacts_TopPeers)
		q := &mtproto.TLContactsGetTopPeers{Constructor: mtproto.CRC32_contacts_getTopPeers, Correspondents: true, BotsInline: true, Limit: 20}
		if err := cli.Conn().Invoke(ctx2, "/mtproto.RPCContacts/contacts_getTopPeers", q, r); err != nil {
			fmt.Println("invoke:", err)
			os.Exit(1)
		}
		for _, c := range r.GetCategories() {
			fmt.Println("category", c.GetCategory().GetPredicateName(), c.GetCount())
		}
		for _, u := range r.GetUsers() {
			fmt.Println("user", u.GetId(), u.GetUsername().GetValue(), u.GetBot())
		}
		x := mtproto.NewEncodeBuf(1 << 14)
		fmt.Println("encode err:", r.Encode(x, 230), "bytes", len(x.GetBuf()))
		os.WriteFile(os.Args[3], x.GetBuf(), 0644)
		return
	}
	req := &mtproto.TLMessagesGetDialogs{Constructor: mtproto.CRC32_messages_getDialogs, ExcludePinned: true, OffsetPeer: mtproto.MakeTLInputPeerEmpty(nil).To_InputPeer(), Limit: 100}
	reply := new(mtproto.Messages_Dialogs)
	if err := cli.Conn().Invoke(ctx2, "/mtproto.RPCDialogs/messages_getDialogs", req, reply); err != nil {
		fmt.Println("invoke:", err)
		os.Exit(1)
	}
	x := mtproto.NewEncodeBuf(1 << 16)
	if err := reply.Encode(x, 230); err != nil {
		fmt.Println("encode:", err)
	}
	os.WriteFile(os.Args[3], x.GetBuf(), 0644)
	fmt.Println("bytes:", len(x.GetBuf()))
}
