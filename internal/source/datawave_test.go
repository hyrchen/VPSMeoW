package source

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 交易所列表的字段名以线上返回为准，改动解析时要先对照这段样本。
const dataWaveSample = `{"total":2,"rows":[
{"id":1156,"price":666.00,"status":"0","remark":"https://tcpquality.ibsgss.uk/r/dgJ4x4YefO","createTime":"2026-11-03 19:49:28","updateTime":"2026-12-01 05:30:12","firstName":"美国","secondName":"洛杉矶 Premium","clusterName":"美国 A1","instanceName":"LAX Premium 250G（成长型）","osType":"debian","osName":"Debian 13","cpu":1,"memory":0.5,"disk":10,"bandwidth":500,"flows":400,"usedFlows":0.11,"renewPriceOneMonth":"22.50","expireTime":"2027-01-01 00:00:00","mainIp":"64.178.*.*","ipv4Num":1,"ipv6Num":1,"userName":"datanon","ipBlock":false},
{"id":1538,"price":12.00,"status":"0","remark":"","createTime":"2026-12-01 11:22:07","firstName":"中国台湾","secondName":"台湾 G1","clusterName":"台湾 G1","instanceName":"TW STD 1T","osName":"Debian 12","cpu":1,"memory":1,"disk":10,"bandwidth":2000,"flows":1000,"usedFlows":121.38,"renewPriceOneMonth":"15.00","expireTime":"2027-01-01 00:17:17","userName":"seller2"}
]}`

func TestDataWaveListings(t *testing.T) {
	var gotAuth, gotCookie, gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotCookie, gotQuery = r.Header.Get("Authorization"), r.Header.Get("Cookie"), r.URL.RawQuery
		w.Write([]byte(dataWaveSample))
	}))
	t.Cleanup(srv.Close)
	d := &DataWave{Base: srv.URL, Client: srv.Client()}
	list, err := d.Listings(context.Background(), "tok")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("挂单数 = %d", len(list))
	}
	if gotAuth != "Bearer tok" || gotCookie != "DataWave_token=tok" {
		t.Errorf("鉴权头 = %q %q", gotAuth, gotCookie)
	}
	if !strings.Contains(gotQuery, "status=0") || !strings.Contains(gotQuery, "pageNum=1") {
		t.Errorf("查询参数 = %q", gotQuery)
	}
	first := list[0]
	if first.ID != 1156 || first.Price != 666 || first.InstanceName != "LAX Premium 250G（成长型）" ||
		first.ClusterName != "美国 A1" || first.Memory != 0.5 || first.RenewPrice != "22.50" ||
		first.ExpireDay() != "01-01" || first.UserName != "datanon" || first.UsedFlows != 0.11 {
		t.Errorf("挂单字段解析错误: %+v", first)
	}
	if got := list[1].ExpireDay(); got != "01-01" {
		t.Errorf("ExpireDay = %q", got)
	}
}

// 令牌被拒时返回可读错误，而不是把 401 的 JSON 当数据解析。
func TestDataWaveUnauthorized(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`{"msg":"认证失败","code":401}`))
	}))
	t.Cleanup(srv.Close)
	d := &DataWave{Base: srv.URL, Client: srv.Client()}
	_, err := d.Listings(context.Background(), "bad")
	if err == nil || !strings.Contains(err.Error(), "令牌") {
		t.Fatalf("错误 = %v", err)
	}
}

func TestDataWaveBusinessResponses(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{`{"code":401,"msg":"认证失败"}`, "令牌"},
		{`{"code":"403","total":0,"rows":[]}`, "令牌"},
		{`{"code":500,"total":0,"rows":[]}`, "查询失败"},
		{`{"rows":[]}`, "total"},
		{`{"total":0,"rows":null}`, "rows"},
		{`{"total":1,"rows":[{}]}`, "ID"},
		{`{"code":200,"total":0,"rows":[]}`, ""},
	} {
		t.Run(tc.body, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()
			d := &DataWave{Base: srv.URL, Client: srv.Client()}
			_, err := d.Listings(context.Background(), "tok")
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("期望错误包含 %q，得到 %v", tc.want, err)
			}
		})
	}
}

// 403 且不是鉴权 JSON（例如 Cloudflare 拦截页）时，不能误导用户去换令牌。
func TestDataWaveBlocked(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(`<html><body>Attention Required! | Cloudflare</body></html>`))
	}))
	t.Cleanup(srv.Close)
	d := &DataWave{Base: srv.URL, Client: srv.Client()}
	_, err := d.Listings(context.Background(), "tok")
	if err == nil || !strings.Contains(err.Error(), "拦截") {
		t.Fatalf("错误 = %v", err)
	}
}

// 挂单超过一页时按 pageNum 翻完（不再有 5 页上限）。
func TestDataWavePagination(t *testing.T) {
	const total = 750 // 超过旧版 5 页 × 100 条的上限
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var page int
		fmt.Sscan(r.URL.Query().Get("pageNum"), &page)
		rows := []map[string]any{}
		for id := (page-1)*dataWavePageSize + 1; id <= min(page*dataWavePageSize, total); id++ {
			rows = append(rows, map[string]any{"id": id, "price": float64(id), "instanceName": fmt.Sprintf("P%d", id)})
		}
		json.NewEncoder(w).Encode(map[string]any{"total": total, "rows": rows})
	}))
	t.Cleanup(srv.Close)
	d := &DataWave{Base: srv.URL, Client: srv.Client()}
	list, err := d.Listings(context.Background(), "tok")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != total || list[total-1].ID != total {
		t.Fatalf("翻页结果 = %d 条，最后 %+v", len(list), list[len(list)-1])
	}
}

// 没取全（翻页期间列表变化导致少拿）时必须报错：调用方会把没出现的挂单当成售罄，宁可这轮不更新。
func TestDataWaveIncompleteIsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// total 说 150 条，但第 2 页只返回 10 条（例如中途有挂单被买走、整体前移）。
		rows := []map[string]any{}
		start, n := 1, dataWavePageSize
		if r.URL.Query().Get("pageNum") == "2" {
			start, n = 141, 10
		}
		for i := 0; i < n; i++ {
			rows = append(rows, map[string]any{"id": start + i})
		}
		json.NewEncoder(w).Encode(map[string]any{"total": 150, "rows": rows})
	}))
	t.Cleanup(srv.Close)
	d := &DataWave{Base: srv.URL, Client: srv.Client()}
	if _, err := d.Listings(context.Background(), "tok"); err == nil || !strings.Contains(err.Error(), "没取全") {
		t.Fatalf("没取全应报错: %v", err)
	}
}
