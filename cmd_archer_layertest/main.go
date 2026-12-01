package main

import (
	"fmt"

	"github.com/teamgram/proto/mtproto"
)

func main() {
	for _, n := range []string{"message", "user", "messageService", "updates_difference", "emojiStatusCollectible", "userFull", "dialog", "chat", "channel", "messageMediaPhoto", "photo", "document", "messageActionStarGift", "messageActionStarGiftUnique", "starGift", "starGiftUnique", "messageReplyHeader", "peerSettings", "config", "updateNewMessage", "savedStarGift"} {
		fmt.Printf("%-28s 229=%08x 230=%08x 233=%08x 0=%08x\n", n, uint32(mtproto.GetClazzID(n, 229)), uint32(mtproto.GetClazzID(n, 230)), uint32(mtproto.GetClazzID(n, 233)), uint32(mtproto.GetClazzID(n, 0)))
	}
}
