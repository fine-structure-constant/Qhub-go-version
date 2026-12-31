package qoder

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

func TestAccountQuotaRefresh(t *testing.T) {
	dir := t.TempDir()
	const fixture = `{"uid":"test","accessToken":"local-fixture","credits":{"used":12,"size":20,"remain":8,"updated_at":1700000000}}`
	writeFixture(t, dir, "test.json", fixture)
	var count atomic.Int32
	p := mockProvider(t, dir, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/quota/usage" || r.Method != "GET" || r.Header.Get("Authorization") != "Bearer local-fixture" {
			t.Error("unexpected quota request")
		}
		switch count.Add(1) {
		case 1:
			io.WriteString(w, `{"userQuota":{"remaining":0,"used":"150.25","total":150.25},"addOnQuota":{"used":10,"remaining":"90"},"dedicatedResourcePackages":[{"total":30,"remaining":15},{"total":10,"used":8},{"available":false,"total":500}],"orgResourcePackage":{"cap":100,"used":5,"remaining":95}}`)
		case 2:
			io.WriteString(w, `{"error":"expired"}`)
		default:
			w.WriteHeader(403)
		}
	})
	before := p.Accounts()[0]
	if *before.Quota.Used != 12 || *before.Quota.Total != 20 {
		t.Fatal("old quota snapshot not shown")
	}
	if err := p.RefreshQuota(context.Background(), "test"); err != nil {
		t.Fatal(err)
	}
	got := p.Accounts()[0]
	q := got.Quota
	if *q.Total != 290.25 || *q.Used != 183.25 || *q.Remaining != 107 || *q.Shared.Total != 100 || *q.Shared.Used != 5 || *got.Balance != 202 || !q.Updated.After(*before.Quota.Updated) {
		t.Fatalf("incorrect personal and shared balances: %+v", q)
	}
	for range 2 {
		if err := p.RefreshQuota(context.Background(), "test"); err == nil {
			t.Fatal("missed invalid quota response")
		}
		if p.Accounts()[0].Quota != q {
			t.Fatal("failed request replaced valid quota")
		}
	}
	raw, err := os.ReadFile(filepath.Join(dir, "test.json"))
	if err != nil || string(raw) != fixture {
		t.Fatal("quota lookup modified credentials")
	}
}

func TestAccountQuotaMissingAndUnlimited(t *testing.T) {
	for _, tc := range []struct {
		input string
		check func(*quotaSnapshot) bool
	}{
		{`{"data":{"planQuota":{"used":0,"total":0},"teamQuota":{"cap":-1,"remaining":999}}}`, func(q *quotaSnapshot) bool {
			return *q.Used == 0 && *q.Total == 0 && *q.Remaining == 0 && q.Shared.Unlimited && q.Shared.Remaining == nil
		}},
		{`{"userQuota":{"remaining":"20.5"}}`, func(q *quotaSnapshot) bool { return q.Total == nil && q.Used == nil && *q.Remaining == 20.5 }},
		{`{"userQuota":{"total":100,"used":20},"addOnQuota":{"remaining":5}}`, func(q *quotaSnapshot) bool { return q.Total == nil && q.Used == nil && *q.Remaining == 85 }},
		{`{"userQuota":{},"teamQuota":{"available":false,"total":200}}`, func(q *quotaSnapshot) bool { return q == nil }},
	} {
		var m object
		if json.Unmarshal([]byte(tc.input), &m) != nil || !tc.check(parseQuota(m)) {
			t.Errorf("failed: %s", tc.input)
		}
	}
}
