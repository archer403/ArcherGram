package service

// Sticker / custom emoji API for the ArcherGram app (messages.getStickerSet, getAllStickers, getEmojiStickers,
// featured, install, search, ...). Every published set is installed for everybody by default; a user can remove
// a set (it then shows in "featured" again). Custom emoji are premium emoji, like in Telegram: the app lets only
// Premium users send them.

import (
	"strings"
	"context"
	"fmt"
	"hash/fnv"
	"strconv"
	"time"

	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/proto/mtproto/rpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

var errStickerSetInvalid = status.Error(mtproto.ErrBadRequest, "STICKERSET_INVALID")

type stickerSetDO struct {
	Id         int64  `db:"id"`
	AccessHash int64  `db:"access_hash"`
	ShortName  string `db:"short_name"`
	Title      string `db:"title"`
	Kind       string `db:"kind"`
	Animated   bool   `db:"animated"`
	Videos     bool   `db:"videos"`
	Count      int32  `db:"count"`
	Created    int32  `db:"created"`
}

type stickerDO struct {
	DocId     int64  `db:"doc_id"`
	SetId     int64  `db:"set_id"`
	Emoji     string `db:"emoji"`
	Mime      string `db:"mime"`
	W         int32  `db:"w"`
	H         int32  `db:"h"`
	Size      int64  `db:"size"`
	Created   int32  `db:"created"`
	TextColor bool   `db:"text_color"`
}

const setCols = "id, access_hash, short_name, title, kind, animated, videos, count, created"
const stickerCols = "doc_id, set_id, emoji, mime, w, h, size, created, text_color"

func inputSetID(st *stickerSetDO) *mtproto.InputStickerSet {
	return mtproto.MakeTLInputStickerSetID(&mtproto.InputStickerSet{Id: st.Id, AccessHash: st.AccessHash}).To_InputStickerSet()
}

func (s *Service) stickerDocument(d *stickerDO, set *stickerSetDO) *mtproto.Document {
	attrs := []*mtproto.DocumentAttribute{}
	w, h := d.W, d.H
	if w == 0 {
		w, h = 512, 512
	}
	fname := "sticker.webp"
	switch d.Mime {
	case "video/webm":
		fname = "sticker.webm"
		attrs = append(attrs, mtproto.MakeTLDocumentAttributeVideo(&mtproto.DocumentAttribute{W: w, H: h, Duration: 3, Duration_FLOAT64: 3, Duration_INT32: 3}).To_DocumentAttribute())
	case "application/x-tgsticker":
		fname = "sticker.tgs"
		attrs = append(attrs, mtproto.MakeTLDocumentAttributeImageSize(&mtproto.DocumentAttribute{W: w, H: h}).To_DocumentAttribute())
	default:
		attrs = append(attrs, mtproto.MakeTLDocumentAttributeImageSize(&mtproto.DocumentAttribute{W: w, H: h}).To_DocumentAttribute())
	}
	if set != nil && set.Kind == "emoji" {
		attrs = append(attrs, mtproto.MakeTLDocumentAttributeCustomEmoji(&mtproto.DocumentAttribute{
			Free: false, Alt: d.Emoji, Stickerset: inputSetID(set), TextColor: d.TextColor,
		}).To_DocumentAttribute())
	} else {
		var ss *mtproto.InputStickerSet
		if set != nil {
			ss = inputSetID(set)
		} else {
			ss = mtproto.MakeTLInputStickerSetEmpty(nil).To_InputStickerSet()
		}
		attrs = append(attrs, mtproto.MakeTLDocumentAttributeSticker(&mtproto.DocumentAttribute{Alt: d.Emoji, Stickerset: ss}).To_DocumentAttribute())
	}
	attrs = append(attrs, mtproto.MakeTLDocumentAttributeFilename(&mtproto.DocumentAttribute{FileName: fname}).To_DocumentAttribute())
	return mtproto.MakeTLDocument(&mtproto.Document{
		Id: d.DocId, AccessHash: int64(storageUnknown)<<32 | int64(d.DocId&0x7fffffff), FileReference: []byte{},
		Date: d.Created, MimeType: d.Mime, Size2: d.Size, Size2_INT32: int32(d.Size), Size2_INT64: d.Size, DcId: 1,
		Attributes: attrs, Thumbs: tgsThumbs(d.Mime),
	}).To_Document()
}

func (s *Service) loadSet(ctx context.Context, where string, arg interface{}) *stickerSetDO {
	st := &stickerSetDO{}
	if err := s.db().QueryRowPartial(ctx, st, "select "+setCols+" from archer_sticker_sets where published = 1 and "+where+" limit 1", arg); err != nil {
		return nil
	}
	return st
}

func (s *Service) setStickers(ctx context.Context, setId int64) []stickerDO {
	var list []stickerDO
	_ = s.db().QueryRowsPartial(ctx, &list, "select "+stickerCols+" from archer_stickers where set_id = ? order by pos", setId)
	return list
}

func setHash(ids []int64) int32 {
	h := fnv.New32a()
	for _, id := range ids {
		h.Write([]byte(strconv.FormatInt(id, 36)))
	}
	return int32(h.Sum32() & 0x7fffffff)
}

func (s *Service) makeSet(ctx context.Context, st *stickerSetDO, installedDate int32) *mtproto.StickerSet {
	docs := s.setStickers(ctx, st.Id)
	ids := make([]int64, 0, len(docs))
	for _, d := range docs {
		ids = append(ids, d.DocId)
	}
	set := &mtproto.StickerSet{
		Id: st.Id, AccessHash: st.AccessHash, Title: st.Title, ShortName: st.ShortName,
		Count: int32(len(docs)), Hash: setHash(ids), Animated: st.Animated, Videos: st.Videos,
		Emojis: st.Kind == "emoji", Masks: st.Kind == "mask", Thumbs: []*mtproto.PhotoSize{},
	}
	if len(docs) > 0 {
		set.ThumbDocumentId = wrapperspb.Int64(docs[0].DocId)
		set.TextColor = st.Kind == "emoji" && docs[0].TextColor
	}
	if installedDate > 0 {
		set.InstalledDate = wrapperspb.Int32(installedDate)
	}
	return mtproto.MakeTLStickerSet(set).To_StickerSet()
}

func (s *Service) stickerSetFull(ctx context.Context, st *stickerSetDO, userId int64) *mtproto.Messages_StickerSet {
	docs := s.setStickers(ctx, st.Id)
	packs := map[string][]int64{}
	order := []string{}
	documents := make([]*mtproto.Document, 0, len(docs))
	for i := range docs {
		documents = append(documents, s.stickerDocument(&docs[i], st))
		for _, e := range splitEmoji(docs[i].Emoji) {
			if _, ok := packs[e]; !ok {
				order = append(order, e)
			}
			packs[e] = append(packs[e], docs[i].DocId)
		}
	}
	sp := make([]*mtproto.StickerPack, 0, len(order))
	for _, e := range order {
		sp = append(sp, mtproto.MakeTLStickerPack(&mtproto.StickerPack{Emoticon: e, Documents: packs[e]}).To_StickerPack())
	}
	inst := int32(0)
	if s.setInstalled(ctx, userId, st.Id) {
		inst = st.Created
	}
	return mtproto.MakeTLMessagesStickerSet(&mtproto.Messages_StickerSet{
		Set: s.makeSet(ctx, st, inst), Packs: sp, Keywords: []*mtproto.StickerKeyword{}, Documents: documents,
	}).To_Messages_StickerSet()
}

// splitEmoji - Bot API gives one emoji per sticker (may be a multi-codepoint emoji): keep it whole
func splitEmoji(e string) []string {
	e = strings.TrimSpace(e)
	if e == "" {
		return nil
	}
	return []string{e}
}

func (s *Service) setInstalled(ctx context.Context, userId, setId int64) bool {
	var r struct {
		C int32 `db:"c"`
	}
	_ = s.db().QueryRowPartial(ctx, &r, "select count(*) c from archer_user_sticker_removed where user_id = ? and set_id = ?", userId, setId)
	return r.C == 0
}

func (s *Service) installedSets(ctx context.Context, userId int64, kind string) []stickerSetDO {
	var list []stickerSetDO
	_ = s.db().QueryRowsPartial(ctx, &list, "select "+setCols+" from archer_sticker_sets where published = 1 and kind = ? and id not in (select set_id from archer_user_sticker_removed where user_id = ?) order by created, id", kind, userId)
	return list
}

func (s *Service) allStickers(ctx context.Context, kind string) *mtproto.Messages_AllStickers {
	md := metadata.RpcMetadataFromIncoming(ctx)
	list := s.installedSets(ctx, md.UserId, kind)
	sets := make([]*mtproto.StickerSet, 0, len(list))
	ids := []int64{}
	for i := range list {
		sets = append(sets, s.makeSet(ctx, &list[i], list[i].Created))
		ids = append(ids, list[i].Id, int64(list[i].Count))
	}
	return mtproto.MakeTLMessagesAllStickers(&mtproto.Messages_AllStickers{Hash: int64(setHash(ids)), Sets: sets}).To_Messages_AllStickers()
}

func (s *Service) covered(ctx context.Context, st *stickerSetDO, userId int64) *mtproto.StickerSetCovered {
	docs := s.setStickers(ctx, st.Id)
	inst := int32(0)
	if s.setInstalled(ctx, userId, st.Id) {
		inst = st.Created
	}
	set := s.makeSet(ctx, st, inst)
	if st.Kind == "emoji" {
		covers := []*mtproto.Document{}
		for i := 0; i < len(docs) && i < 5; i++ {
			covers = append(covers, s.stickerDocument(&docs[i], st))
		}
		return mtproto.MakeTLStickerSetFullCovered(&mtproto.StickerSetCovered{
			Set: set, Packs: []*mtproto.StickerPack{}, Keywords: []*mtproto.StickerKeyword{}, Documents: covers,
		}).To_StickerSetCovered()
	}
	if len(docs) > 0 {
		return mtproto.MakeTLStickerSetCovered(&mtproto.StickerSetCovered{Set: set, Cover: s.stickerDocument(&docs[0], st)}).To_StickerSetCovered()
	}
	return mtproto.MakeTLStickerSetNoCovered(&mtproto.StickerSetCovered{Set: set}).To_StickerSetCovered()
}

func (s *Service) featured(ctx context.Context, kind string) *mtproto.Messages_FeaturedStickers {
	md := metadata.RpcMetadataFromIncoming(ctx)
	var list []stickerSetDO
	_ = s.db().QueryRowsPartial(ctx, &list, "select "+setCols+" from archer_sticker_sets where published = 1 and kind = ? order by created desc limit 40", kind)
	sets := make([]*mtproto.StickerSetCovered, 0, len(list))
	ids := []int64{}
	for i := range list {
		sets = append(sets, s.covered(ctx, &list[i], md.UserId))
		ids = append(ids, list[i].Id)
	}
	return mtproto.MakeTLMessagesFeaturedStickers(&mtproto.Messages_FeaturedStickers{
		Count: int32(len(sets)), Hash: int64(setHash(ids)), Sets: sets, Unread: []int64{},
	}).To_Messages_FeaturedStickers()
}

// findSet - InputStickerSet -> our set; a short name we do not have yet is queued for import
func (s *Service) findSet(ctx context.Context, in *mtproto.InputStickerSet) *stickerSetDO {
	switch in.GetPredicateName() {
	case mtproto.Predicate_inputStickerSetAnimatedEmoji:
		return s.loadSet(ctx, "short_name = ?", "AnimatedEmojies")
	case mtproto.Predicate_inputStickerSetAnimatedEmojiAnimations:
		return s.loadSet(ctx, "short_name = ?", "EmojiAnimations")
	case mtproto.Predicate_inputStickerSetID:
		return s.loadSet(ctx, "id = ?", in.GetId())
	case mtproto.Predicate_inputStickerSetShortName:
		name := setNameFromLink(in.GetShortName())
		if st := s.loadSet(ctx, "short_name = ?", name); st != nil {
			return st
		}
		s.queueSticker(ctx, "set", name)
	}
	return nil
}

// ---------------------------------------------------------------- RPCStickers

func (s *Service) MessagesGetStickerSet(ctx context.Context, in *mtproto.TLMessagesGetStickerSet) (*mtproto.Messages_StickerSet, error) {
	st := s.findSet(ctx, in.GetStickerset())
	if st == nil {
		return nil, errStickerSetInvalid
	}
	return s.stickerSetFull(ctx, st, metadata.RpcMetadataFromIncoming(ctx).UserId), nil
}

func (s *Service) MessagesGetAllStickers(ctx context.Context, in *mtproto.TLMessagesGetAllStickers) (*mtproto.Messages_AllStickers, error) {
	return s.allStickers(ctx, "regular"), nil
}

func (s *Service) MessagesGetEmojiStickers(ctx context.Context, in *mtproto.TLMessagesGetEmojiStickers) (*mtproto.Messages_AllStickers, error) {
	return s.allStickers(ctx, "emoji"), nil
}

func (s *Service) MessagesGetMaskStickers(ctx context.Context, in *mtproto.TLMessagesGetMaskStickers) (*mtproto.Messages_AllStickers, error) {
	return s.allStickers(ctx, "mask"), nil
}

func (s *Service) MessagesGetFeaturedStickers(ctx context.Context, in *mtproto.TLMessagesGetFeaturedStickers) (*mtproto.Messages_FeaturedStickers, error) {
	return s.featured(ctx, "regular"), nil
}

func (s *Service) MessagesGetFeaturedEmojiStickers(ctx context.Context, in *mtproto.TLMessagesGetFeaturedEmojiStickers) (*mtproto.Messages_FeaturedStickers, error) {
	return s.featured(ctx, "emoji"), nil
}

func (s *Service) MessagesGetOldFeaturedStickers(ctx context.Context, in *mtproto.TLMessagesGetOldFeaturedStickers) (*mtproto.Messages_FeaturedStickers, error) {
	return mtproto.MakeTLMessagesFeaturedStickers(&mtproto.Messages_FeaturedStickers{Sets: []*mtproto.StickerSetCovered{}, Unread: []int64{}}).To_Messages_FeaturedStickers(), nil
}

func (s *Service) MessagesReadFeaturedStickers(ctx context.Context, in *mtproto.TLMessagesReadFeaturedStickers) (*mtproto.Bool, error) {
	return mtproto.BoolTrue, nil
}

func (s *Service) MessagesInstallStickerSet(ctx context.Context, in *mtproto.TLMessagesInstallStickerSet) (*mtproto.Messages_StickerSetInstallResult, error) {
	md := metadata.RpcMetadataFromIncoming(ctx)
	st := s.findSet(ctx, in.GetStickerset())
	if st == nil {
		return nil, errStickerSetInvalid
	}
	_, _ = s.db().Exec(ctx, "delete from archer_user_sticker_removed where user_id = ? and set_id = ?", md.UserId, st.Id)
	return mtproto.MakeTLMessagesStickerSetInstallResultSuccess(nil).To_Messages_StickerSetInstallResult(), nil
}

func (s *Service) removeSet(ctx context.Context, userId, setId int64) {
	_, _ = s.db().Exec(ctx, "insert ignore into archer_user_sticker_removed(user_id, set_id, date) values (?, ?, ?)", userId, setId, time.Now().Unix())
}

func (s *Service) MessagesUninstallStickerSet(ctx context.Context, in *mtproto.TLMessagesUninstallStickerSet) (*mtproto.Bool, error) {
	md := metadata.RpcMetadataFromIncoming(ctx)
	if st := s.findSet(ctx, in.GetStickerset()); st != nil {
		s.removeSet(ctx, md.UserId, st.Id)
	}
	return mtproto.BoolTrue, nil
}

func (s *Service) MessagesToggleStickerSets(ctx context.Context, in *mtproto.TLMessagesToggleStickerSets) (*mtproto.Bool, error) {
	md := metadata.RpcMetadataFromIncoming(ctx)
	for _, ss := range in.GetStickersets() {
		if st := s.findSet(ctx, ss); st != nil {
			if in.GetUninstall() || in.GetArchive() {
				s.removeSet(ctx, md.UserId, st.Id)
			} else if in.GetUnarchive() {
				_, _ = s.db().Exec(ctx, "delete from archer_user_sticker_removed where user_id = ? and set_id = ?", md.UserId, st.Id)
			}
		}
	}
	return mtproto.BoolTrue, nil
}

func (s *Service) MessagesReorderStickerSets(ctx context.Context, in *mtproto.TLMessagesReorderStickerSets) (*mtproto.Bool, error) {
	return mtproto.BoolTrue, nil
}

func (s *Service) MessagesGetArchivedStickers(ctx context.Context, in *mtproto.TLMessagesGetArchivedStickers) (*mtproto.Messages_ArchivedStickers, error) {
	return mtproto.MakeTLMessagesArchivedStickers(&mtproto.Messages_ArchivedStickers{Sets: []*mtproto.StickerSetCovered{}}).To_Messages_ArchivedStickers(), nil
}

// MessagesGetStickers - stickers for an emoji typed in the message box (installed sets)
func (s *Service) MessagesGetStickers(ctx context.Context, in *mtproto.TLMessagesGetStickers) (*mtproto.Messages_Stickers, error) {
	md := metadata.RpcMetadataFromIncoming(ctx)
	// ArcherGram: the greeting of an empty chat ("👋⭐"): animated waving stickers from the published packs
	// (emoji packs too - their TGS animations scale like stickers). Sent as plain stickers, the app picks one at random.
	if strings.HasPrefix(in.GetEmoticon(), "👋") {
		var wave []stickerDO
		_ = s.db().QueryRowsPartial(ctx, &wave, "select "+stickerCols+" from archer_stickers where emoji like ? and mime = 'application/x-tgsticker' and set_id in (select id from archer_sticker_sets where published = 1 and kind in ('regular', 'emoji')) limit 60", "%👋%")
		docs := make([]*mtproto.Document, 0, len(wave))
		for i := range wave {
			docs = append(docs, s.stickerDocument(&wave[i], nil))
		}
		return mtproto.MakeTLMessagesStickers(&mtproto.Messages_Stickers{Stickers: docs}).To_Messages_Stickers(), nil
	}
	var list []stickerDO
	_ = s.db().QueryRowsPartial(ctx, &list, "select "+stickerCols+" from archer_stickers where emoji = ? and set_id in (select id from archer_sticker_sets where published = 1 and kind = 'regular' and id not in (select set_id from archer_user_sticker_removed where user_id = ?)) limit 60", in.GetEmoticon(), md.UserId)
	docs := make([]*mtproto.Document, 0, len(list))
	for i := range list {
		st := s.loadSet(ctx, "id = ?", list[i].SetId)
		docs = append(docs, s.stickerDocument(&list[i], st))
	}
	return mtproto.MakeTLMessagesStickers(&mtproto.Messages_Stickers{Stickers: docs}).To_Messages_Stickers(), nil
}

func (s *Service) searchSets(ctx context.Context, q, kind string) *mtproto.Messages_FoundStickerSets {
	md := metadata.RpcMetadataFromIncoming(ctx)
	var list []stickerSetDO
	like := "%" + strings.TrimSpace(q) + "%"
	_ = s.db().QueryRowsPartial(ctx, &list, "select "+setCols+" from archer_sticker_sets where published = 1 and kind = ? and (title like ? or short_name like ?) limit 30", kind, like, like)
	sets := make([]*mtproto.StickerSetCovered, 0, len(list))
	for i := range list {
		sets = append(sets, s.covered(ctx, &list[i], md.UserId))
	}
	return mtproto.MakeTLMessagesFoundStickerSets(&mtproto.Messages_FoundStickerSets{Sets: sets}).To_Messages_FoundStickerSets()
}

func (s *Service) MessagesSearchStickerSets(ctx context.Context, in *mtproto.TLMessagesSearchStickerSets) (*mtproto.Messages_FoundStickerSets, error) {
	return s.searchSets(ctx, in.GetQ(), "regular"), nil
}

func (s *Service) MessagesSearchEmojiStickerSets(ctx context.Context, in *mtproto.TLMessagesSearchEmojiStickerSets) (*mtproto.Messages_FoundStickerSets, error) {
	return s.searchSets(ctx, in.GetQ(), "emoji"), nil
}

func (s *Service) MessagesGetRecentStickers(ctx context.Context, in *mtproto.TLMessagesGetRecentStickers) (*mtproto.Messages_RecentStickers, error) {
	return mtproto.MakeTLMessagesRecentStickers(&mtproto.Messages_RecentStickers{Packs: []*mtproto.StickerPack{}, Stickers: []*mtproto.Document{}, Dates: []int32{}}).To_Messages_RecentStickers(), nil
}

func (s *Service) MessagesSaveRecentSticker(ctx context.Context, in *mtproto.TLMessagesSaveRecentSticker) (*mtproto.Bool, error) {
	return mtproto.BoolTrue, nil
}

func (s *Service) MessagesClearRecentStickers(ctx context.Context, in *mtproto.TLMessagesClearRecentStickers) (*mtproto.Bool, error) {
	return mtproto.BoolTrue, nil
}

func (s *Service) MessagesGetFavedStickers(ctx context.Context, in *mtproto.TLMessagesGetFavedStickers) (*mtproto.Messages_FavedStickers, error) {
	return mtproto.MakeTLMessagesFavedStickers(&mtproto.Messages_FavedStickers{Packs: []*mtproto.StickerPack{}, Stickers: []*mtproto.Document{}}).To_Messages_FavedStickers(), nil
}

func (s *Service) MessagesFaveSticker(ctx context.Context, in *mtproto.TLMessagesFaveSticker) (*mtproto.Bool, error) {
	return mtproto.BoolTrue, nil
}

func (s *Service) MessagesGetAttachedStickers(ctx context.Context, in *mtproto.TLMessagesGetAttachedStickers) (*mtproto.Vector_StickerSetCovered, error) {
	return &mtproto.Vector_StickerSetCovered{Datas: []*mtproto.StickerSetCovered{}}, nil
}

// stickerDocById - a catalogue sticker / custom emoji by its document id (for getCustomEmojiDocuments)
func (s *Service) stickerDocById(ctx context.Context, id int64) *mtproto.Document {
	d := &stickerDO{}
	if err := s.db().QueryRowPartial(ctx, d, "select "+stickerCols+" from archer_stickers where doc_id = ? limit 1", id); err != nil {
		return nil
	}
	return s.stickerDocument(d, s.loadSetAny(ctx, d.SetId))
}

func (s *Service) loadSetAny(ctx context.Context, id int64) *stickerSetDO {
	st := &stickerSetDO{}
	if err := s.db().QueryRowPartial(ctx, st, "select "+setCols+" from archer_sticker_sets where id = ? limit 1", id); err != nil {
		return nil
	}
	return st
}

var _ = fmt.Sprintf

// tgsThumbs - Telegram always sends an outline (photoPathSize "j") with a TGS document, and the Android client treats
// a TGS without thumbs as a non-animated file (static previews in pickers stay empty). An empty outline "M0,0z".
func tgsThumbs(mime string) []*mtproto.PhotoSize {
	if mime != "application/x-tgsticker" {
		return nil
	}
	return []*mtproto.PhotoSize{mtproto.MakeTLPhotoPathSize(&mtproto.PhotoSize{Type: "j", Bytes: []byte{0x00, 0x80}}).To_PhotoSize()}
}
