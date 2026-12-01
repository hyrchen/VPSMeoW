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

// 挂单超过一页时按 pageNum 翻完，避免只监控前 100 条。
func TestDataWavePagination(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page := r.URL.Query().Get("pageNum")
		rows := make([]map[string]any, 0, dataWavePageSize)
		total, n := 150, dataWavePageSize
		if page == "2" {
			n = total - dataWavePageSize
		}
		for i := 0; i < n; i++ {
			id := i + 1
			if page == "2" {
				id += dataWavePageSize
			}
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
	if len(list) != 150 || list[149].ID != 150 {
		t.Fatalf("翻页结果 = %d 条，最后 %+v", len(list), list[len(list)-1])
	}
}
