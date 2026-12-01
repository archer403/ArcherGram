package service

// ArcherGram app updates, like the StaticGram / Telegram standalone ones: a bar "Update ArcherGram" at the bottom
// of the chat list and the "update available" sheet with what's new; the APK is downloaded from our own server.
//
// Publishing: copy the APK and update.json {"version": "12.10.1", "notes": "...", "apk": "ArcherGram.apk"}
// into /opt/archergram/update inside the container; the service uploads it and renames update.json to *.done.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/teamgram-server/app/bff/configuration/apphook"
	"github.com/zeromicro/go-zero/core/logx"
)

const updateDir = "/opt/archergram/update"

type appUpdateDO struct {
	Id         int32  `db:"id"`
	Version    string `db:"version"`
	Notes      string `db:"notes"`
	DocumentId int64  `db:"document_id"`
	AccessHash int64  `db:"access_hash"`
	DocSize    int64  `db:"doc_size"`
	FileName   string `db:"file_name"`
	Created    int32  `db:"created"`
	Build      int32  `db:"build"`
}

func (s *Service) registerAppUpdate() {
	apphook.GetAppUpdate = s.getAppUpdate
}

func (s *Service) getAppUpdate(ctx context.Context) (*mtproto.Help_AppUpdate, error) {
	var u appUpdateDO
	if err := s.db().QueryRowPartial(ctx, &u,
		"select id, version, notes, document_id, access_hash, doc_size, file_name, created, build from archer_app_update order by id desc limit 1"); err != nil {
		return nil, err
	}
	doc := mtproto.MakeTLDocument(&mtproto.Document{
		Id:            u.DocumentId,
		AccessHash:    u.AccessHash,
		FileReference: []byte{},
		Date:          u.Created,
		MimeType:      "application/vnd.android.package-archive",
		Size2:         u.DocSize,
		Size2_INT32:   int32(u.DocSize),
		Size2_INT64:   u.DocSize,
		DcId:          1,
		Attributes: []*mtproto.DocumentAttribute{
			mtproto.MakeTLDocumentAttributeFilename(&mtproto.DocumentAttribute{FileName: u.FileName}).To_DocumentAttribute(),
		},
	}).To_Document()
	return mtproto.MakeTLHelpAppUpdate(&mtproto.Help_AppUpdate{
		Id:       updateId(u),
		Version:  u.Version,
		Text:     u.Notes,
		Entities: []*mtproto.MessageEntity{},
		Document: doc,
	}).To_Help_AppUpdate(), nil
}

// publishDroppedUpdate - picks up update.json + APK copied into updateDir
func (s *Service) publishDroppedUpdate(ctx context.Context) {
	meta := filepath.Join(updateDir, "update.json")
	raw, err := os.ReadFile(meta)
	if err != nil || s.gc == nil || s.gc.minio == nil {
		return
	}
	var m struct {
		Version string `json:"version"`
		Notes   string `json:"notes"`
		Apk     string `json:"apk"`
		Build   int32  `json:"build"` // the APK's versionCode: our builds keep Telegram's version name
	}
	if err = json.Unmarshal(raw, &m); err != nil || m.Version == "" || m.Apk == "" {
		logx.Errorf("app update: bad update.json: %v", err)
		_ = os.Rename(meta, meta+".bad")
		return
	}
	f, err := os.Open(filepath.Join(updateDir, filepath.Base(m.Apk)))
	if err != nil {
		logx.Errorf("app update: %v", err)
		_ = os.Rename(meta, meta+".bad")
		return
	}
	defer f.Close()
	st, _ := f.Stat()
	id := docIdFor(fmt.Sprintf("apk:%s:%d", m.Version, time.Now().UnixNano()))
	if _, err = s.gc.minio.PutObject(ctx, s.gc.bucket, fmt.Sprintf("%d.dat", id), f, st.Size(),
		minio.PutObjectOptions{ContentType: "application/vnd.android.package-archive"}); err != nil {
		logx.Errorf("app update upload: %v", err)
		return // retried on the next round
	}
	if _, err = s.db().Exec(ctx,
		"insert into archer_app_update(version, notes, document_id, access_hash, doc_size, file_name, created, build) values (?, ?, ?, ?, ?, ?, ?, ?)",
		m.Version, m.Notes, id, int64(storageUnknown)<<32|int64(id&0x7fffffff), st.Size(), "ArcherGram-"+m.Version+".apk", time.Now().Unix(), m.Build); err != nil {
		logx.Errorf("app update save: %v", err)
		return
	}
	_ = os.Rename(meta, meta+".done")
	logx.Infof("app update %s published (%d bytes)", m.Version, st.Size())
}

// updateId - the build number for clients that compare builds (13.2.2+ ArcherGram), else the row id
func updateId(u appUpdateDO) int32 {
	if u.Build > 0 {
		return u.Build
	}
	return u.Id
}
