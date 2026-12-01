package service

// Languages for ArcherGram (langpack.*): English is built into the app, Russian is served from here.
// The Russian strings are the public Android export of translations.telegram.org with the name changed to ArcherGram.

import (
	"context"
	_ "embed"
	"encoding/xml"
	"strings"
	"sync"

	"github.com/teamgram/proto/mtproto"
	"github.com/zeromicro/go-zero/core/logx"
)

//go:embed langpack_ru.xml
var langpackRu []byte

const langpackVersion = 1

var (
	langOnce sync.Once
	langRu   []*mtproto.LangPackString
	langRuBy map[string]*mtproto.LangPackString
)

// androidUnescape - Android resource escapes to plain text (what the official server sends)
func androidUnescape(v string) string {
	var b strings.Builder
	for i := 0; i < len(v); i++ {
		c := v[i]
		if c == '\\' && i+1 < len(v) {
			i++
			switch v[i] {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			default:
				b.WriteByte(v[i]) // \' \" \\ \@ \?
			}
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

func loadLangRu() {
	langOnce.Do(func() {
		var res struct {
			Strings []struct {
				Name  string `xml:"name,attr"`
				Value string `xml:",chardata"`
			} `xml:"string"`
		}
		if err := xml.Unmarshal(langpackRu, &res); err != nil {
			logx.Errorf("langpack ru: %v", err)
		}
		langRuBy = map[string]*mtproto.LangPackString{}
		for _, s := range res.Strings {
			if s.Name == "" {
				continue
			}
			v := mtproto.MakeTLLangPackString(&mtproto.LangPackString{Key: s.Name, Value: androidUnescape(s.Value)}).To_LangPackString()
			langRu = append(langRu, v)
			langRuBy[s.Name] = v
		}
		logx.Infof("langpack ru: %d strings", len(langRu))
	})
}

func langLanguages() []*mtproto.LangPackLanguage {
	loadLangRu()
	return []*mtproto.LangPackLanguage{
		mtproto.MakeTLLangPackLanguage(&mtproto.LangPackLanguage{
			Official: true, Name: "English", NativeName: "English", LangCode: "en", PluralCode: "en",
			StringsCount: int32(len(langRu)), TranslatedCount: int32(len(langRu)), TranslationsUrl: "https://archergram.com/lang/en",
		}).To_LangPackLanguage(),
		mtproto.MakeTLLangPackLanguage(&mtproto.LangPackLanguage{
			Official: true, Name: "Russian", NativeName: "Русский", LangCode: "ru", PluralCode: "ru",
			StringsCount: int32(len(langRu)), TranslatedCount: int32(len(langRu)), TranslationsUrl: "https://archergram.com/lang/ru",
		}).To_LangPackLanguage(),
	}
}

// androidPack - the Russian strings are Android ones (%1$s placeholders); other clients (web "weba") use their own
func androidPack(pack string) bool {
	return pack == "" || strings.EqualFold(pack, "android")
}

func langStrings(pack, code string) []*mtproto.LangPackString {
	if androidPack(pack) && strings.HasPrefix(strings.ToLower(code), "ru") {
		loadLangRu()
		return langRu
	}
	return []*mtproto.LangPackString{} // English: built into the app
}

func (s *Service) LangpackGetLanguages(ctx context.Context, in *mtproto.TLLangpackGetLanguages) (*mtproto.Vector_LangPackLanguage, error) {
	return &mtproto.Vector_LangPackLanguage{Datas: langLanguages()}, nil
}

func (s *Service) LangpackGetLanguage(ctx context.Context, in *mtproto.TLLangpackGetLanguage) (*mtproto.LangPackLanguage, error) {
	for _, l := range langLanguages() {
		if strings.EqualFold(l.LangCode, in.GetLangCode()) {
			return l, nil
		}
	}
	return nil, mtproto.ErrLangCodeInvalid
}

func (s *Service) LangpackGetLangPack(ctx context.Context, in *mtproto.TLLangpackGetLangPack) (*mtproto.LangPackDifference, error) {
	return mtproto.MakeTLLangPackDifference(&mtproto.LangPackDifference{
		LangCode: in.GetLangCode(), FromVersion: 0, Version: langpackVersion, Strings: langStrings(in.GetLangPack(), in.GetLangCode()),
	}).To_LangPackDifference(), nil
}

func (s *Service) LangpackGetDifference(ctx context.Context, in *mtproto.TLLangpackGetDifference) (*mtproto.LangPackDifference, error) {
	list := []*mtproto.LangPackString{}
	if in.GetFromVersion() < langpackVersion {
		list = langStrings(in.GetLangPack(), in.GetLangCode())
	}
	return mtproto.MakeTLLangPackDifference(&mtproto.LangPackDifference{
		LangCode: in.GetLangCode(), FromVersion: in.GetFromVersion(), Version: langpackVersion, Strings: list,
	}).To_LangPackDifference(), nil
}

func (s *Service) LangpackGetStrings(ctx context.Context, in *mtproto.TLLangpackGetStrings) (*mtproto.Vector_LangPackString, error) {
	out := []*mtproto.LangPackString{}
	if androidPack(in.GetLangPack()) && strings.HasPrefix(strings.ToLower(in.GetLangCode()), "ru") {
		loadLangRu()
		for _, k := range in.GetKeys() {
			if v, ok := langRuBy[k]; ok {
				out = append(out, v)
			}
		}
	}
	return &mtproto.Vector_LangPackString{Datas: out}, nil
}
