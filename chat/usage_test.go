package chat

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func checkUsage(t *testing.T, ctx context.Context, s *Store, server *httptest.Server) {
	if _, err := s.Usage(ctx, 2); !errors.Is(err, ErrWorkInvalid) {
		t.Fatal("unexpected window", err)
	}
	_, err := s.db.Exec(ctx, `INSERT INTO inference_attempts(id,job_id,kind,lease_at,started_at,finished_at,outcome,disposition,inputs,metrics)
 SELECT replace(gen_random_uuid()::text,'-',''),gen_random_uuid(),'route',now(),
 now()-age*interval '1 day',now()-age*interval '1 day'+ms*interval '1 millisecond',result,'committed',
 '{"interactive":false,"observations":4,"owner":"unpublishable"}',meta::jsonb
 FROM (VALUES(1,200,'returned','{"model":"test-meter","role":"wren","tokens":100,"input":80,"output":20,"cached":30,"firstPreviewMs":15,"tier":"ultrafast","effort":"low"}'),
 (1,500,'returned','{"model":"test-meter","role":"wren","tokens":50}'),
 (1,300,'returned','{"model":"test-main","role":"pip","tokens":110,"input":90,"output":20,"cached":40,"lookUp":{"model":"test-look-up","tokens":30,"input":25,"output":5,"cached":10}}'),
 (1,100,'failed','{"model":"test-meter","role":"wren"}'),
 (1,2,'busy','{"model":"test-meter","role":"wren"}'),
 (15,200,'returned','{"model":"test-meter","role":"wren","tokens":25}')) data(age,ms,result,meta)`)
	if err != nil {
		t.Fatal(err)
	}
	job := newID()
	_, err = s.db.Exec(ctx, `INSERT INTO inference_attempts(id,job_id,kind,lease_at,started_at,finished_at,outcome,disposition,inputs,metrics)
 SELECT replace(gen_random_uuid()::text,'-',''),$1,'chat',stamp,stamp,stamp,result,disposition,'{}',meta::jsonb
 FROM (VALUES (32,'busy','discarded','{"role":"pip"}'),(29,'busy','discarded','{}'),
 (32,'busy','discarded','{"tokens":1}'),(32,'unknown','uncertain','{}'),
 (32,'failed','discarded','{}')) t(age,result,disposition,meta)
 CROSS JOIN LATERAL (SELECT now()-age*interval '1 day' AS stamp) d`, job)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.pruneRefusals(ctx); err != nil {
		t.Fatal(err)
	}
	var kept []string
	if err = s.db.QueryRow(ctx, `SELECT array_agg(outcome ORDER BY outcome) FROM inference_attempts WHERE job_id=$1 AND
 (outcome<>'busy' OR metrics ? 'tokens' OR finished_at>now()-interval '30 days')`, job).Scan(&kept); err != nil || !slices.Equal(kept, []string{"busy", "busy", "failed", "unknown"}) {
		t.Fatal("lost recent or billable work", kept, err)
	}
	var total int
	if err = s.db.QueryRow(ctx, "SELECT count(*) FROM inference_attempts WHERE job_id=$1", job).Scan(&total); err != nil || total != 4 {
		t.Fatal("old refusal retained", total, err)
	}
	for _, days := range []int{1, 7, 30} {
		p, err := s.Usage(ctx, days)
		if err != nil {
			t.Fatal(err)
		}
		u := p.Usage
		if days > 1 && !slices.ContainsFunc(u.Agents, func(a AgentUsage) bool {
			return a.Model == "test-meter" && a.Tier == "ultrafast" && a.Effort == "low" && a.Totals.Name == "wren" && a.Totals.Uncached == 50 && a.Totals.Output == 20
		}) {
			t.Fatal("missing per-role model split")
		}
		for model, want := range map[string]UsageRow{"test-main": {Calls: 1, Tokens: 80, Uncached: 35, Cached: 30, Output: 15}, "test-look-up": {Calls: 1, Tokens: 30, Uncached: 15, Cached: 10, Output: 5}} {
			if days > 1 && !slices.ContainsFunc(u.Agents, func(a AgentUsage) bool {
				r := a.Totals
				return a.Model == model && r.Name == "pip" && want == UsageRow{Calls: r.Calls, Tokens: r.Tokens, Uncached: r.Uncached, Cached: r.Cached, Output: r.Output}
			}) {
				t.Fatal("lookups not split from their turn", model, u.Agents)
			}
		}
		if len(u.Daily) != days || u.Daily[0].Name != u.Start || u.Daily[days-1].Name != u.End {
			t.Fatal("calendar window")
		}
		var calls int
		var tokens int64
		for _, r := range u.Daily {
			calls += r.Calls
			tokens += r.Tokens
		}
		if calls != u.Total.Calls || tokens != u.Total.Tokens {
			t.Fatal("totals", u.Total)
		}
		spot := slices.IndexFunc(u.Models, func(r UsageRow) bool { return r.Name == "test-meter" })
		if days == 1 {
			if spot != -1 {
				t.Fatal("yesterday counted today")
			}
			continue
		}
		if spot < 0 {
			t.Fatal("missing model")
		}
		r := u.Models[spot]
		if days == 7 && (r.Tokens != 150 || r.Busy != 1 || r.Calls != 3 || r.Errors != 1 || r.Pending != 0 || r.Reported != 2 || r.Grouped != 6 || r.Median == nil || *r.Median != 200 || r.P95 == nil || *r.P95 != 500 || r.First == nil || *r.First != 15) {
			t.Fatal("retry, busy, latency or token accounting", r)
		}
		if r.Cached != 30 || r.Uncached != 50 || r.Output != 20 || r.Detailed != 1 || days == 30 && r.Tokens != 175 {
			t.Fatal("cache or coverage", r)
		}
	}
	for _, test := range []struct {
		query  string
		status int
	}{{"days=1", 200}, {"days=0", 400}, {"days=8", 400}, {"days=1&days=7", 400}, {"days=1&labels=true", 400}} {
		req, err := http.NewRequestWithContext(ctx, "GET", server.URL+"/v1/chat/usage?"+test.query, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Waddleby-Contract", "v1")
		req.Header.Set("Authorization", "Bearer "+strings.Repeat("a", 64))
		res, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var doc Page
		if res.StatusCode == 200 {
			if err = json.UnmarshalRead(res.Body, &doc); err != nil || doc.Usage == nil || doc.Usage.Days != 1 || doc.Workspace != nil || len(doc.Messages) > 0 {
				t.Fatal("usage response", err)
			}
		}
		_ = res.Body.Close()
		if res.StatusCode != test.status {
			t.Fatal("HTTP usage", test.query, res.StatusCode)
		}
	}

}
