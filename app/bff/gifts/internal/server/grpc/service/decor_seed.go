package service

// The first five frames of the catalogue: ready animations from LottieFiles (Lottie Simple License FL 9.13.21 - commercial use
// allowed, attribution not required but given). Converted to 512x512 PNG (worn everywhere) and animated WebP (catalogue preview),
// the avatar circle kept transparent. Prices are starting values; the admin panel changes them.

import (
	"context"
	"embed"
	"time"

	"github.com/zeromicro/go-zero/core/logx"
)

//go:embed decor_seed/*
var decorSeedFS embed.FS

type decorSeedItem struct {
	slug, name, desc, cat, access string
	price                         int64
	file, author, source          string
	share                         float64 // the avatar's diameter / the frame's width
}

var decorSeedItems = []decorSeedItem{
	{"wings", "Крылья", "Золотое кольцо с крыльями и звездой.", "free", "free", 0, "wings", "Revel Move", "https://lottiefiles.com/free-animation/avatar-frame-Urhladb7SL", 0.556},
	{"double-star", "Две звезды", "Кольцо с крыльями и двумя звёздами.", "royal", "paid", 150, "double-star", "Revel Move", "https://lottiefiles.com/free-animation/avatar-frame-ZyLsPu2fKZ", 0.554},
	{"winter-wreath", "Зимний венок", "Венок из веток и ягод.", "nature", "paid", 200, "winter-wreath", "ZINCHUK ANATOLII", "https://lottiefiles.com/free-animation/christmas-wreath-round-frame-made-of-branches-and-berries-zGWML4mgvX", 0.535},
	{"flame", "Пламя", "Огненная неоновая рамка.", "neon", "paid", 250, "flame", "anh Trương", "https://lottiefiles.com/free-animation/flaming-frame-6wucyWhjXT", 0.519},
	{"golden-laurel", "Золотой лавр", "Лавр, крылья и четыре звезды — только для Premium.", "premium", "premium", 0, "golden-laurel", "DADEVAL", "https://lottiefiles.com/free-animation/profile-frame-Q7wmU5ulqh", 0.617},
}

const decorSeedLicense = "Lottie Simple License (FL 9.13.21)"

func (s *Service) decorSeed(ctx context.Context) {
	for i, it := range decorSeedItems {
		var ex struct {
			N int `db:"n"`
		}
		_ = s.db().QueryRowPartial(ctx, &ex, "select count(*) n from archer_decor where slug = ?", it.slug)
		if ex.N > 0 {
			continue
		}
		png, err := decorSeedFS.ReadFile("decor_seed/" + it.file + ".png")
		if err != nil {
			logx.Errorf("decor seed %s: %v", it.slug, err)
			continue
		}
		mime, w, h, fr, err := decorCheckImage(png, false, it.share)
		if err != nil {
			logx.Errorf("decor seed %s: %v", it.slug, err)
			continue
		}
		sid, err := s.decorSaveFile(ctx, png, mime, w, h, fr)
		if err != nil {
			continue
		}
		var aid int64
		if an, err := decorSeedFS.ReadFile("decor_seed/" + it.file + ".webp"); err == nil {
			if am, aw, ah, af, err := decorCheckImage(an, true, it.share); err == nil {
				aid, _ = s.decorSaveFile(ctx, an, am, aw, ah, af)
			}
		}
		_, err = s.db().Exec(ctx, `insert into archer_decor(slug, name, description, category, access, price_stars, static_file, anim_file, author, license, source_url, published, sort, created, avatar_share)
			values (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?)`, it.slug, it.name, it.desc, it.cat, it.access, it.price, sid, aid, it.author, decorSeedLicense, it.source, i+1, time.Now().Unix(), it.share)
		if err != nil {
			logx.Errorf("decor seed %s: %v", it.slug, err)
		}
	}
}
