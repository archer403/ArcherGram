package service

// Bot API text formatting: parse_mode HTML / MarkdownV2 / Markdown and Bot API MessageEntity objects are turned
// into MTProto message entities (UTF-16 offsets), and MTProto entities back into Bot API ones.

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/teamgram/proto/mtproto"
)

type entBuilder struct {
	out  []rune
	u16  int
	ents []*mtproto.MessageEntity
}

func (b *entBuilder) add(r rune) {
	b.out = append(b.out, r)
	if r >= 0x10000 {
		b.u16 += 2
	} else {
		b.u16++
	}
}

func (b *entBuilder) emit(kind string, start int, url, lang string, userId, docId int64, collapsed bool) {
	if b.u16-start <= 0 {
		return
	}
	if e := makeBapiEntity(kind, int32(start), int32(b.u16-start), url, lang, userId, docId, collapsed); e != nil {
		b.ents = append(b.ents, e)
	}
}

func (b *entBuilder) result() (string, []*mtproto.MessageEntity) {
	sort.SliceStable(b.ents, func(i, j int) bool { return b.ents[i].Offset < b.ents[j].Offset })
	if b.ents == nil {
		b.ents = []*mtproto.MessageEntity{}
	}
	return string(b.out), b.ents
}

func makeBapiEntity(kind string, off, ln int32, url, lang string, userId, docId int64, collapsed bool) *mtproto.MessageEntity {
	e := &mtproto.MessageEntity{Offset: off, Length: ln}
	switch kind {
	case "bold":
		return mtproto.MakeTLMessageEntityBold(e).To_MessageEntity()
	case "italic":
		return mtproto.MakeTLMessageEntityItalic(e).To_MessageEntity()
	case "underline":
		return mtproto.MakeTLMessageEntityUnderline(e).To_MessageEntity()
	case "strikethrough":
		return mtproto.MakeTLMessageEntityStrike(e).To_MessageEntity()
	case "spoiler":
		return mtproto.MakeTLMessageEntitySpoiler(e).To_MessageEntity()
	case "code":
		return mtproto.MakeTLMessageEntityCode(e).To_MessageEntity()
	case "pre":
		e.Language = lang
		return mtproto.MakeTLMessageEntityPre(e).To_MessageEntity()
	case "text_link":
		e.Url = url
		return mtproto.MakeTLMessageEntityTextUrl(e).To_MessageEntity()
	case "text_mention":
		e.UserId_INT64 = userId
		return mtproto.MakeTLMessageEntityMentionName(e).To_MessageEntity()
	case "custom_emoji":
		e.DocumentId = docId
		return mtproto.MakeTLMessageEntityCustomEmoji(e).To_MessageEntity()
	case "blockquote":
		return mtproto.MakeTLMessageEntityBlockquote(e).To_MessageEntity()
	case "expandable_blockquote":
		e.Collapsed = true
		return mtproto.MakeTLMessageEntityBlockquote(e).To_MessageEntity()
	case "mention":
		return mtproto.MakeTLMessageEntityMention(e).To_MessageEntity()
	case "hashtag":
		return mtproto.MakeTLMessageEntityHashtag(e).To_MessageEntity()
	case "cashtag":
		return mtproto.MakeTLMessageEntityCashtag(e).To_MessageEntity()
	case "bot_command":
		return mtproto.MakeTLMessageEntityBotCommand(e).To_MessageEntity()
	case "url":
		return mtproto.MakeTLMessageEntityUrl(e).To_MessageEntity()
	case "email":
		return mtproto.MakeTLMessageEntityEmail(e).To_MessageEntity()
	case "phone_number":
		return mtproto.MakeTLMessageEntityPhone(e).To_MessageEntity()
	}
	return nil
}

// linkTarget - text_link, or text_mention for tg://user?id=, or custom_emoji for tg://emoji?id=
func linkTarget(url string) (kind string, userId, docId int64) {
	l := strings.ToLower(url)
	if strings.HasPrefix(l, "tg://user?id=") {
		if id, err := strconv.ParseInt(url[len("tg://user?id="):], 10, 64); err == nil {
			return "text_mention", id, 0
		}
	}
	if strings.HasPrefix(l, "tg://emoji?id=") {
		if id, err := strconv.ParseInt(url[len("tg://emoji?id="):], 10, 64); err == nil {
			return "custom_emoji", 0, id
		}
	}
	return "text_link", 0, 0
}

// ---------------------------------------------------------------- HTML

var htmlAttrRe = regexp.MustCompile(`([a-zA-Z_:-]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'>]+)))?`)

func htmlUnescape(s string, i int) (rune, int) {
	// s[i] == '&'
	end := strings.IndexByte(s[i:], ';')
	if end < 2 || end > 10 {
		return '&', 1
	}
	name := s[i+1 : i+end]
	switch name {
	case "lt":
		return '<', end + 1
	case "gt":
		return '>', end + 1
	case "amp":
		return '&', end + 1
	case "quot":
		return '"', end + 1
	case "apos":
		return '\'', end + 1
	case "nbsp":
		return ' ', end + 1
	}
	if strings.HasPrefix(name, "#x") || strings.HasPrefix(name, "#X") {
		if n, err := strconv.ParseInt(name[2:], 16, 32); err == nil {
			return rune(n), end + 1
		}
	} else if strings.HasPrefix(name, "#") {
		if n, err := strconv.ParseInt(name[1:], 10, 32); err == nil {
			return rune(n), end + 1
		}
	}
	return '&', 1
}

func parseBapiHTML(s string) (string, []*mtproto.MessageEntity, error) {
	type open struct {
		tag       string
		kind      string
		start     int
		url, lang string
		userId    int64
		docId     int64
		collapsed bool
	}
	b := &entBuilder{}
	var stack []*open
	for i := 0; i < len(s); {
		c := s[i]
		if c == '<' {
			j := strings.IndexByte(s[i:], '>')
			if j < 0 {
				return "", nil, fmt.Errorf("Bad Request: can't parse entities: unclosed start tag at byte offset %d", i)
			}
			raw := strings.TrimSpace(s[i+1 : i+j])
			i += j + 1
			if strings.HasPrefix(raw, "/") {
				name := strings.ToLower(strings.TrimSpace(raw[1:]))
				for k := len(stack) - 1; k >= 0; k-- {
					if stack[k].tag == name {
						o := stack[k]
						stack = append(stack[:k], stack[k+1:]...)
						if o.kind != "" {
							b.emit(o.kind, o.start, o.url, o.lang, o.userId, o.docId, o.collapsed)
						}
						break
					}
				}
				continue
			}
			name := raw
			attrStr := ""
			if sp := strings.IndexAny(raw, " \t\n"); sp >= 0 {
				name, attrStr = raw[:sp], raw[sp+1:]
			}
			name = strings.ToLower(strings.TrimSuffix(name, "/"))
			attrs := map[string]string{}
			for _, m := range htmlAttrRe.FindAllStringSubmatch(attrStr, -1) {
				attrs[strings.ToLower(m[1])] = m[2] + m[3] + m[4]
			}
			o := &open{tag: name, start: b.u16}
			switch name {
			case "b", "strong":
				o.kind = "bold"
			case "i", "em":
				o.kind = "italic"
			case "u", "ins":
				o.kind = "underline"
			case "s", "strike", "del":
				o.kind = "strikethrough"
			case "tg-spoiler":
				o.kind = "spoiler"
			case "span":
				if attrs["class"] == "tg-spoiler" {
					o.kind = "spoiler"
				}
			case "code":
				o.kind = "code"
				if n := len(stack); n > 0 && stack[n-1].tag == "pre" {
					// <pre><code class="language-x"> - the language of the pre block
					if l := attrs["class"]; strings.HasPrefix(l, "language-") {
						stack[n-1].lang = strings.TrimPrefix(l, "language-")
					}
					o.kind = ""
				}
			case "pre":
				o.kind = "pre"
			case "a":
				href := attrs["href"]
				kind, uid, doc := linkTarget(href)
				o.kind, o.url, o.userId, o.docId = kind, href, uid, doc
			case "tg-emoji":
				if id, err := strconv.ParseInt(attrs["emoji-id"], 10, 64); err == nil {
					o.kind, o.docId = "custom_emoji", id
				}
			case "blockquote":
				o.kind = "blockquote"
				if _, ok := attrs["expandable"]; ok {
					o.kind = "expandable_blockquote"
				}
			case "br":
				b.add('\n')
				continue
			default:
				return "", nil, fmt.Errorf("Bad Request: can't parse entities: unsupported start tag \"%s\" at byte offset %d", name, i-j-1)
			}
			stack = append(stack, o)
			continue
		}
		if c == '&' {
			r, n := htmlUnescape(s, i)
			b.add(r)
			i += n
			continue
		}
		r, n := utf8.DecodeRuneInString(s[i:])
		b.add(r)
		i += n
	}
	if len(stack) > 0 {
		return "", nil, fmt.Errorf("Bad Request: can't parse entities: can't find end tag corresponding to start tag \"%s\"", stack[len(stack)-1].tag)
	}
	t, e := b.result()
	return t, e, nil
}

// ---------------------------------------------------------------- Markdown / MarkdownV2

func parseBapiMarkdown(s string, v2 bool) (string, []*mtproto.MessageEntity, error) {
	rs := []rune(s)
	b := &entBuilder{}
	opens := map[string]int{}
	type link struct {
		start int
		emoji bool
	}
	var links []link
	toggle := func(kind string) {
		if st, ok := opens[kind]; ok {
			b.emit(kind, st, "", "", 0, 0, false)
			delete(opens, kind)
		} else {
			opens[kind] = b.u16
		}
	}
	quoteOpen, quoteStart, quoteExp := false, 0, false
	lineStart := true
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		atLine := lineStart
		lineStart = false
		if v2 && c == '\\' && i+1 < len(rs) {
			b.add(rs[i+1])
			i++
			continue
		}
		switch {
		case v2 && atLine && c == '>':
			if !quoteOpen {
				quoteOpen, quoteStart, quoteExp = true, b.u16, false
			}
			continue
		case v2 && atLine && c == '*' && i+2 < len(rs) && rs[i+1] == '*' && rs[i+2] == '>':
			if !quoteOpen {
				quoteOpen, quoteStart = true, b.u16
			}
			quoteExp = true
			i += 2
			continue
		case c == '\n':
			if quoteOpen && !(i+1 < len(rs) && (rs[i+1] == '>' || (rs[i+1] == '*' && i+3 < len(rs) && rs[i+2] == '*' && rs[i+3] == '>'))) {
				kind := "blockquote"
				if quoteExp {
					kind = "expandable_blockquote"
				}
				b.emit(kind, quoteStart, "", "", 0, 0, false)
				quoteOpen = false
			}
			b.add(c)
			lineStart = true
		case v2 && quoteOpen && c == '|' && i+1 < len(rs) && rs[i+1] == '|' && (i+2 == len(rs) || rs[i+2] == '\n') && quoteExp:
			i++ // "||" closing an expandable quote
		case c == '`':
			if i+2 < len(rs) && rs[i+1] == '`' && rs[i+2] == '`' {
				end := -1
				for k := i + 3; k+2 < len(rs); k++ {
					if v2 && rs[k] == '\\' {
						k++
						continue
					}
					if rs[k] == '`' && rs[k+1] == '`' && rs[k+2] == '`' {
						end = k
						break
					}
				}
				if end < 0 {
					return "", nil, fmt.Errorf("Bad Request: can't parse entities: can't find end of pre entity at byte offset %d", i)
				}
				body := rs[i+3 : end]
				lang := ""
				if nl := indexRune(body, '\n'); nl >= 0 {
					first := strings.TrimSpace(string(body[:nl]))
					if first == "" || !strings.ContainsAny(first, " \t") {
						lang, body = first, body[nl+1:]
					}
				}
				st := b.u16
				for k := 0; k < len(body); k++ {
					if v2 && body[k] == '\\' && k+1 < len(body) {
						k++
					}
					b.add(body[k])
				}
				b.emit("pre", st, "", lang, 0, 0, false)
				i = end + 2
				continue
			}
			end := -1
			for k := i + 1; k < len(rs); k++ {
				if v2 && rs[k] == '\\' {
					k++
					continue
				}
				if rs[k] == '`' {
					end = k
					break
				}
			}
			if end < 0 {
				return "", nil, fmt.Errorf("Bad Request: can't parse entities: can't find end of code entity at byte offset %d", i)
			}
			st := b.u16
			for k := i + 1; k < end; k++ {
				if v2 && rs[k] == '\\' && k+1 < end {
					k++
				}
				b.add(rs[k])
			}
			b.emit("code", st, "", "", 0, 0, false)
			i = end
		case c == '*':
			toggle("bold")
		case c == '_':
			if v2 && i+1 < len(rs) && rs[i+1] == '_' {
				toggle("underline")
				i++
			} else {
				toggle("italic")
			}
		case v2 && c == '~':
			toggle("strikethrough")
		case v2 && c == '|' && i+1 < len(rs) && rs[i+1] == '|':
			toggle("spoiler")
			i++
		case v2 && c == '!' && i+1 < len(rs) && rs[i+1] == '[':
			links = append(links, link{start: b.u16, emoji: true})
			i++
		case c == '[':
			links = append(links, link{start: b.u16})
		case c == ']' && len(links) > 0 && i+1 < len(rs) && rs[i+1] == '(':
			end := -1
			for k := i + 2; k < len(rs); k++ {
				if v2 && rs[k] == '\\' {
					k++
					continue
				}
				if rs[k] == ')' {
					end = k
					break
				}
			}
			if end < 0 {
				return "", nil, fmt.Errorf("Bad Request: can't parse entities: can't find end of a url at byte offset %d", i)
			}
			url := strings.ReplaceAll(strings.ReplaceAll(string(rs[i+2:end]), "\\)", ")"), "\\\\", "\\")
			l := links[len(links)-1]
			links = links[:len(links)-1]
			kind, uid, doc := linkTarget(url)
			b.emit(kind, l.start, url, "", uid, doc, false)
			i = end
		default:
			b.add(c)
		}
	}
	if quoteOpen {
		kind := "blockquote"
		if quoteExp {
			kind = "expandable_blockquote"
		}
		b.emit(kind, quoteStart, "", "", 0, 0, false)
	}
	for k := range opens {
		return "", nil, fmt.Errorf("Bad Request: can't parse entities: can't find end of %s entity", k)
	}
	t, e := b.result()
	return t, e, nil
}

func indexRune(rs []rune, r rune) int {
	for i, c := range rs {
		if c == r {
			return i
		}
	}
	return -1
}

// ---------------------------------------------------------------- Bot API entities <-> MTProto

type bapiEntity struct {
	Type          string `json:"type"`
	Offset        int32  `json:"offset"`
	Length        int32  `json:"length"`
	Url           string `json:"url,omitempty"`
	User          *struct {
		Id int64 `json:"id"`
	} `json:"user,omitempty"`
	Language      string `json:"language,omitempty"`
	CustomEmojiId string `json:"custom_emoji_id,omitempty"`
}

func entitiesFromBapi(raw interface{}) ([]*mtproto.MessageEntity, error) {
	var list []bapiEntity
	if err := decodeBapiValue(raw, &list); err != nil {
		return nil, fmt.Errorf("Bad Request: can't parse entities JSON object")
	}
	out := make([]*mtproto.MessageEntity, 0, len(list))
	for _, e := range list {
		var uid, doc int64
		if e.User != nil {
			uid = e.User.Id
		}
		if e.CustomEmojiId != "" {
			doc, _ = strconv.ParseInt(e.CustomEmojiId, 10, 64)
		}
		if me := makeBapiEntity(e.Type, e.Offset, e.Length, e.Url, e.Language, uid, doc, false); me != nil {
			out = append(out, me)
		}
	}
	return out, nil
}

// formatBapiText - text + entities from the parse_mode / entities parameters
func formatBapiText(text, parseMode string, entities interface{}) (string, []*mtproto.MessageEntity, error) {
	if entities != nil {
		ents, err := entitiesFromBapi(entities)
		return text, ents, err
	}
	switch strings.ToLower(parseMode) {
	case "html":
		return parseBapiHTML(text)
	case "markdownv2":
		return parseBapiMarkdown(text, true)
	case "markdown":
		return parseBapiMarkdown(text, false)
	}
	return text, []*mtproto.MessageEntity{}, nil
}

func entitiesToBapi(ents []*mtproto.MessageEntity, users func(int64) map[string]interface{}) []map[string]interface{} {
	out := []map[string]interface{}{}
	for _, e := range ents {
		t := ""
		m := map[string]interface{}{"offset": e.GetOffset(), "length": e.GetLength()}
		switch e.GetPredicateName() {
		case mtproto.Predicate_messageEntityBold:
			t = "bold"
		case mtproto.Predicate_messageEntityItalic:
			t = "italic"
		case mtproto.Predicate_messageEntityUnderline:
			t = "underline"
		case mtproto.Predicate_messageEntityStrike:
			t = "strikethrough"
		case mtproto.Predicate_messageEntitySpoiler:
			t = "spoiler"
		case mtproto.Predicate_messageEntityCode:
			t = "code"
		case mtproto.Predicate_messageEntityPre:
			t = "pre"
			if e.GetLanguage() != "" {
				m["language"] = e.GetLanguage()
			}
		case mtproto.Predicate_messageEntityTextUrl:
			t = "text_link"
			m["url"] = e.GetUrl()
		case mtproto.Predicate_messageEntityMentionName, mtproto.Predicate_inputMessageEntityMentionName:
			t = "text_mention"
			uid := e.GetUserId_INT64()
			if uid == 0 && e.GetUserId_INPUTUSER() != nil {
				uid = e.GetUserId_INPUTUSER().GetUserId()
			}
			m["user"] = users(uid)
		case mtproto.Predicate_messageEntityCustomEmoji:
			t = "custom_emoji"
			m["custom_emoji_id"] = strconv.FormatInt(e.GetDocumentId(), 10)
		case mtproto.Predicate_messageEntityBlockquote:
			t = "blockquote"
			if e.GetCollapsed() {
				t = "expandable_blockquote"
			}
		case mtproto.Predicate_messageEntityMention:
			t = "mention"
		case mtproto.Predicate_messageEntityHashtag:
			t = "hashtag"
		case mtproto.Predicate_messageEntityCashtag:
			t = "cashtag"
		case mtproto.Predicate_messageEntityBotCommand:
			t = "bot_command"
		case mtproto.Predicate_messageEntityUrl:
			t = "url"
		case mtproto.Predicate_messageEntityEmail:
			t = "email"
		case mtproto.Predicate_messageEntityPhone:
			t = "phone_number"
		default:
			continue
		}
		m["type"] = t
		out = append(out, m)
	}
	return out
}

// auto entities of a user's message (Telegram's server marks these for bots): commands, mentions, hashtags, links
var (
	autoCmdRe  = regexp.MustCompile(`(?:^|[\s(])(/[A-Za-z0-9_]{1,64}(?:@[A-Za-z0-9_]{3,32})?)`)
	autoMenRe  = regexp.MustCompile(`(?:^|[\s(])(@[A-Za-z0-9_]{4,32})`)
	autoTagRe  = regexp.MustCompile(`(?:^|[\s(])(#[\p{L}\p{N}_]{1,64})`)
	autoCashRe = regexp.MustCompile(`(?:^|[\s(])(\$[A-Z]{3,8})\b`)
	autoUrlRe  = regexp.MustCompile(`(?i)(?:^|[\s(])((?:https?://)[^\s<>"]+)`)
)

func autoEntities(text string, have []map[string]interface{}) []map[string]interface{} {
	taken := map[int]bool{}
	for _, e := range have {
		if o, ok := e["offset"].(int32); ok {
			taken[int(o)] = true
		}
	}
	u16 := func(byteIdx int) int { return len(utf16.Encode([]rune(text[:byteIdx]))) }
	add := func(re *regexp.Regexp, kind string) {
		for _, m := range re.FindAllStringSubmatchIndex(text, -1) {
			st, en := m[2], m[3]
			off := u16(st)
			if taken[off] {
				continue
			}
			taken[off] = true
			have = append(have, map[string]interface{}{"type": kind, "offset": int32(off), "length": int32(u16(en) - off)})
		}
	}
	add(autoCmdRe, "bot_command")
	add(autoMenRe, "mention")
	add(autoTagRe, "hashtag")
	add(autoCashRe, "cashtag")
	add(autoUrlRe, "url")
	sort.SliceStable(have, func(i, j int) bool { return have[i]["offset"].(int32) < have[j]["offset"].(int32) })
	return have
}

// decodeBapiValue - a parameter that is either a JSON string (form / query) or an already decoded JSON value
func decodeBapiValue(v interface{}, out interface{}) error {
	switch t := v.(type) {
	case string:
		return json.Unmarshal([]byte(t), out)
	case nil:
		return fmt.Errorf("missing")
	default:
		raw, err := json.Marshal(t)
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, out)
	}
}
