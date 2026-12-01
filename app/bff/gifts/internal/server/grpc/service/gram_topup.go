package service

// Top-up of GRAM in rubles (Platega, SBP) - the page opens inside the app (link from help.getAppConfig "archergram_gram_url").
//
//   GET  /gram/topup?t=<token>   the page (the first visit sets a cookie and redirects)
//   GET  /gram/api/state         {rate, packs, balance}
//   POST /gram/api/create        {gram: N}  -> {id, url}  the Platega payment page
//   GET  /gram/api/status?id=    {status, credited}
//
// The price is gramRubRate rubles for 1 GRAM (archer_kv "gram_rub_rate" overrides it). A paid payment gives GRAM
// (ton_nanos of archer_stars_balance) through plategaCredit (purpose "gram", ref = nanos).

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/teamgram/proto/mtproto"
	syncpb "github.com/teamgram/teamgram-server/app/messenger/sync/sync"
	"github.com/zeromicro/go-zero/core/logx"
)

const gramCookie = "ag_gram"

// rubles for 1 GRAM, unless archer_kv has "gram_rub_rate"
const gramRubRateDefault = 100.0

var gramPacks = []int64{5, 10, 25, 50, 100, 250}

func (s *Service) gramRate(ctx context.Context) float64 {
	var r struct {
		V string `db:"v"`
	}
	if err := s.db().QueryRowPartial(ctx, &r, "select v from archer_kv where k = 'gram_rub_rate' limit 1"); err == nil {
		if f, err2 := strconv.ParseFloat(strings.TrimSpace(r.V), 64); err2 == nil && f > 0 {
			return f
		}
	}
	return gramRubRateDefault
}

func (s *Service) gramUser(r *http.Request) (int64, bool) {
	// the native top-up screen of the app sends the token itself
	if t := r.URL.Query().Get("t"); t != "" {
		return adminVerify(t)
	}
	c, err := r.Cookie(gramCookie)
	if err != nil {
		return 0, false
	}
	return adminVerify(c.Value)
}

func gramJSON(w http.ResponseWriter, code int, v interface{}) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// gramPage - GET /gram/topup
func (s *Service) gramPage(w http.ResponseWriter, r *http.Request) {
	if t := r.URL.Query().Get("t"); t != "" {
		uid, ok := adminVerify(t)
		if !ok {
			http.Error(w, "Ссылка устарела — откройте «Пополнить GRAM» в ArcherGram ещё раз", http.StatusUnauthorized)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: gramCookie, Value: adminSign(uid, time.Now().Add(3*time.Hour).Unix()), Path: "/gram/",
			HttpOnly: true, Secure: strings.HasPrefix(adminBaseURL, "https:"), SameSite: http.SameSiteLaxMode, MaxAge: 3 * 3600})
		http.Redirect(w, r, "/gram/topup", http.StatusFound)
		return
	}
	if _, ok := s.gramUser(r); !ok {
		http.Error(w, "Откройте «Пополнить GRAM» из ArcherGram", http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(gramPageHTML))
}

// gramAPI - /gram/api/*
func (s *Service) gramAPI(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if s.gramWalletAPI(w, r, strings.TrimPrefix(r.URL.Path, "/gram/api/")) {
		return
	}
	uid, ok := s.gramUser(r)
	if !ok {
		gramJSON(w, 401, map[string]string{"error": "login"})
		return
	}
	switch strings.TrimPrefix(r.URL.Path, "/gram/api/") {
	case "card":
		s.walletCardAPI(w, r, uid)
	case "state":
		rate := s.gramRate(ctx)
		packs := make([]map[string]interface{}, 0, len(gramPacks))
		for _, g := range gramPacks {
			packs = append(packs, map[string]interface{}{"gram": g, "rub": math.Round(float64(g)*rate*100) / 100})
		}
		gramJSON(w, 200, map[string]interface{}{"rate": rate, "packs": packs, "balance": s.tonBalance(ctx, uid), "enabled": plategaConfig().merchant != ""})
	case "create":
		if r.Method != http.MethodPost {
			gramJSON(w, 405, map[string]string{"error": "method"})
			return
		}
		if plategaConfig().merchant == "" {
			gramJSON(w, 503, map[string]string{"error": "unavailable"})
			return
		}
		var in struct {
			Gram int64 `json:"gram"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 2048)).Decode(&in)
		if in.Gram < 1 || in.Gram > 5000 {
			gramJSON(w, 400, map[string]string{"error": "amount"})
			return
		}
		rub := math.Round(float64(in.Gram)*s.gramRate(ctx)*100) / 100
		id, url, err := s.plategaCreateFor(ctx, uid, "gram", in.Gram*1_000_000_000, rub, fmt.Sprintf("Пополнение GRAM: %d", in.Gram))
		if err != nil {
			gramJSON(w, 502, map[string]string{"error": "payment_failed"})
			return
		}
		gramJSON(w, 200, map[string]interface{}{"id": id, "url": url})
	case "status":
		t := s.plategaLoad(ctx, "id = ?", r.URL.Query().Get("id"))
		if t == nil || t.UserId != uid {
			gramJSON(w, 404, map[string]string{"error": "not_found"})
			return
		}
		status := t.Status
		if status == "PENDING" {
			status = s.plategaSync(ctx, t)
		}
		gramJSON(w, 200, map[string]interface{}{"status": status, "balance": s.tonBalance(ctx, uid)})
	default:
		gramJSON(w, 404, map[string]string{"error": "not_found"})
	}
}

// gramPaid - a paid "gram" payment: the GRAM go to the user's balance
func (s *Service) gramPaid(ctx context.Context, t *plategaTx) {
	nanos := t.Ref
	if nanos <= 0 {
		return
	}
	if _, err := s.db().Exec(ctx, "insert into archer_stars_balance(user_id, balance, ton_nanos) values (?, 0, ?) on duplicate key update ton_nanos = ton_nanos + values(ton_nanos)", t.UserId, nanos); err != nil {
		logx.WithContext(ctx).Errorf("gram topup %s: %v", t.Id, err)
		return
	}
	s.logTx(ctx, t.UserId, 0, nanos, true, "topup", fmt.Sprintf("Пополнение GRAM, %.0f ₽", t.Amount), 0)
	logx.WithContext(ctx).Infof("platega %s: +%d nanos GRAM to %d", t.Id, nanos, t.UserId)
	if s.svcCtx.Dao.SyncClient != nil {
		_, _ = s.svcCtx.Dao.SyncClient.SyncPushUpdates(ctx, &syncpb.TLSyncPushUpdates{
			UserId: t.UserId,
			Updates: mtproto.MakeUpdatesByUpdates(mtproto.MakeTLUpdateStarsBalance(&mtproto.Update{
				Balance_STARSAMOUNT: tonAmount(s.tonBalance(ctx, t.UserId))}).To_Update()),
		})
	}
	if marketBotId != 0 {
		s.botSend(ctx, marketBotId, t.UserId, fmt.Sprintf("Оплата получена: зачислено %d GRAM (%.0f ₽).", nanos/1_000_000_000, t.Amount), nil, nil)
	}
}

const gramPageHTML = `<!doctype html><html lang="ru"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Пополнить GRAM</title>
<style>
:root{color-scheme:light dark;--bg:#fff;--fg:#111;--mut:#6b7280;--card:#f3f4f6;--acc:#2a8be8}
@media(prefers-color-scheme:dark){:root{--bg:#18191b;--fg:#f3f4f6;--mut:#9ca3af;--card:#242629}}
body{margin:0;background:var(--bg);color:var(--fg);font:16px system-ui,sans-serif}
main{max-width:520px;margin:0 auto;padding:20px 16px 40px}
h1{font-size:22px;margin:8px 0 4px}p{color:var(--mut);margin:4px 0 16px}
.bal{background:var(--card);border-radius:14px;padding:14px 16px;margin-bottom:16px;font-size:18px}
.grid{display:grid;grid-template-columns:1fr 1fr;gap:10px}
button{border:0;border-radius:12px;background:var(--card);color:var(--fg);padding:14px 10px;font:inherit;cursor:pointer}
button b{display:block;font-size:20px}button span{color:var(--mut);font-size:14px}
button.sel{outline:2px solid var(--acc)}
.pay{margin-top:16px;width:100%;background:var(--acc);color:#fff;font-weight:600}
.pay[disabled]{opacity:.5}
#msg{margin-top:12px;color:var(--mut);min-height:20px}
</style></head><body><main>
<h1>Пополнить GRAM</h1><p>Оплата рублями через СБП. GRAM зачисляются сразу после оплаты.</p>
<div class="bal" id="bal">Баланс GRAM: …</div>
<div class="grid" id="packs"></div>
<button class="pay" id="pay" disabled>Оплатить</button>
<div id="msg"></div>
</main><script>
let sel=0,st=null;
const $=id=>document.getElementById(id);
const fmt=n=>(n/1e9).toLocaleString('ru-RU',{maximumFractionDigits:2});
async function load(){
  st=await (await fetch('/gram/api/state')).json();
  $('bal').textContent='Баланс GRAM: '+fmt(st.balance);
  $('packs').innerHTML='';
  st.packs.forEach(p=>{const b=document.createElement('button');b.innerHTML='<b>'+p.gram+' GRAM</b><span>'+p.rub.toLocaleString('ru-RU')+' ₽</span>';
    b.onclick=()=>{sel=p.gram;[...document.querySelectorAll('.grid button')].forEach(x=>x.classList.remove('sel'));b.classList.add('sel');$('pay').disabled=!st.enabled;$('pay').textContent='Оплатить '+p.rub.toLocaleString('ru-RU')+' ₽'};
    $('packs').appendChild(b)});
  if(!st.enabled)$('msg').textContent='Оплата временно недоступна.';
  const id=new URLSearchParams(location.search).get('id')||sessionStorage.getItem('gramtx');
  if(id){poll(id)}
}
async function poll(id){
  for(let i=0;i<60;i++){
    const r=await (await fetch('/gram/api/status?id='+encodeURIComponent(id))).json();
    if(r.status==='CONFIRMED'){sessionStorage.removeItem('gramtx');$('msg').textContent='Оплата получена, GRAM зачислены.';$('bal').textContent='Баланс GRAM: '+fmt(r.balance);return}
    if(r.status==='CANCELED'||r.status==='CHARGEBACKED'){sessionStorage.removeItem('gramtx');$('msg').textContent='Платёж отменён.';return}
    await new Promise(r=>setTimeout(r,3000));
  }
}
$('pay').onclick=async()=>{
  if(!sel)return;$('pay').disabled=true;$('msg').textContent='Создаём платёж…';
  const r=await fetch('/gram/api/create',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({gram:sel})});
  const j=await r.json();
  if(!r.ok){$('msg').textContent='Не удалось создать платёж, попробуйте позже.';$('pay').disabled=false;return}
  sessionStorage.setItem('gramtx',j.id);location.href=j.url;
};
load();
</script></body></html>`
